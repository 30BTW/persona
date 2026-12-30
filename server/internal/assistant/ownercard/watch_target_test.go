package ownercard

import (
	"encoding/json"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestApprovalKeepsAWatchTargetSessionWithTheOwner(t *testing.T) {
	for _, tc := range []struct {
		name       string
		input      string
		owners     bool
		unreadable bool
	}{
		{name: "plain create", input: `{"action":"create","watch":{"title":"Alert","on_match":"wake"}}`},
		{name: "empty target fields", input: `{"action":"create","watch":{"title":"Alert","target_machine_id":"","target_session_id":""}}`},
		{name: "create with target session", input: `{"action":"create","watch":{"title":"Alert","on_match":"wake","target_machine_id":"box-1","target_session_id":"sess-1"}}`, owners: true},
		{name: "resume with target session", input: `{"action":"resume","watch":{"id":"watch_1","status":"paused","target_machine_id":"box-1","target_session_id":"sess-1"}}`, owners: true},
		{name: "target machine alone", input: `{"action":"create","watch":{"title":"Alert","target_machine_id":"box-1"}}`, owners: true},
		{name: "smuggled top-level target_session_id", input: `{"action":"create","watch":{"title":"Alert"},"target_session_id":"sess-1"}`, owners: true, unreadable: true},
		{name: "smuggled top-level target_machine_id", input: `{"action":"create","watch":{"title":"Alert"},"target_machine_id":"box-1"}`, owners: true, unreadable: true},
		{name: "repeated target_session_id key", input: `{"action":"create","watch":{"target_session_id":"sess-1","TARGET_SESSION_ID":""}}`, owners: true, unreadable: true},
		{name: "non-string target_session_id", input: `{"action":"create","watch":{"target_session_id":123}}`, owners: true, unreadable: true},
		{name: "no tool input", input: ` `},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ix := proto.Interaction{
				Kind:          proto.IxPermission,
				ToolName:      "watch_source",
				ToolInput:     json.RawMessage(tc.input),
				DecisionClass: proto.DecisionDirection,
				Summary:       `Create watch "Alert" on Lark.`,
			}
			if got := Approval(ix); (got != "") != tc.owners {
				t.Fatalf("Approval = %q, want owner-only %v", got, tc.owners)
			}
			if reason, unreadable := WatchTargetSessionOwnerOnly(ix); unreadable != tc.unreadable || (reason != "") != tc.owners {
				t.Fatalf("WatchTargetSessionOwnerOnly = (%q, %v), want owner-only=%v unreadable=%v", reason, unreadable, tc.owners, tc.unreadable)
			}
		})
	}
}
