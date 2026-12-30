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
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/connectorwire"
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

// Preview builds the canonical additive message preview from frozen approved args using the same
// visible-field extraction as sent-text and audit rows; complete=false means extraction was incomplete.
func Preview(name, extName string, args json.RawMessage, fields []string, textField string) (*proto.ApprovalMessagePreview, bool) {
	values, complete := visiblewrite.ExtractFieldValuesWithCompleteness(args, fields)
	body := strings.Join(values, "\n")
	if body == "" && complete {
		return nil, true
	}
	reason := ""
	if !complete {
		reason = proto.MessagePreviewTruncationPreview
	}
	p := &proto.ApprovalMessagePreview{
		Channel:          "mcp_outward",
		Operation:        "write",
		TargetName:       cmp.Or(extName, name),
		TargetID:         proto.ApprovalMessageTargetID(name),
		SenderIdentity:   "user",
		BodyFormat:       "plain",
		Body:             body,
		BodySHA256:       proto.DraftSHA256(body),
		Editable:         textField != "",
		OriginalRunes:    len([]rune(body)),
		Truncated:        !complete,
		TruncationReason: reason,
	}
	if MentionsEveryone(body) {
		p.Mentions = []string{"@all"}
	}
	return p, complete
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
