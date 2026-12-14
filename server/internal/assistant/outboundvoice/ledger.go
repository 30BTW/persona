package outboundvoice

import (
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/voicelint"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ClassifyOriginKind maps an audited outbound write's approval kind, scenario, and session role
// to the closed SentOriginKind observability enum.
func ClassifyOriginKind(kind, scenario string, isInbox, isMain, isLeader bool) connectorwire.SentOriginKind {
	if kind == "user_direct" {
		return connectorwire.SentOriginDesktop
	}
	if isInbox || scenario == "inbox_reply" {
		return connectorwire.SentOriginInboxAgent
	}
	if isMain {
		return connectorwire.SentOriginMain
	}
	if isLeader {
		return connectorwire.SentOriginLeader
	}
	return connectorwire.SentOriginAPI
}

// IsBotSenderKey reports whether a SenderKey (for example "larkcli:bot" or "extim:bot:acct1")
// explicitly identifies a bot sender option.
func IsBotSenderKey(key string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(key))
	if trimmed == "" {
		return false
	}
	if trimmed == string(connectorwire.OutboundIdentityBot) {
		return true
	}
	parts := strings.Split(trimmed, ":")
	return len(parts) >= 2 && parts[1] == string(connectorwire.OutboundIdentityBot)
}

// IsBotIdentitySend reports whether row was sent as an im_bot identity rather than as the owner (im_user),
// inspecting target identity/chat_scope, selected_sender, and larkcli's bot-default semantics fail-closed.
func IsBotIdentitySend(row connectorwire.SentAsUser) bool {
	var target struct {
		Identity       string `json:"identity"`
		SenderIdentity string `json:"sender_identity"`
		ChatScope      string `json:"chat_scope"`
	}
	if len(row.Target) > 0 {
		_ = json.Unmarshal(row.Target, &target)
	}
	id := strings.ToLower(strings.TrimSpace(target.Identity))
	senderID := strings.ToLower(strings.TrimSpace(target.SenderIdentity))
	scope := strings.ToLower(strings.TrimSpace(target.ChatScope))
	if id == string(connectorwire.OutboundIdentityBot) ||
		senderID == string(connectorwire.OutboundIdentityBot) ||
		scope == string(connectorwire.OutboundChatScopeBotDM) {
		return true
	}
	var through struct {
		SelectedSender string `json:"selected_sender"`
	}
	if len(row.LetThrough) > 0 {
		_ = json.Unmarshal(row.LetThrough, &through)
	}
	if IsBotSenderKey(through.SelectedSender) {
		return true
	}
	if strings.EqualFold(strings.TrimSpace(row.Connector), "larkcli") &&
		id != string(connectorwire.OutboundIdentityUser) &&
		senderID != string(connectorwire.OutboundIdentityUser) {
		return true
	}
	return false
}

// IsBotIdentity reports whether an outbound write uses bot identity from either explicit identity or row metadata.
func IsBotIdentity(identity string, row *connectorwire.SentAsUser) bool {
	if strings.EqualFold(strings.TrimSpace(identity), string(connectorwire.OutboundIdentityBot)) {
		return true
	}
	return row != nil && IsBotIdentitySend(*row)
}

// CloneLintReport returns a deep copy of rep when it contains at least one finding, applied auto-fix, or observation, else nil.
func CloneLintReport(rep *proto.VoiceLintReport) *proto.VoiceLintReport {
	if rep == nil || (len(rep.HardBlocks) == 0 && len(rep.SoftHints) == 0 && len(rep.AutoFixes) == 0 && len(rep.Observations) == 0) {
		return nil
	}
	out := &proto.VoiceLintReport{Lang: rep.Lang}
	if len(rep.HardBlocks) > 0 {
		out.HardBlocks = append([]proto.VoiceLintHardBlock(nil), rep.HardBlocks...)
	}
	if len(rep.SoftHints) > 0 {
		out.SoftHints = append([]proto.VoiceLintSoftHint(nil), rep.SoftHints...)
	}
	if len(rep.AutoFixes) > 0 {
		out.AutoFixes = append([]proto.VoiceAutoFixCode(nil), rep.AutoFixes...)
	}
	if len(rep.Observations) > 0 {
		out.Observations = append([]proto.VoiceLintObservation(nil), rep.Observations...)
	}
	return out
}

