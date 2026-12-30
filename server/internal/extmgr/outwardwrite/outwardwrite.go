// Package outwardwrite holds pure helpers for outward extension mcp_tools writes
// (audience: human_external): canonical preview construction, sent-as-user audit row
// formatting (distinguishing owner cards from autonomous approvals), and autonomous
// resolution eligibility checks.
//
//persona:layer library
package outwardwrite

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/visiblewrite"
)

// SettingStore is the minimal read surface for assistant settings checked before autonomous outward apply.
type SettingStore interface {
	Setting(ctx context.Context, key string, out any) (bool, error)
}

// CanAutoApprove reports whether an outward extension write may bypass the owner's card under
// assistant.outbound_user_confirm=false and assistant.approval_inline_preview=true.
func CanAutoApprove(ctx context.Context, st SettingStore) bool {
	return !settings.OutboundUserConfirm(ctx, st) && settings.ApprovalInlinePreviewEnabled(ctx, st)
}

// AutonomousCard returns a copy of card cleared of the mandatory mcp_outward UI RequiresReview marker
// only when the card carries a complete, non-empty, non-truncated mcp_outward preview, matching
// message_send's MessageSendAutonomousInteraction pattern. Cards with missing, empty, or truncated
// previews keep RequiresReview=true and stay blocked.
func AutonomousCard(card proto.Interaction) proto.Interaction {
	if card.OutwardWrite && card.MessagePreview != nil && card.MessagePreview.Channel == "mcp_outward" &&
		!card.MessagePreview.Truncated && strings.TrimSpace(card.MessagePreview.Body) != "" {
		card.RequiresReview = false
	}
	return card
}

// AuthorizeApply verifies that res authorizes executing an outward extension write: either a direct
// owner approval (res.UserAllowed) or an eligible autonomous approval when CanAutoApprove is true.
func AuthorizeApply(ctx context.Context, st SettingStore, card proto.Interaction, res proto.Resolution, now time.Time) (autonomous bool, err error) {
	autonomous = proto.AutonomousAllowed(AutonomousCard(card), res, now)
	if res.UserAllowed() {
		return autonomous, nil
	}
	if !autonomous || !CanAutoApprove(ctx, st) {
		return false, errors.New("outward extension write requires owner approval")
	}
	return true, nil
}

// MentionsEveryone reports whether sent text carries any everyone mention (tag or plain @all/@everyone/@所有人).
func MentionsEveryone(sent string) bool {
	return strings.TrimSpace(sent) != "" && proto.MessagePreviewMentionsEveryone(&proto.ApprovalMessagePreview{Body: sent})
}

// ConnectorPrivacyText merges raw argument text with any preview subject or body not already covered by argsText,
// so reference-only forwards and expanded previews are screened without duplicating identical argument text.
func ConnectorPrivacyText(argsText string, preview *proto.ApprovalMessagePreview) string {
	if preview == nil {
		return argsText
	}
	var parts []string
	if argsText != "" {
		parts = append(parts, argsText)
	}
	for _, s := range []string{preview.Subject, preview.Body} {
		if s = strings.TrimSpace(s); s != "" && !strings.Contains(argsText, s) {
			parts = append(parts, s)
		}
	}
	return strings.Join(parts, "\n")
}

// PreviewWithEdit builds the preview and decides whether one complete top-level text field may be edited.
// It returns the same field and text the card and writeback use.
func PreviewWithEdit(name, extName string, args json.RawMessage, fields, editableFields []string) (preview *proto.ApprovalMessagePreview, complete bool, editField, editText string) {
	values, complete := visiblewrite.ExtractFieldValuesWithCompleteness(args, fields)
	body := strings.Join(values, "\n")
	if body == "" && complete {
		return nil, true, "", ""
	}
	editField, editText = editableText(args, editableFields, values, complete)
	reason := ""
	if !complete {
		reason = proto.MessagePreviewTruncationPreview
	}
	preview = &proto.ApprovalMessagePreview{
		Channel:          "mcp_outward",
		Operation:        "write",
		TargetName:       cmp.Or(extName, name),
		TargetID:         proto.ApprovalMessageTargetID(name),
		SenderIdentity:   "user",
		BodyFormat:       "plain",
		Body:             body,
		BodySHA256:       proto.DraftSHA256(body),
		Editable:         editField != "",
		OriginalRunes:    originalRunes(body, complete),
		Truncated:        !complete,
		TruncationReason: reason,
	}
	if MentionsEveryone(body) {
		preview.Mentions = []string{"@all"}
	}
	return preview, complete, editField, editText
}

