// Package outboundvoice implements the server-side outbound voice gate for approval cards and reply suggestions.
//
//persona:layer library
package outboundvoice

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/voicelint"
)

var (
	// ErrAckRequired is returned (HTTP 400, code voice_lint_ack_required) when allowing a card with unresolved hard blocks without AckHardBlocks.
	ErrAckRequired = i18n.Err("assistant-outbound.voice_lint_ack_required")
	// ErrApprovedTextMismatch is returned (HTTP 409, code approved_text_mismatch) when ApprovedTextSHA256 does not match the effective outgoing text.
	ErrApprovedTextMismatch = i18n.Err("assistant-outbound.approved_text_mismatch")
	// ErrInvalidEditReason is returned (HTTP 400, code invalid_edit_reason) when EditReason is unknown or supplied on an unedited Allow / Dismiss.
	ErrInvalidEditReason = i18n.Err("assistant-outbound.invalid_edit_reason")
)

// ScrubIngress clears manager-owned voice-lint fields at untrusted interaction ingress points.
func ScrubIngress(ix *proto.Interaction) {
	if ix == nil {
		return
	}
	ix.LintReport = nil
	ix.DraftSHA256 = ""
}

// ShouldApplyStyleAndAutoFix reports whether style soft_hints and ZH mechanical auto-fixes apply to this outbound draft.
// Hard blocks run unconditionally on all outbound approval cards; style/auto-fix applies whenever the default identity
// is "user", any enabled SenderOption uses "user" identity, or the card came from the trusted node larkgate outward write.
func ShouldApplyStyleAndAutoFix(identity string, options []proto.SenderOption, fromLarkGate bool) bool {
	if identity == "user" || fromLarkGate {
		return true
	}
	for _, opt := range options {
		if !opt.Disabled && opt.Identity == proto.OutboundIdentityUser {
			return true
		}
	}
	return false
}

// HasHardBlocks reports whether standalone outbound text triggers any hard-block rule
// (such as an unprompted commitment) so auto-send fast paths fail closed into manual review.
func HasHardBlocks(text string) bool {
	return HasHardBlocksWithSource(text, "")
}

// HasHardBlocksWithSource reports whether outbound text triggers any hard-block rule
// (including source-anchored polarity, entity-number, status, and commitment guards when sourceFacts is non-empty)
// so auto-send fast paths fail closed into manual review.
func HasHardBlocksWithSource(text, sourceFacts string) bool {
	if strings.TrimSpace(text) == "" {
		return false
	}
	opts := []voicelint.Option{voicelint.WithHardBlocksOnly()}
	if strings.TrimSpace(sourceFacts) != "" {
		opts = append(opts, voicelint.WithSource(sourceFacts), voicelint.WithSourceOnlyFacts())
	}
	return len(voicelint.LintMessage(text, opts...).HardBlocks) > 0
}

// AutoFixMessageSendRaw applies zero-semantic-risk mechanical formatting fixes to raw message_send text
// before freezing the approval card when user-voice policy applies. Never call this after owner approval.
func AutoFixMessageSendRaw(rawText, identity string, options []proto.SenderOption) (string, []proto.VoiceAutoFixCode) {
	if !ShouldApplyStyleAndAutoFix(identity, options, false) {
		return rawText, nil
	}
	return voicelint.AutoFixMessage(rawText)
}

// LintMessageSend computes the deterministic VoiceLintReport and canonical DraftSHA256 for a frozen message_send draft.
func LintMessageSend(editableText, sourceFacts, identity string, options []proto.SenderOption, autoFixes []proto.VoiceAutoFixCode) (*proto.VoiceLintReport, string) {
	return LintMessageSendBrief(editableText, sourceFacts, "", false, identity, options, autoFixes)
}

