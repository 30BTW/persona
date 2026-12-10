package integration_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/tooltelemetry"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/toolfold"
)

func TestCapabilitySettingsToolConfirmsAndRestores(t *testing.T) {
	ctx := t.Context()
	dsn := os.Getenv(dbtest.Env)
	if dsn == "" {
		t.Skip(dbtest.Env + " not set")
	}
	store, err := db.Open(ctx, dsn, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	if err := store.TruncateForTest(ctx); err != nil {
		t.Fatal(err)
	}
	hub := newBatchTestHub("en", true, assistant.Device{ID: "server", Name: "Example computer", Online: true})
	svc := newBatchService(t, hub, store)
	tool := func(payload any) proto.ToolResult { return callSettingsTool(ctx, svc, "c_main", payload) }
	get := func(key string) string {
		t.Helper()
		result := tool(map[string]any{"action": "get", "key": key})
		if result.IsError || len(result.Content) != 1 {
			t.Fatalf("get %s failed: %+v", key, result)
		}
		return result.Content[0].Text
	}
	set := func(key, value string) json.RawMessage {
		return json.RawMessage(`{"action":"set","key":"` + key + `","value":` + value + `}`)
	}
	if result := tool(set(settings.CapabilityUsageKey, `true`)); !result.IsError {
		t.Fatal("usage accepted a write")
	}
	if result := tool(set(settings.CapabilityPinningKey, `{"kind":"tool","name":"mcp__persona__secret_run","mode":"pinned"}`)); !result.IsError || !strings.Contains(result.Content[0].Text, "secret_run") {
		t.Fatalf("S2 pin was not refused: %+v", result)
	}
	const empty = `{"overrides":[]}`
	change := func(payload any, before string) json.RawMessage {
		t.Helper()
		done := make(chan proto.ToolResult, 1)
		go func() { done <- tool(payload) }()
		card := awaitBatchCard(t, hub)
		if card.ToolName != settings.ToolName || get(settings.CapabilityPinningKey) != before {
			t.Fatal("pinning changed before owner confirmation")
		}
		answerCard(t, ctx, svc, card.ID, true)
		select {
		case result := <-done:
			var reply struct {
				Reversible bool            `json:"reversible"`
				Restore    json.RawMessage `json:"restore"`
			}
			if result.IsError || json.Unmarshal([]byte(result.Content[0].Text), &reply) != nil || !reply.Reversible || reply.Restore == nil {
				t.Fatalf("approved setting did not return its inverse: %+v", result)
			}
			return reply.Restore
		case <-time.After(5 * time.Second):
			t.Fatal("timed out waiting for the approved setting")
			return nil
		}
	}
	change(set(settings.CapabilityPinningKey, `{"kind":"tool","name":"ask_user","mode":"folded","scene":"main"}`), empty)
	saved := get(settings.CapabilityPinningKey)
	if !strings.Contains(saved, `"mode":"folded"`) {
		t.Fatalf("folded choice was not saved: %s", saved)
	}
	undoReset := change(set(settings.CapabilityPinningKey, `{"reset_all":true}`), saved)
	change(undoReset, empty)
	if get(settings.CapabilityPinningKey) != saved {
		t.Fatal("undo did not restore the exact scene override")
	}

	recorder := tooltelemetry.New(assistantwire.AssistantID, func() tooltelemetry.Database { return store }, t.Logf)
	stop := recorder.Start()
	for range 5 {
		recorder.Record(assistantwire.CapabilitySkill, "review", toolfold.SceneMain, false, false, 0, time.Now())
	}
	stop()
	var usage assistantwire.CapabilityUsage
	if err := json.Unmarshal([]byte(get(settings.CapabilityUsageKey)), &usage); err != nil || usage.Window != "7d" ||
		usage.RecommendedBudgetBytes == 0 || usage.Totals.CallsTotal != 5 {
		t.Fatalf("unexpected seven-day report: %+v, decode error %v", usage, err)
	}
}
