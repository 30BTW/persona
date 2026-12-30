package extmgr

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/extmgr/sandboxmedia"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/mailwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

type extConnectorDurableMeta struct {
	ConnectorID         string `json:"connector_id"`
	OwnerOnly           bool   `json:"owner_only,omitempty"`
	ConfirmEach         bool   `json:"confirm_each,omitempty"`
	PrivacyReview       bool   `json:"privacy_review,omitempty"`
	CanFollow           bool   `json:"can_follow,omitempty"`
	ThroughSummary      string `json:"through_summary,omitempty"`
	ExpectedMoveSummary string `json:"expected_move_summary,omitempty"`
	CardSummary         string `json:"card_summary,omitempty"`
	PayloadHashVersion  int    `json:"payload_hash_version,omitempty"`
	ApprovedPayloadHash string `json:"approved_payload_hash,omitempty"`
	// AutoAllowOptions are the "always allow" choices the card offered (auto_allow.go), checked again on a replay.
	AutoAllowOptions []proto.AutoAllowOption `json:"auto_allow_options,omitempty"`
	// Preview is the canonical outbound message preview the card showed, kept for autonomous replay checks.
	Preview *proto.ApprovalMessagePreview `json:"preview,omitempty"`
	// The original call's connector context and owner mark (connector_call_origin.go), restored for actions.do.
	connectorCallOriginMeta
}

type extSettingDurableArgs struct {
	Action string          `json:"action"`
	Key    string          `json:"key"`
	Value  json.RawMessage `json:"value,omitempty"`
	ID     string          `json:"id,omitempty"`
}

type extSettingDurableMeta struct {
	Proposal       string `json:"proposal"`
	ExpectedDigest string `json:"expected_digest"`
}

func buildConnectorDurable(
	by asker,
	name string,
	prep *connector.PreparedAction,
	origin connectorCallOrigin,
	class proto.DecisionClass,
	ownerOnly, confirmEach, privacyReview, canFollow bool,
	cardSummary, moveSummary string,
	ix proto.Interaction,
	denied, unanswered string,
) *approval.Durable {
	if prep == nil {
		return nil
	}
	d, err := approval.NewDurable(approval.FamilyExtConnector, name, prep.Input())
	if err != nil {
		return nil
	}
	d, err = d.WithMeta(extConnectorDurableMeta{
		ConnectorID:             prep.ConnectorID(),
		OwnerOnly:               ownerOnly,
		ConfirmEach:             confirmEach,
		PrivacyReview:           privacyReview,
		CanFollow:               canFollow,
		ThroughSummary:          prep.ThroughSummary(),
		ExpectedMoveSummary:     moveSummary,
		CardSummary:             cardSummary,
		PayloadHashVersion:      1,
		ApprovedPayloadHash:     prep.ApprovedPayloadHash(),
		AutoAllowOptions:        ix.AutoAllowOptions,
		Preview:                 ix.MessagePreview,
		connectorCallOriginMeta: origin.meta(),
	})
	if err != nil {
		return nil
	}
	d = d.WithOrigin(by.machine, by.session).
		WithPolicy(class, ix.Private, false).
		WithOccurrence(ix.ID, ix.CreatedAt, ix.ExpiresAt).
		WithOutcomeText("", denied, unanswered)
	return &d
}

func buildSettingDurable(
	machineID, sessionID string,
	action, key, id string,
	value json.RawMessage,
	proposal, expectedDigest string,
	sensitive bool,
	ix proto.Interaction,
	replacement, denied, unanswered string,
) *approval.Durable {
	// Never persist secret setting values. mail.accounts add collects its password
	// interactively on confirmation (r.Values), never in value, and still passes
	// the credential scanner below as defense in depth.
	if sensitive && key != "mail.accounts" {
		return nil
	}
	rawArgs, err := json.Marshal(extSettingDurableArgs{Action: action, Key: key, Value: value, ID: id})
	if err != nil {
		return nil
	}
	d, err := approval.NewDurable(approval.FamilyExtSetting, "persona_settings", rawArgs)
	if err != nil {
		return nil
	}
	d, err = d.WithMeta(extSettingDurableMeta{
		Proposal:       proposal,
		ExpectedDigest: expectedDigest,
	})
	if err != nil {
		return nil
	}
	d = d.WithOrigin(machineID, sessionID).
		WithPolicy(ix.DecisionClass, ix.Private, sensitive).
		WithOccurrence(ix.ID, ix.CreatedAt, ix.ExpiresAt).
		WithOutcomeText(replacement, denied, unanswered)
	return &d
}

