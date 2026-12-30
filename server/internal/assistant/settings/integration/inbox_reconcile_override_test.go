package integration_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestInboxReconcileOverrideAlwaysAsksOwner(t *testing.T) {
	const key = settings.InboxReconcileOverrideKey
	if !settings.AlwaysOwners(key, false) || !settings.IsTemplateExcluded(key) || settings.ReversibleSettingAutoApproved(key) || settings.InternalFleetAutoApproved(key) {
		t.Fatal("the override must never be granted indirectly")
	}
	ctx, store := t.Context(), newDurableBatchMemStore()
	if err := store.PutSetting(ctx, "assistant", map[string]any{"main": "main-sess", "machine_id": "server", "orchestration_policy": permissions.OrchestrationAutonomous, "auto_approve_reversible_settings": true}); err != nil {
		t.Fatal(err)
	}
	hub := newBatchTestHub("en", true, assistant.Device{ID: "server", Name: "Dev Host", Online: true, Reachable: true})
	hub.sessions["server"] = []proto.Session{{MachineID: "server", SessionID: "main-sess", Assistant: true}}
	s := newBatchService(t, hub, store)
	saved := func() bool {
		t.Helper()
		var v struct {
			On bool `json:"inbox_reconcile_override"`
		}
		if _, err := store.Setting(ctx, "assistant", &v); err != nil {
			t.Fatal(err)
		}
		return v.On
	}
	// The generic profile editor cannot grant the exception.
	assistantHTTPRequest(t, s, "PUT", "/api/v1/assistant", "assistant", "full", `{"inbox_reconcile_override":true}`)
	if saved() {
		t.Fatal("profile update granted an override")
	}
	var on bool
	for _, step := range []struct{ enable, batch, approve bool }{{true, false, false}, {true, true, true}, {false, true, false}, {false, false, true}} {
		args := map[string]any{"action": "set", "key": key, "value": step.enable}
		if step.batch {
			args = map[string]any{"action": "batch", "changes": []any{args}}
		}
		done := make(chan proto.ToolResult, 1)
		go func() { done <- callSettingsTool(ctx, s, "main-sess", args) }()
		card := awaitBatchCard(t, hub)
		if card.Kind != proto.IxPermission || card.ToolName != settings.ToolName || saved() != on {
			t.Fatalf("changed before owner confirmation: %+v", card)
		}
		answerCard(t, ctx, s, card.ID, step.approve)
		if step.approve {
			on = step.enable
		}
		if res := <-done; res.IsError || saved() != on {
			t.Fatalf("step %+v: %s, saved %v", step, toolResultText(res), saved())
		}
	}
}