// AttachObservations scans text for anonymous entity-presentation observations and returns a deep copy of rep
// with Observations attached. Clean text leaves rep unchanged (preserving nil -> SQL NULL in sent_as_user.lint_hits).
func AttachObservations(rep *proto.VoiceLintReport, text string, opts ...voicelint.EntityOption) *proto.VoiceLintReport {
	out := CloneLintReport(rep)
	obs := voicelint.ScanEntityIDs(text, opts...)
	if len(obs) == 0 {
		return out
	}
	if out == nil {
		out = &proto.VoiceLintReport{Lang: voicelint.DetectLanguage(text)}
	}
	if !out.Lang.Valid() && strings.TrimSpace(text) != "" {
		out.Lang = voicelint.DetectLanguage(text)
	}
	out.Observations = obs
	return out
}

// StampSentVoiceMeta populates the 7 expand-only voice-gate observability fields on row.
// General provenance (origin_kind, node_id, lang) is recorded on all writes, while user-voice pipeline fields
// (voice_tier, pipeline_version, lint_hits, edit_reason) are strictly isolated from im_bot writes.
func StampSentVoiceMeta(
	row *connectorwire.SentAsUser,
	identity string,
	originKind connectorwire.SentOriginKind,
	nodeID string,
	voiceTier connectorwire.VoiceTier,
	lintHits *proto.VoiceLintReport,
	editReason proto.VoiceLintEditReason,
) {
	if row == nil {
		return
	}
	if originKind.Valid() {
		row.OriginKind = originKind
	}
	if trimmed := strings.TrimSpace(strings.ReplaceAll(nodeID, "\x00", "")); trimmed != "" {
		row.NodeID = wireids.MachineID(trimmed)
	}
	if strings.TrimSpace(row.Text) != "" {
		row.Lang = voicelint.DetectLanguage(row.Text)
	} else if lintHits != nil && lintHits.Lang.Valid() {
		row.Lang = lintHits.Lang
	}
	if IsBotIdentity(identity, row) {
		row.VoiceTier = ""
		row.PipelineVersion = ""
		row.LintHits = nil
		row.EditReason = ""
		return
	}
	if voiceTier.Valid() {
		row.VoiceTier = voiceTier
	}
	row.PipelineVersion = connectorwire.SentVoicePipelineVersion
	if row.Authored == proto.SentAuthoredOwner || LedgerAuthored(*row) == proto.SentAuthoredOwner {
		row.LintHits = CloneLintReport(lintHits)
	} else {
		row.LintHits = AttachObservations(lintHits, row.Text, entityOptionsForConnector(row.Connector)...)
	}
	if editReason.Valid() {
		row.EditReason = editReason
	}
}

func entityOptionsForConnector(connector string) []voicelint.EntityOption {
	switch strings.ToLower(strings.TrimSpace(connector)) {
	case "github":
		return []voicelint.EntityOption{
			voicelint.WithEntityAudience("code_review"),
			voicelint.WithAutolinks([]string{"#"}),
		}
	case "mail":
		return []voicelint.EntityOption{voicelint.WithEntityAudience("email")}
	default:
		return []voicelint.EntityOption{voicelint.WithEntityAudience("im")}
	}
}

// ParseNodeSentMeta extracts session_id and card interaction_id from raw proto.MethodLarkSent params
// so the assistant RPC handler can attach manager-attested provenance before calling extmgr.RecordNodeSent.
func ParseNodeSentMeta(raw json.RawMessage) (sessionID, interactionID string, isCard bool) {
	if len(raw) == 0 {
		return "", "", false
	}
	var p struct {
		SessionID  string `json:"session_id"`
		LetThrough struct {
			Kind          string `json:"kind"`
			InteractionID string `json:"interaction_id"`
		} `json:"let_through"`
	}
	if json.Unmarshal(raw, &p) != nil {
		return "", "", false
	}
	sessionID = strings.TrimSpace(strings.ReplaceAll(p.SessionID, "\x00", ""))
	if p.LetThrough.Kind == proto.LarkThroughCard {
		interactionID = strings.TrimSpace(strings.ReplaceAll(p.LetThrough.InteractionID, "\x00", ""))
		isCard = interactionID != ""
	}
	return sessionID, interactionID, isCard
}

// AttestedEditReason returns the manager-attested edit reason from a card resolution only when
// the card was approved with non-empty edited text that actually differs from editableText
// after normalizing CRLF and CR line endings to LF.
func AttestedEditReason(editableText string, res *proto.Resolution) proto.VoiceLintEditReason {
	if res == nil || res.Allow == nil || !*res.Allow || !res.EditReason.Valid() || res.EditedText == "" {
		return ""
	}
	if normalizeLineEndings(res.EditedText) == normalizeLineEndings(editableText) {
		return ""
	}
	return res.EditReason
}