// ExecuteDurableApproval runs a persisted extension-owned prepared approval after
// a manager restart, re-verifying expiry, privacy, policy, and current state
// before executing at most once.
func (h *Manager) ExecuteDurableApproval(ctx context.Context, d approval.Durable, r proto.Resolution) (string, error) {
	if h.drQuarantined() {
		return "", fmt.Errorf("%w: %s", approval.ErrNotApplied, assistantwire.CodeDRQuarantined)
	}
	if err := d.Validate(); err != nil {
		return "", fmt.Errorf("%w: %v", approval.ErrNotApplied, err)
	}
	if !d.ExpiresAt().IsZero() && !d.ExpiresAt().After(time.Now()) {
		return "", fmt.Errorf("%w: approval expired before execution", approval.ErrNotApplied)
	}
	if err := ctx.Err(); err != nil {
		return "", fmt.Errorf("%w: %v", approval.ErrNotApplied, err)
	}
	switch d.Family() {
	case approval.FamilyExtConnector:
		return h.executeDurableConnector(ctx, d, r)
	case approval.FamilyExtSetting:
		return h.executeDurableSetting(ctx, d, r)
	case approval.FamilyExtSubscription:
		return h.sources().ExecuteApproval(ctx, d, r)
	default:
		return "", fmt.Errorf("%w: unsupported durable approval family %q", approval.ErrNotApplied, d.Family())
	}
}

