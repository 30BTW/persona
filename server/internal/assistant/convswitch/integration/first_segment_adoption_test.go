package integration_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// A conversation that has no logical row yet adopts its first segment with
// the observed source launcher; turn recording must not pin default model.
func TestFirstSegmentAdoptionStoresSourceLauncher(t *testing.T) {
	r := newRelayRig(t, "claude", "claude", nil, "")
	r.hub.engines["codex"] = "codex"
	ctx := t.Context()
	must(t, r.st.PutSetting(ctx, models.ModelRecordKey("assistant"), models.ModelRecord{
		Revision: 2,
		Binding:  assistantwire.ModelBinding{Provider: "launcher.claude", Model: "claude-opus", Effort: "high"},
	}))
	r.ProfileChanged(ctx)
	startServiceLoops(t, r)
	r.SessionsChanged(ctx, assistant.DeviceSessions{MachineID: "server", Sessions: r.status(proto.StatusIdle)})

	send := func(id, text string) map[string]any {
		t.Helper()
		params, err := r.SendParams(ctx, assistant.SendParams{
			MachineID: "server", SessionID: "main-chat", Human: true,
			Params: map[string]any{"client_msg_id": id, "text": text},
		})
		if err != nil {
			t.Fatalf("SendParams %s: %v", id, err)
		}
		waitForOwnerLedgerSession(t, r, "main-chat", id)
		return params
	}

	first := send("first-seg-1", "hello main")
	if got, _ := first["model"].(string); got != "claude-opus" {
		t.Fatalf("resolved model = %q", got)
	}
	conv, err := r.st.LogicalConversation(ctx, "server", "main-chat")
	if err != nil || conv == nil {
		t.Fatalf("main-chat logical conversation: %v %v", conv, err)
	}
	active, ok := conv.Active()
	if !ok || active.Ordinal != 1 {
		t.Fatalf("expected first segment, ok=%v active=%+v", ok, active)
	}
	if active.Launcher != "claude" || active.Model != "" || active.Effort != "" {
		t.Fatalf("first segment pinned: launcher=%q model=%q effort=%q", active.Launcher, active.Model, active.Effort)
	}

	// Default changes; a second turn resolves B but the segment stays unpinned.
	setFollowDefault(t, r, 3, "claude-sonnet", "medium")
	second := send("first-seg-2", "again main")
	if got, _ := second["model"].(string); got != "claude-sonnet" {
		t.Fatalf("second model = %q, want sonnet", got)
	}
	conv, _ = r.st.LogicalConversation(ctx, "server", "main-chat")
	active, _ = conv.Active()
	if active.Model != "" || active.Effort != "" {
		t.Fatalf("first segment pinned after second turn: %q/%q", active.Model, active.Effort)
	}
}
