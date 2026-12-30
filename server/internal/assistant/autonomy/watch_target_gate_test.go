package autonomy

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestWatchSourceCardWithTargetSessionIsOwnerOnlyUnderAutonomousMode(t *testing.T) {
	trustedMain := EvaluateCaller(NewCallerContext(permissions.OrchestrationAutonomous, "srv", "main-1").WithRoles(true, false, false, false))
	noPrivacy := func() bool { return false }
	for _, tc := range []struct {
		name     string
		input    string
		reason   string
		allowing bool
	}{
		{name: "create without target session", input: `{"action":"create","watch":{"title":"Release","on_match":"wake","cooldown_seconds":180}}`, allowing: true},
		{name: "create with target session requires owner", input: `{"action":"create","watch":{"title":"Release","on_match":"wake","target_machine_id":"box-1","target_session_id":"sess-1"}}`, reason: "watch_target_session_owner_only"},
		{name: "resume with target session requires owner", input: `{"action":"resume","watch":{"id":"watch_1","status":"paused","target_machine_id":"box-1","target_session_id":"sess-1"}}`, reason: "watch_target_session_owner_only"},
		{name: "smuggled top-level target fails closed", input: `{"action":"create","watch":{"title":"Release"},"target_session_id":"sess-1"}`, reason: "unparseable_watch_payload"},
		{name: "repeated target key fails closed", input: `{"action":"create","watch":{"target_session_id":"sess-1","TARGET_SESSION_ID":""}}`, reason: "unparseable_watch_payload"},
		{name: "non-string target fails closed", input: `{"action":"create","watch":{"target_session_id":42}}`, reason: "unparseable_watch_payload"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ix := proto.Interaction{
				Kind:          proto.IxPermission,
				ToolName:      "watch_source",
				ToolInput:     json.RawMessage(tc.input),
				DecisionClass: proto.DecisionDirection,
			}
			dec := EvaluatePreparedCard(trustedMain, ix, noPrivacy, nil)
			if dec.Allowed() != tc.allowing {
				t.Fatalf("allowed = %v (%s), want %v", dec.Allowed(), dec.Reason(), tc.allowing)
			}
			if tc.allowing && dec.ActionKind() != assistantwire.AutonomousActionWatchSource {
				t.Fatalf("kind = %q", dec.ActionKind())
			}
			if !tc.allowing && dec.Reason() != tc.reason {
				t.Fatalf("reason = %q, want %q", dec.Reason(), tc.reason)
			}
		})
	}
}
