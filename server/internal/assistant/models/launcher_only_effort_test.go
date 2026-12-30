package models

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// A message that names only a launcher keeps the launcher choice but must
// not persist the effort resolved from the default binding: the conversation
// continues to follow the default model/effort. An effort already explicit on
// the segment or supplied in the message is still kept.
func TestLogicalLauncherOnlyDoesNotPickDefaultEffort(t *testing.T) {
	for _, tc := range []struct {
		name          string
		segmentEffort string
		messageEffort string
		wantEffort    string
	}{
		{name: "no explicit effort", wantEffort: ""},
		{name: "segment effort inherited", segmentEffort: "low", wantEffort: "low"},
		{name: "message effort explicit", messageEffort: "medium", wantEffort: "medium"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newPinRig(t)
			setModel(t, r.c, "assistant", assistantwire.ModelBinding{
				Provider: "launcher.claude", Model: "claude-opus", Effort: "high",
			})

			params := map[string]any{"text": "continue"}
			if tc.messageEffort != "" {
				params["effort"] = tc.messageEffort
			}
			_, done, err := r.c.ApplyLogicalSegmentDefault(t.Context(), "assistant", "server", "s-send", "server",
				"claude", "claude", "", "claude", "", tc.segmentEffort, "",
				"claude", "", false, true, params, func(string) (string, error) { return "claude", nil })
			if err != nil || !done {
				t.Fatalf("ApplyLogicalSegmentDefault done=%v err=%v", done, err)
			}
			// The actual send still carries the resolved default effort when none
			// was explicit; only the persisted pick must not store it.
			if got, _ := params["model"].(string); got != "claude-opus" {
				t.Fatalf("send model = %q, want claude-opus", got)
			}

			pick, ok := r.c.ModelPickOf(t.Context(), "server", "s-send")
			if !ok {
				t.Fatal("launcher-only pick was not recorded")
			}
			if pick.Model != "" {
				t.Fatalf("launcher-only pick stored model %q", pick.Model)
			}
			if pick.Effort != tc.wantEffort {
				t.Fatalf("persisted effort = %q, want %q (send params %+v)", pick.Effort, tc.wantEffort, params)
			}
		})
	}
}