// LintMessageSendBrief computes the deterministic VoiceLintReport and canonical DraftSHA256 for a frozen message_send
// draft using optional structured brief controls (sourceFacts, msgType, allowLong).
func LintMessageSendBrief(editableText, sourceFacts, msgType string, allowLong bool, identity string, options []proto.SenderOption, autoFixes []proto.VoiceAutoFixCode) (*proto.VoiceLintReport, string) {
	var opts []voicelint.Option
	if strings.TrimSpace(sourceFacts) != "" {
		opts = append(opts, voicelint.WithSource(sourceFacts), voicelint.WithSourceOnlyFacts())
	}
	if mt := strings.TrimSpace(msgType); mt != "" {
		opts = append(opts, voicelint.WithMsgType(mt))
	}
	if allowLong {
		opts = append(opts, voicelint.WithAllowLong(true))
	}
	if !ShouldApplyStyleAndAutoFix(identity, options, false) {
		opts = append(opts, voicelint.WithHardBlocksOnly())
	}
	rep := voicelint.LintMessage(editableText, opts...)
	if len(autoFixes) > 0 {
		rep.AutoFixes = append([]proto.VoiceAutoFixCode(nil), autoFixes...)
	}
	return nonEmptyReport(rep), voicelint.DraftSHA256(editableText)
}

// PrepareNodeInteraction scrubs untrusted ingress lint metadata and runs LINT-ONLY voice checks on trusted
// node outward-write permission cards. It NEVER mutates ix.EditableText so node command splicing stays intact.
func PrepareNodeInteraction(ix *proto.Interaction, lang i18n.Lang) {
	if ix == nil {
		return
	}
	ScrubIngress(ix)
	if ix.Kind != proto.IxPermission || !ix.OutwardWrite || strings.TrimSpace(ix.EditableText) == "" {
		return
	}
	rep := voicelint.LintMessage(ix.EditableText)
	ix.DraftSHA256 = voicelint.DraftSHA256(ix.EditableText)
	ix.LintReport = nonEmptyReport(rep)
	if ix.HasVoiceLintHardBlocks() {
		ix.Summary = PrependHardBlockSummary(lang, ix.Summary, ix.LintReport)
	}
}

// LintInboxReply lints an Inbox reply suggestion or on-demand draft.
// Another party's incoming message (incomingContext) is intentionally NOT passed as a factual source
// so answering someone's question with new times, statuses, or declines never triggers false hard blocks;
// only an explicit owner-authored instruction anchors source-fact polarity/number checks, while
// unprompted-commitment and style/language checks always run.
func LintInboxReply(text, incomingContext, ownerInstruction string) *proto.VoiceLintReport {
	_ = incomingContext
	if strings.TrimSpace(text) == "" {
		return nil
	}
	var opts []voicelint.Option
	if ins := strings.TrimSpace(ownerInstruction); ins != "" {
		opts = append(opts, voicelint.WithSource(ins), voicelint.WithSourceOnlyFacts())
	}
	return nonEmptyReport(voicelint.LintMessage(text, opts...))
}

// HardBlockSummaryLine formats a concise localized N-1 fallback warning line for clients that do not render LintReport.
func HardBlockSummaryLine(lang i18n.Lang, report *proto.VoiceLintReport) string {
	if report == nil || len(report.HardBlocks) == 0 {
		return ""
	}
	first := strings.TrimSpace(report.HardBlocks[0].Msg)
	if first == "" {
		first = string(report.HardBlocks[0].Code)
	}
	return i18n.T(lang, "assistant-outbound.voice_lint_hard_block_warning", i18n.Args{
		"count":   len(report.HardBlocks),
		"summary": first,
	})
}

// PrependHardBlockSummary prepends the localized N-1 hard-block warning line to summary when report has hard blocks.
func PrependHardBlockSummary(lang i18n.Lang, summary string, report *proto.VoiceLintReport) string {
	warn := HardBlockSummaryLine(lang, report)
	if warn == "" {
		return summary
	}
	if strings.HasPrefix(summary, warn) {
		return summary
	}
	if strings.TrimSpace(summary) == "" {
		return warn
	}
	return warn + "\n\n" + summary
}