// Preview builds the canonical additive message preview from frozen approved args using the same
// visible-field extraction as sent-text and audit rows; complete=false means extraction was incomplete.
func Preview(name, extName string, args json.RawMessage, fields []string, textField string) (*proto.ApprovalMessagePreview, bool) {
	var editableFields []string
	if textField != "" {
		editableFields = []string{textField}
	}
	result, complete, _, _ := PreviewWithEdit(name, extName, args, fields, editableFields)
	return result, complete
}

func originalRunes(body string, complete bool) int {
	if !complete {
		return 0
	}
	return len([]rune(body))
}

// editableText returns a top-level declared field only when extraction is complete and its one value is the whole body.
func editableText(args json.RawMessage, fields, values []string, complete bool) (field, text string) {
	if !complete || len(values) != 1 || len(fields) == 0 {
		return "", ""
	}
	var object map[string]json.RawMessage
	if json.Unmarshal(args, &object) != nil {
		return "", ""
	}
	for _, candidate := range fields {
		if strings.ContainsAny(candidate, ".[") {
			continue
		}
		var value string
		raw, ok := object[candidate]
		if !ok || json.Unmarshal(raw, &value) != nil || strings.TrimSpace(value) == "" || values[0] != value {
			continue
		}
		return candidate, value
	}
	return "", ""
}

// BuildAuditRow builds the sent-as-user row of an approved outward write: the extension (connector) and
// tool (action) that sent it, the conversation that asked, the card or autonomous authorization that let
// it through with the draft the owner changed, and the text that went out, stamped with voice meta and
// authorship.
func BuildAuditRow(
	cardID, machine, session, extension, action, sentText, rawDraft, editedFrom string,
	originKind connectorwire.SentOriginKind,
	lintReport *proto.VoiceLintReport,
	editReason proto.VoiceLintEditReason,
	toneCard proto.ToneCardRef,
	now time.Time,
	autonomous bool,
) connectorwire.SentAsUser {
	identity := string(connectorwire.OutboundIdentityUser)
	throughKind, surface, authoredKind := "card", "app", "approval"
	if autonomous {
		throughKind, surface, authoredKind = "autonomous", "autonomous", "autonomous"
	}
	through := outboundvoice.AuditThrough(throughKind, cardID, surface, action, "", editedFrom, "approved", "")
	// The boot the write went out in: recovery takes a pending row of this boot for a send still running, as it does
	// every pre-send row (approvaldurable.ReconcileInterruptedSends).
	through["boot_epoch"] = outboundvoice.ProcessBootEpoch()
	letThrough, _ := json.Marshal(through)
	target, _ := json.Marshal(outboundvoice.AuditTarget(extension, "", identity, "", "", "", "", false))
	origin := map[string]string{}
	if machine != "" {
		origin["machine_id"] = machine
	}
	if session != "" {
		origin["session_id"] = session
	}
	originJSON, _ := json.Marshal(origin)
	row := connectorwire.SentAsUser{
		At:         now.UTC(),
		Connector:  extension,
		Action:     action,
		Target:     target,
		Text:       sentText,
		Origin:     originJSON,
		LetThrough: letThrough,
	}
	outboundvoice.StampSentVoiceMeta(&row, identity, originKind, machine, "", lintReport, editReason)
	outboundvoice.StampSentAuthorship(&row, identity, authoredKind, surface, sentText, toneCard, rawDraft, editedFrom)
	return row
}

