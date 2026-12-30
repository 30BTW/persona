package integration_test

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestRelayHopSetting(t *testing.T) {
	ctx := t.Context()
	store := newDurableBatchMemStore()
	newManager := func() (*assistant.Service, *batchTestHub) {
		hub := newBatchTestHub("en", true, assistant.Device{ID: "server", Online: true, Reachable: true})
		hub.sessions["server"] = []proto.Session{{MachineID: "server", SessionID: "c1", Assistant: true}}
		return newBatchService(t, hub, store), hub
	}
	service, hub := newManager()
	const key = settings.RelayMaxHopsKey
	check := func(want string) {
		t.Helper()
		result := callSettingsTool(ctx, service, "c1", map[string]any{"action": "get", "key": key})
		if result.IsError || result.Content[0].Text != want {
			t.Fatalf("get %s = %+v, want %s", key, result, want)
		}
		response := assistantHTTPRequest(t, service, http.MethodGet, "/api/v1/assistant", "assistant", "full", "")
		var view struct {
			RelayMaxHops int `json:"relay_max_hops"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &view); err != nil || response.Code != http.StatusOK {
			t.Fatalf("read Assistant profile: status %d, error %v", response.Code, err)
		}
		if strconv.Itoa(view.RelayMaxHops) != want {
			t.Fatalf("profile reports %d hops, settings tool reports %s", view.RelayMaxHops, want)
		}
	}
	set := func(value any) proto.ToolResult {
		return callSettingsTool(ctx, service, "c1", map[string]any{"action": "set", "key": key, "value": value})
	}
	approve := func(value any, before, after string) {
		t.Helper()
		done := make(chan proto.ToolResult, 1)
		go func() { done <- set(value) }()
		card := awaitBatchCard(t, hub)
		if !strings.Contains(card.Summary, before) || !strings.Contains(card.Summary, after) {
			t.Fatalf("missing before/after values in %q", card.Summary)
		}
		check(before)
		answerCard(t, ctx, service, card.ID, true)
		select {
		case result := <-done:
			if result.IsError {
				t.Fatalf("set %v failed: %+v", value, result)
			}
		case <-time.After(5 * time.Second):
			t.Fatal("approved change did not return")
		}
		check(after)
	}
	listed := callSettingsTool(ctx, service, "c1", map[string]any{"action": "list", "query": key})
	if listed.IsError || !strings.Contains(listed.Content[0].Text, key) {
		t.Fatalf("missing relay setting: %+v", listed)
	}
	check("3")
	approve(3, "3", "3")
	var stored assistant.Settings
	if found, err := store.Setting(ctx, settings.ProfileKey, &stored); err != nil || !found || stored.RelayMaxHops != 3 {
		t.Fatalf("explicit default was not saved: %d, %v", stored.RelayMaxHops, err)
	}
	approve(1, "3", "1")
	for _, invalid := range []any{nil, -1, 0, 11, 1.5, "4", false, ""} {
		if result := set(invalid); !result.IsError || len(hub.cards) != 0 {
			t.Fatalf("invalid value %v: %+v", invalid, result)
		}
	}
	check("1")
	approve(10, "1", "10")
	service, hub = newManager()
	check("10")
	approve("default", "10", "3")
	if status, policy, _ := putPolicyHTTP(t, service, `{"orchestration_policy":"autonomous","confirm_autonomous":true}`); status != http.StatusOK || policy != permissions.OrchestrationAutonomous {
		t.Fatalf("switch to autonomous: status %d, policy %q", status, policy)
	}
	check("5")
	var profile map[string]any
	if found, err := store.Setting(ctx, settings.ProfileKey, &profile); err != nil || !found {
		t.Fatalf("read persisted profile: found %t, error %v", found, err)
	}
	if _, exists := profile["relay_max_hops"]; exists {
		t.Fatal("reset left a stored override")
	}
}
