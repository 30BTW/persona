package integration_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
)

// The switches of the background and suggestion features show what is in effect: their default while nothing is saved,
// then what the owner chose, also when it equals the default.
func TestBackgroundSwitchEffectiveValues(t *testing.T) {
	for key, unset := range map[string]bool{
		"inbox_triage_enabled": true, "inbox_translate_enabled": true, "schedules_paused": false, "rule_suggestions_enabled": true, "direction_decisions_wait": false,
	} {
		t.Run(key, func(t *testing.T) {
			hub := newBatchTestHub("en", true, assistant.Device{ID: "server", Name: "Server", Home: "/home/dev", Online: true})
			svc := newTwoTierService(t, hub, newDurableBatchMemStore())
			shown := func(method, body string) bool {
				t.Helper()
				rec := assistantHTTPRequest(t, svc, method, "/api/v1/assistant", "assistant", "full", body)
				var view map[string]json.RawMessage
				if err := json.Unmarshal(rec.Body.Bytes(), &view); rec.Code != http.StatusOK || err != nil {
					t.Fatalf("%s %s: %d %v %s", method, body, rec.Code, err, rec.Body)
				}
				var on bool
				if err := json.Unmarshal(view[key], &on); err != nil {
					t.Fatalf("%s %s: %s = %s: %v", method, body, key, view[key], err)
				}
				return on
			}
			if got := shown(http.MethodGet, ""); got != unset {
				t.Fatalf("with nothing saved: %t, want %t", got, unset)
			}
			for _, on := range []bool{false, true} {
				put := shown(http.MethodPut, fmt.Sprintf(`{%q:%t}`, key, on))
				if got := shown(http.MethodGet, ""); put != on || got != on {
					t.Fatalf("saved %t: answered %t, read back %t", on, put, got)
				}
			}
			// A write of something else keeps it.
			shown(http.MethodPut, fmt.Sprintf(`{%q:false}`, key))
			if shown(http.MethodPut, `{"next_suggestions":true}`) {
				t.Fatal("another setting's write switched it back on")
			}
		})
	}
}

// kb_topics is always on: GET always returns true (even when a legacy stored profile had false), PUT tolerates legacy
// kb_topics payloads without 400, and assistant.kb_topics is no longer in the editable persona_settings catalog.
func TestKBTopicsAlwaysOnAndLegacyPUTCompatible(t *testing.T) {
	ctx := t.Context()
	store := newDurableBatchMemStore()
	if err := store.PutSetting(ctx, "assistant", map[string]any{"kb_topics": false}); err != nil {
		t.Fatal(err)
	}
	hub := newBatchTestHub("en", true, assistant.Device{ID: "server", Name: "Server", Home: "/home/dev", Online: true})
	svc := newTwoTierService(t, hub, store)

	readView := func(method, body string) map[string]json.RawMessage {
		t.Helper()
		rec := assistantHTTPRequest(t, svc, method, "/api/v1/assistant", "assistant", "full", body)
		var view map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &view); rec.Code != http.StatusOK || err != nil {
			t.Fatalf("%s %s: %d %v %s", method, body, rec.Code, err, rec.Body)
		}
		return view
	}
	view := readView(http.MethodGet, "")
	for _, key := range []string{"kb_topics", "task_lessons", "memory_dreaming"} {
		var on bool
		if err := json.Unmarshal(view[key], &on); err != nil || !on {
			t.Fatalf("GET /api/v1/assistant %s = %s (err=%v), want true", key, view[key], err)
		}
	}
	view = readView(http.MethodPut, `{"kb_topics":false}`)
	var kbTopics bool
	if err := json.Unmarshal(view["kb_topics"], &kbTopics); err != nil || !kbTopics {
		t.Fatalf("legacy PUT kb_topics=false: kb_topics = %s (err=%v), want true", view["kb_topics"], err)
	}
	res := callSettingsTool(ctx, svc, "c1", map[string]string{"action": "list", "category": "assistant", "query": "kb_topics"})
	if text := toolText(res); strings.Contains(text, "assistant.kb_topics") {
		t.Fatalf("assistant.kb_topics should not appear in persona_settings list: %s", text)
	}
}