// WaitErrorVerb distinguishes confirmed pre-execution failures from uncertain outcomes in logs.
func WaitErrorVerb(notApplied, offline bool) string {
	if notApplied || offline {
		return "did not run"
	}
	return "did not complete (outcome uncertain)"
}

// ConnectorWaitResult maps a connector prepared-approval wait that finished without a clean Apply
// into the model-facing ToolResult and reports whether an open write-policy batch should be
// released (confirmed no confirmation card was shown and nothing ran) rather than discarded.
func ConnectorWaitResult(
	name, outcomeText, denied, unanswered string,
	err, callerErr error,
	refusedWithoutCard, outcomeNotApplied, cardRegistered, cardRegistrationUnknown, offline, notApplied bool,
	uncertainResult *proto.ToolResult,
) (proto.ToolResult, bool) {
	trimmed := strings.TrimSpace(outcomeText)
	if uncertainResult != nil {
		diag := cmp.Or(trimmed, fmt.Sprintf("%s: the execution outcome is uncertain (%v). Check the current state before retrying; do not assume it applied or that nothing changed.", name, err))
		if len(uncertainResult.Content) > 0 {
			if raw := strings.TrimSpace(uncertainResult.Content[0].Text); raw != "" && !strings.Contains(diag, raw) {
				diag += " (" + raw + ")"
			}
		}
		if uncertainResult.ErrorKind != "" {
			return proto.ErrorResult(uncertainResult.ErrorKind, diag, uncertainResult.RetryAfter), false
		}
		return proto.TextResult(diag, true), false
	}
	if err == nil && refusedWithoutCard {
		msg := cmp.Or(trimmed, fmt.Sprintf("%s did not run: confirmation request was refused. No confirmation card was shown.", name))
		return proto.TextResult(msg, true), true
	}
	if err == nil && outcomeNotApplied {
		msg := cmp.Or(trimmed, fmt.Sprintf("%s did not run: the approved change could not be applied.", name))
		return proto.TextResult(msg, true), false
	}
	if err != nil {
		if callerErr != nil && errors.Is(err, callerErr) {
			if cardRegistered {
				return proto.ErrorResult(proto.ToolErrorUnanswered, prompts.RenderOutboundUnanswered(prompts.OutboundUnanswered{
					Outcome: proto.OutcomeWithdrawn, Nothing: name + " did not run",
				}), 0), false
			}
			if cardRegistrationUnknown {
				return proto.TextResult(fmt.Sprintf("%s did not run: request was cancelled while waiting for confirmation (%v).", name, err), true), false
			}
			return proto.TextResult(fmt.Sprintf("%s did not run: request was cancelled before a confirmation card was shown (%v).", name, err), true), true
		}
		if notApplied || offline {
			if !cardRegistered && !cardRegistrationUnknown {
				msg := cmp.Or(trimmed, fmt.Sprintf("%s did not run: could not request confirmation (%v). No confirmation card was shown.", name, err))
				if offline {
					return proto.ErrorResult(proto.ToolErrorUnavailable, msg, 0), true
				}
				return proto.TextResult(msg, true), true
			}
			msg := cmp.Or(trimmed, fmt.Sprintf("%s did not run: %v.", name, err))
			return proto.TextResult(msg, true), false
		}
		msg := cmp.Or(trimmed, fmt.Sprintf("%s: the execution outcome is uncertain (%v). Check the current state before retrying; do not assume it applied or that nothing changed.", name, err))
		return proto.TextResult(msg, true), false
	}
	if strings.HasPrefix(outcomeText, denied) {
		return proto.ErrorResult(proto.ToolErrorDeclined, outcomeText, 0), false
	}
	return proto.ErrorResult(proto.ToolErrorUnanswered, cmp.Or(outcomeText, unanswered), 0), false
}
