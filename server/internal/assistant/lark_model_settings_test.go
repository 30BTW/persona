//go:build !assistant_shard || assistant_models

package assistant

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestPersonaSettingsLarkAgentModelAndEffort(t *testing.T) {
	s, _, _ := modelService(t)
	ctx := context.Background()
	putLaunchers(t, s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "lark-settings", Agent: "claude", Model: "default-model"}})
	setModel(t, s, "assistant", ModelBinding{Provider: "launcher.claude", Model: "conversation-default", Effort: "medium"})
	key := models.ModelKey(models.PurposeLarkAgent)

	listed := s.Tool(ctx, ToolCall{Name: "persona_settings", MachineID: "server", Arguments: json.RawMessage(`{"action":"list","category":"model_config","query":"lark"}`)})
	if listed.IsError || !strings.Contains(modelGroupResultText(listed), key) {
		t.Fatalf("list does not expose %s: %s", key, modelGroupResultText(listed))
	}
	got := s.Tool(ctx, ToolCall{Name: "persona_settings", MachineID: "server", Arguments: modelGroupArgs(t, "get", key, nil)})
	if got.IsError || !strings.Contains(modelGroupResultText(got), `"model":"conversation-default"`) {
		t.Fatalf("get did not read inherited binding: %s", modelGroupResultText(got))
	}

	args := modelGroupArgs(t, "set", key, map[string]any{"provider": "launcher.lark-settings", "model": "kuka-t", "effort": "low"})
	done := make(chan proto.ToolResult, 1)
	go func() {
		done <- s.Tool(context.Background(), ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: args})
	}()
	card, ok := awaitCard(s)
	if !ok {
		t.Fatal("Lark model set did not wait for phone approval")
	}
	if before := modelRecordOf(t, s, models.PurposeLarkAgent); before.Revision != 0 || before.Binding.Model != "" {
		t.Fatalf("saved before approval: %+v", before)
	}
	allow := true
	if _, err := s.Action(context.Background(), Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &allow})}); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-done:
		if result.IsError {
			t.Fatalf("approved set failed: %s", modelGroupResultText(result))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("approved set did not finish")
	}
	saved := modelRecordOf(t, s, models.PurposeLarkAgent)
	if saved.Revision != 1 || saved.Binding.Provider != "launcher.lark-settings" || saved.Binding.Model != "kuka-t" || saved.Binding.Effort != "low" {
		t.Fatalf("saved binding: %+v", saved)
	}

	// A sparse model/effort edit keeps the provider, and null restores inheritance with the same revision rules.
	if w := modelRequest(s, "PATCH", models.PurposeLarkAgent, `{"revision":1,"model":"kuka-t","effort":"high"}`); w.Code != 200 {
		t.Fatalf("web-equivalent sparse update: %d %s", w.Code, w.Body.String())
	}
	resetArgs := modelGroupArgs(t, "set", key, nil)
	// null means clear the whole override, not the helper's "omit value".
	resetArgs = []byte(`{"action":"set","key":"` + key + `","value":null}`)
	done = make(chan proto.ToolResult, 1)
	go func() {
		done <- s.Tool(context.Background(), ToolCall{Name: "persona_settings", MachineID: "server", SessionID: "main-1", Arguments: resetArgs})
	}()
	card, ok = awaitCard(s)
	if !ok {
		t.Fatal("reset did not wait for approval")
	}
	if _, err := s.Action(context.Background(), Action{Op: "answer", InteractionID: card.ID, Answer: standingJSON(t, proto.Resolution{Allow: &allow})}); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-done:
		if result.IsError {
			t.Fatalf("approved reset failed: %s", modelGroupResultText(result))
		}
	case <-time.After(5 * time.Second):
		t.Fatal("approved reset did not finish")
	}
	reset := modelRecordOf(t, s, models.PurposeLarkAgent)
	if reset.Revision != 3 || reset.Binding != (ModelBinding{}) {
		t.Fatalf("reset binding: %+v", reset)
	}
}
