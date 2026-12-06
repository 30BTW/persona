// Package safetyrefusal says whether an Agent session is blocked by a provider safety refusal. A refusal stays a
// recorded blocker: it never triggers a provider switch, a continuation elsewhere or a replay of the refused action
// (#12980). A refusal the runtime already got past on its own fallback model is not current (#24015): its record
// stays, but nothing refused is pending to replay. It moved out of the assistant root package, so the root stays
// within its ratchet (docs/server/architecture.md "The assistant root package").
//
//persona:layer library
package safetyrefusal

import (
	"cmp"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Blocks reports whether session c is currently blocked by a provider safety or policy refusal, and why. turnErrorCode
// is the code the caller reads off c's turn error (the assistant's sessionTurnErrorCode): an unavailable refusal
// fallback blocks too.
func Blocks(c proto.Session, turnErrorCode string) (bool, string) {
	if c.ModelFallback != nil && !Recovered(c) {
		cat := strings.ToLower(strings.TrimSpace(c.ModelFallback.Category))
		sub := strings.ToLower(strings.TrimSpace(c.ModelFallback.Subtype))
		switch cat {
		case proto.ModelRecoveryReasonSafeguards:
			return true, cmp.Or(c.ModelFallback.Explanation, c.ModelFallback.Text, "provider safety refusal")
		case proto.ModelRecoveryReasonQuota, proto.ModelRecoveryReasonRateLimit,
			proto.ModelRecoveryReasonServer, proto.ModelRecoveryReasonUnavailable:
			// Explicitly non-safety model recovery categories are eligible for provider switches.
		default:
			if strings.Contains(sub, "refusal") {
				return true, cmp.Or(c.ModelFallback.Explanation, c.ModelFallback.Text, "provider safety refusal")
			}
		}
	}
	if turnErrorCode == proto.TurnErrorModelFallbackUnavailable {
		return true, cmp.Or(c.TurnError, "provider safety refusal fallback unavailable")
	}
	for _, sample := range []string{c.TurnError, c.LastText} {
		if Text(sample) {
			return true, textfmt.Clip(textfmt.OneLine(sample), 180)
		}
	}
	return false, ""
}

// Recovered: Claude Code answered session c's refusal on its fallback model and the session has settled since
// (#24015). Every condition must hold. The fallback model replied after the refusal record. Nothing runs or starts, so
// a retry still in flight does not count. No turn error is left, including an unavailable fallback. The last words are
// not a refusal. A refusal with no fallback model, a newer unanswered refusal record, or a row from a node that
// predates fallback_answered stays a blocker.
func Recovered(c proto.Session) bool {
	f := c.ModelFallback
	return f != nil && f.Subtype == "model_refusal_fallback" && strings.TrimSpace(f.FallbackModel) != "" && f.FallbackAnswered &&
		c.Status != proto.StatusWorking && !c.Starting &&
		strings.TrimSpace(c.TurnError) == "" && c.TurnErrorCode != proto.TurnErrorModelFallbackUnavailable &&
		!Text(c.LastText)
}

// Text reports whether text reads as a provider safety refusal.
func Text(text string) bool {
	t := strings.ToLower(strings.TrimSpace(text))
	if t == "" {
		return false
	}
	return strings.Contains(t, "safeguards flagged") ||
		(strings.Contains(t, "can't help with this") && strings.Contains(t, "start a new session to continue")) ||
		strings.Contains(t, "safety classifier refused") ||
		strings.Contains(t, "safety_classifier") ||
		strings.Contains(t, "safety refusal") ||
		strings.Contains(t, "content_filter") ||
		strings.Contains(t, `"stop_reason":"refusal"`) ||
		strings.Contains(t, `"stop_reason": "refusal"`)
}
