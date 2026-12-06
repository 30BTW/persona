package safetyrefusal

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// recovered is a session-scoped refusal fallback the fallback model has since answered, on a session that settled
// cleanly afterwards (#24015).
func recovered() proto.Session {
	return proto.Session{
		SessionID: "agent01",
		Status:    proto.StatusDone,
		State:     proto.StateIdle,
		LastText:  "All tests pass; the migration is in place.",
		ModelFallback: &proto.ModelRefusal{
			Subtype:          "model_refusal_fallback",
			OriginalModel:    "claude-original",
			FallbackModel:    "claude-fallback",
			Category:         proto.ModelRecoveryReasonSafeguards,
			Scope:            "session",
			Explanation:      "the model's safety classifier refused the request",
			FallbackAnswered: true,
		},
	}
}

// A refusal the runtime got past is not a blocker; every pending shape still is (#12980).
func TestBlocksRecoveredBoundary(t *testing.T) {
	cases := []struct {
		name    string
		edit    func(*proto.Session) string
		blocked bool
	}{
		{"recovered", func(*proto.Session) string { return "" }, false},
		{"recovered_while_working_on_a_later_turn_is_refused_until_it_settles", func(c *proto.Session) string {
			c.Status, c.State = proto.StatusWorking, proto.StateWorking
			return ""
		}, true},
		{"fallback_not_answered_yet", func(c *proto.Session) string { c.ModelFallback.FallbackAnswered = false; return "" }, true},
		{"starting", func(c *proto.Session) string { c.Starting = true; return "" }, true},
		{"turn_error_after_fallback", func(c *proto.Session) string {
			c.TurnError = "The model's safeguards flagged this request."
			return ""
		}, true},
		{"fallback_unavailable", func(c *proto.Session) string {
			c.TurnError, c.TurnErrorCode = "model not found", proto.TurnErrorModelFallbackUnavailable
			return proto.TurnErrorModelFallbackUnavailable
		}, true},
		{"no_fallback_model", func(c *proto.Session) string { c.ModelFallback.FallbackModel = ""; return "" }, true},
		{"not_a_fallback_record", func(c *proto.Session) string { c.ModelFallback.Subtype = "model_refusal"; return "" }, true},
		{"last_words_are_a_refusal", func(c *proto.Session) string {
			c.LastText = "Claude Code can't help with this. Start a new session to continue."
			return ""
		}, true},
		{"older_node_without_the_field", func(c *proto.Session) string {
			// An older node never sends fallback_answered: its row decodes as unanswered.
			raw, _ := json.Marshal(c.ModelFallback)
			var legacy map[string]any
			_ = json.Unmarshal(raw, &legacy)
			delete(legacy, "fallback_answered")
			raw, _ = json.Marshal(legacy)
			var back proto.ModelRefusal
			if err := json.Unmarshal(raw, &back); err != nil {
				panic(err)
			}
			c.ModelFallback = &back
			return ""
		}, true},
		{"non_safety_recovery_never_blocked", func(c *proto.Session) string {
			c.ModelFallback.Category, c.ModelFallback.FallbackAnswered = proto.ModelRecoveryReasonQuota, false
			return ""
		}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c := recovered()
			code := tc.edit(&c)
			if got, why := Blocks(c, code); got != tc.blocked {
				t.Fatalf("Blocks = %v (%q), want %v", got, why, tc.blocked)
			}
		})
	}
}

// Refusals without a fallback record stay blockers, as before #24015.
func TestBlocksWithoutFallback(t *testing.T) {
	for _, c := range []proto.Session{
		{Status: proto.StatusDone, TurnError: "The model's safeguards flagged this request."},
		{Status: proto.StatusIdle, LastText: `{"stop_reason":"refusal"}`},
		{Status: proto.StatusDone, ModelFallback: &proto.ModelRefusal{Subtype: "model_refusal_fallback",
			Category: proto.ModelRecoveryReasonSafeguards, Explanation: "refused"}},
	} {
		if got, _ := Blocks(c, ""); !got {
			t.Fatalf("not a blocker: %+v", c)
		}
	}
	if got, why := Blocks(proto.Session{Status: proto.StatusIdle, LastText: "Done."}, ""); got {
		t.Fatalf("an ordinary session is blocked: %q", why)
	}
}