func (h *Manager) executeDurableConnector(ctx context.Context, d approval.Durable, r proto.Resolution) (string, error) {
	var meta extConnectorDurableMeta
	if err := json.Unmarshal(d.Meta(), &meta); err != nil || meta.ConnectorID == "" {
		return "", fmt.Errorf("%w: invalid durable connector metadata", approval.ErrNotApplied)
	}
	by := asker{machine: d.MachineID(), session: d.SessionID()}
	inPrivacySpace := inSpace(h.askerCwd(by))
	ix := proto.Interaction{
		ID:             d.InteractionID(),
		MachineID:      d.MachineID(),
		SessionID:      d.SessionID(),
		Kind:           proto.IxPermission,
		ToolName:       d.ToolName(),
		ToolInput:      d.CanonicalArgs(),
		DecisionClass:  d.DecisionClass(),
		OutwardWrite:   d.DecisionClass() == proto.DecisionOutward,
		Private:        d.Private() || meta.PrivacyReview || meta.ConfirmEach || inPrivacySpace,
		MessagePreview: meta.Preview,
	}
	autonomousReplay := !r.UserAllowed() && !proto.MaintenanceAllowed(ix, r, time.Now())
	if autonomousReplay && (meta.OwnerOnly || (h.connectors != nil && h.connectors.IsLedgerAction(d.ToolName())) || meta.PrivacyReview || meta.ConfirmEach || d.Private() || inPrivacySpace || !proto.AutonomousAllowed(ix, r, time.Now())) {
		return "", fmt.Errorf("%w: owner confirmation is required", approval.ErrNotApplied)
	}
	if (meta.PrivacyReview || d.Private()) && r.Remembered {
		return "", fmt.Errorf("%w: outbound privacy review requires a fresh owner decision", approval.ErrNotApplied)
	}
	if h.connectors == nil {
		return "", fmt.Errorf("%w: connector registry is unavailable", approval.ErrNotApplied)
	}
	// Run as the original call (its CallContext and owner mark), not as the replaying request. A descriptor from
	// before these fields decodes to no CallContext and no owner mark: nothing is invented.
	applyCtx := connector.RejectLedgerIf(meta.origin().restore(i18n.With(ctx, h.userLang())), autonomousReplay)
	if meta.ConfirmEach || inSpace(h.askerCwd(by)) {
		applyCtx = connector.ConfirmEach(applyCtx)
	}
	canonicalArgs := d.CanonicalArgs()
	if err := sandboxmedia.VerifyLocalized(h.userLang(), canonicalArgs); err != nil {
		return "", fmt.Errorf("%w: %v", approval.ErrNotApplied, err)
	}
	sentPayloadHash := connector.PayloadHash(meta.ConnectorID, d.ToolName(), canonicalArgs)
	legacyNoHash := meta.PayloadHashVersion == 0 && meta.ApprovedPayloadHash == ""
	if legacyNoHash {
		h.logf("extmgr: legacy durable connector %s (%s) has no payload hash commitment", d.ToolName(), d.InteractionID())
	} else {
		if err := visiblewrite.VerifyPayloadHash(meta.ApprovedPayloadHash, sentPayloadHash); err != nil {
			return "", fmt.Errorf("%w: %w", approval.ErrNotApplied, err)
		}
	}
	applyTrace := &sentTrace{by: by, card: d.InteractionID(), answeredBy: r.AnsweredBy}
	applyCtx = context.WithValue(applyCtx, sentTraceKey{}, applyTrace)

	switch d.ToolName() {
	case mailwire.ToolMove:
		if h.mail == nil {
			return "", fmt.Errorf("%w: mail is not available", approval.ErrNotApplied)
		}
		freshSummary, freshMove, err := h.mail.PrepareMove(applyCtx, d.CanonicalArgs())
		if err != nil {
			return "", fmt.Errorf("%w: %v", approval.ErrNotApplied, mailMoveError(applyCtx, err))
		}
		if meta.ExpectedMoveSummary == "" || freshSummary != meta.ExpectedMoveSummary {
			return "", fmt.Errorf("%w: mail_move target changed since the approval card was prepared", approval.ErrStale)
		}
		applyCtx = context.WithValue(applyCtx, mailMoveKey{}, &mailMoveCall{apply: freshMove, summary: freshSummary})
	case mailwire.ToolSend:
		if mailHasAttachments(d.ToolName(), d.CanonicalArgs()) && (!meta.ConfirmEach || !r.UserAllowed() || r.Remembered) {
			return "", fmt.Errorf("%w: fresh approval required for attachments", approval.ErrNotApplied)
		}
		if h.mail == nil {
			return "", fmt.Errorf("%w: mail is not available", approval.ErrNotApplied)
		}
		if _, err := h.mail.SendSummary(d.CanonicalArgs()); err != nil {
			return "", fmt.Errorf("%w: %v", approval.ErrNotApplied, err)
		}
	}

	pick, picked := autoAllowPick(r, meta.AutoAllowOptions)
	picked = picked && !meta.PrivacyReview && !d.Private() && connector.WorkspaceOperation(d.ToolName()) == ""
	var (
		res      proto.ToolResult
		applyErr error
		handled  bool
	)
	if picked {
		res, handled, applyErr = h.applyDelegatedPick(applyCtx, meta.ConnectorID, d.ToolName(), d.CanonicalArgs(), meta.ApprovedPayloadHash, !legacyNoHash, pick)
	}
	if !handled {
		args := d.CanonicalArgs()
		if connector.WorkspaceOperation(d.ToolName()) == wire.WorkspaceOperationProposeUpdate {
			var err error
			args, err = restoreWorkspaceChange(args)
			if err != nil {
				return "", approval.ErrNotApplied
			}
		}
		res, applyErr = h.applyConnector(applyCtx, by, d.ToolName(), args, d.ExpiresAt(), r, func(checked context.Context) (proto.ToolResult, error) {
			through := connector.LetThrough{Kind: connector.ThroughCard, Summary: meta.ThroughSummary}
			if !legacyNoHash {
				return h.connectors.ApplyApprovedVerified(checked, meta.ConnectorID, d.ToolName(), args, meta.ApprovedPayloadHash, through)
			}
			return h.connectors.ApplyApproved(checked, meta.ConnectorID, d.ToolName(), args, through)
		})
	}
	if applyErr != nil {
		if errors.Is(applyErr, connector.ErrPrecheckFailed) || errors.Is(applyErr, connector.ErrAlreadyApplied) {
			return "", fmt.Errorf("%w: %v", approval.ErrNotApplied, applyErr)
		}
		return "", applyErr
	}
	sandboxmedia.CleanupIf(!res.IsError, canonicalArgs)
	if picked {
		h.grantAutoAllow(applyCtx, meta.ConnectorID, d.ToolName(), d.CanonicalArgs(), d.InteractionID(), cmp.Or(meta.CardSummary, meta.ThroughSummary), pick)
	}
	if meta.CanFollow && r.Always && r.AnsweredBy == "" && !r.Remembered && !r.Late && !meta.PrivacyReview && !d.Private() {
		if freshRule, ok := h.clubFollowCardRule(applyCtx, by, d.ToolName(), d.CanonicalArgs()); ok {
			h.grantClubFollowCardRule(applyCtx, freshRule, cmp.Or(meta.CardSummary, meta.ThroughSummary))
		} else {
			h.logf("user rules: club follow-up rule no longer eligible for %s", d.ToolName())
		}
	}
	text, _ := toolText(res)
	return text, nil
}