type sourceFactsCtxKey struct{}

// WithSourceFacts attaches optional source_facts to ctx for one-shot prepared cards.
func WithSourceFacts(ctx context.Context, sourceFacts string) context.Context {
	if strings.TrimSpace(sourceFacts) == "" {
		return ctx
	}
	return context.WithValue(ctx, sourceFactsCtxKey{}, sourceFacts)
}

// SourceFactsFromContext retrieves source_facts attached by WithSourceFacts, or "".
func SourceFactsFromContext(ctx context.Context) string {
	if ctx == nil {
		return ""
	}
	s, _ := ctx.Value(sourceFactsCtxKey{}).(string)
	return s
}

// DurableSourceFacts extracts the optional source_facts field from durable message_send metadata JSON.
func DurableSourceFacts(meta json.RawMessage) string {
	if len(meta) == 0 {
		return ""
	}
	var m struct {
		SourceFacts string `json:"source_facts"`
	}
	if json.Unmarshal(meta, &m) != nil {
		return ""
	}
	return m.SourceFacts
}

// ValidateVoiceGateResolution enforces edit_reason validity, immutable ApprovedTextSHA256 binding, and
// explicit hard-block acknowledgement (or edit-to-fix re-lint) before an outbound approval card is resolved.
func ValidateVoiceGateResolution(ix proto.Interaction, r proto.Resolution, sourceFacts string) error {
	if r.EditReason != "" {
		if !r.EditReason.Valid() {
			return ErrInvalidEditReason
		}
		if ix.Kind != proto.IxPermission || r.Dismiss || r.Cancel || r.Allow == nil {
			return ErrInvalidEditReason
		}
		if *r.Allow {
			edited := r.EditedText != "" && normalizeLineEndings(r.EditedText) != normalizeLineEndings(ix.EditableText)
			if !edited {
				return ErrInvalidEditReason
			}
		}
	}

	if r.Dismiss || r.Cancel || r.Allow == nil || !*r.Allow {
		return nil
	}

	effectiveText := ix.EditableText
	edited := false
	if r.EditedText != "" {
		effectiveText = r.EditedText
		edited = normalizeLineEndings(r.EditedText) != normalizeLineEndings(ix.EditableText)
	}

	if sha := strings.TrimSpace(r.ApprovedTextSHA256); sha != "" {
		if ix.EditableText == "" && ix.DraftSHA256 == "" {
			return ErrApprovedTextMismatch
		}
		want := voicelint.DraftSHA256(effectiveText)
		if !edited && ix.DraftSHA256 != "" {
			want = ix.DraftSHA256
		}
		if !strings.EqualFold(sha, want) {
			return ErrApprovedTextMismatch
		}
	}

	if ix.HasVoiceLintHardBlocks() {
		if !edited {
			if !r.AckHardBlocks {
				return ErrAckRequired
			}
			return nil
		}
		var opts []voicelint.Option
		opts = append(opts, voicelint.WithHardBlocksOnly())
		if strings.TrimSpace(sourceFacts) != "" {
			opts = append(opts, voicelint.WithSource(sourceFacts), voicelint.WithSourceOnlyFacts())
		}
		relint := voicelint.LintMessage(r.EditedText, opts...)
		if len(relint.HardBlocks) > 0 && !r.AckHardBlocks {
			return ErrAckRequired
		}
	}

	return nil
}

func nonEmptyReport(rep proto.VoiceLintReport) *proto.VoiceLintReport {
	if len(rep.HardBlocks) == 0 && len(rep.SoftHints) == 0 && len(rep.AutoFixes) == 0 {
		return nil
	}
	return &rep
}

func normalizeLineEndings(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	return strings.ReplaceAll(s, "\r", "\n")
}