func (h *Manager) executeDurableSetting(ctx context.Context, d approval.Durable, r proto.Resolution) (string, error) {
	ix := proto.Interaction{
		ID:            d.InteractionID(),
		MachineID:     d.MachineID(),
		SessionID:     d.SessionID(),
		Kind:          proto.IxPermission,
		ToolName:      d.ToolName(),
		ToolInput:     d.CanonicalArgs(),
		DecisionClass: d.DecisionClass(),
		Private:       d.Private(),
	}
	if (!r.UserAllowed() && !(!d.Private() && proto.AutonomousAllowed(ix, r, time.Now()))) || (d.Private() && r.Remembered) {
		return "", fmt.Errorf("%w: owner confirmation is required", approval.ErrNotApplied)
	}
	var a extSettingDurableArgs
	if err := json.Unmarshal(d.CanonicalArgs(), &a); err != nil {
		return "", fmt.Errorf("%w: invalid durable setting arguments: %v", approval.ErrNotApplied, err)
	}
	var meta extSettingDurableMeta
	if err := json.Unmarshal(d.Meta(), &meta); err != nil || meta.Proposal == "" {
		return "", fmt.Errorf("%w: invalid durable setting metadata", approval.ErrNotApplied)
	}
	var current *selfSetting
	for _, candidate := range h.selfSettings(ctx) {
		if candidate.key == a.Key {
			candidate := candidate
			current = &candidate
			break
		}
	}
	if current == nil {
		return "", approval.ErrStale
	}
	var fresh *selfChange
	var err error
	switch {
	case a.Action == "set" && current.set != nil:
		fresh, err = current.set(ctx, a.Value)
	case a.Action == "add" && current.add != nil:
		fresh, err = current.add(ctx, a.Value)
	case a.Action == "remove" && current.remove != nil:
		fresh, err = current.remove(ctx, a.ID)
	default:
		return "", approval.ErrStale
	}
	if err != nil {
		return "", fmt.Errorf("%w: %v", approval.ErrNotApplied, err)
	}
	if fresh == nil || fresh.apply == nil || fresh.summary != meta.Proposal ||
		fresh.effectiveDigest(a.Key, a.Action, fresh.summary) != meta.ExpectedDigest {
		return "", fmt.Errorf("%s changed since the card was shown; nothing saved: get it again (%w)", a.Key, approval.ErrStale)
	}
	if !r.UserAllowed() && (fresh.ownerOnly || len(fresh.fields) > 0 || (fresh.preview != nil && fresh.preview.redacted) || proto.SecretKey(a.Key) || a.Key == "mail.accounts" || proto.IsExtensionSkipWriteApprovalKey(a.Key)) {
		return "", fmt.Errorf("%w: owner confirmation is required", approval.ErrNotApplied)
	}
	for _, f := range fresh.fields {
		if !f.Optional && strings.TrimSpace(r.Values[f.Key]) == "" {
			return "", fmt.Errorf("%w: %s was left empty on the phone: nothing changed", approval.ErrNotApplied, f.Label)
		}
	}
	out, err := fresh.apply(ctx, r.Values)
	if err == nil && a.Key == "extension."+iphoneExtensionID && h.iphoneNeedsSetup() {
		out += "\n" + iphoneSetupHint
	}
	return out, err
}
