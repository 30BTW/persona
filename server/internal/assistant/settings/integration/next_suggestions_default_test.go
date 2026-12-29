package integration_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settingsmeta"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Suggestions are on until saved off, and every reader of the switch says so: the profile, persona_settings and the
// metadata the apps take the default from.
func TestNextSuggestionsReadersAgree(t *testing.T) {
	hub := newBatchTestHub("en", true, assistant.Device{ID: "server", Name: "Server", Home: "/home/dev", Online: true})
	s := newTwoTierService(t, hub, newDurableBatchMemStore())
	for _, tc := range []struct{ method, body, want string }{
		{http.MethodGet, ``, "true"},
		{http.MethodPut, `{"next_suggestions":false}`, "false"},
		{http.MethodPut, `{"next_suggestions":true}`, "true"},
	} {
		rec := assistantHTTPRequest(t, s, tc.method, "/api/v1/assistant", "assistant", "full", tc.body)
		var view map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &view); err != nil || string(view["next_suggestions"]) != tc.want {
			t.Fatalf("%s %s: %d %v, shown %s, want %s", tc.method, tc.body, rec.Code, err, view["next_suggestions"], tc.want)
		}
		got := toolResultText(callSettingsTool(t.Context(), s, "main-1", map[string]any{"action": "get", "key": settings.NextSuggestionsKey}))
		if strings.TrimSpace(got) != tc.want {
			t.Fatalf("after %s %s persona_settings says %q, want %s", tc.method, tc.body, got, tc.want)
		}
	}
	meta, _ := settingsmeta.New(true).View()
	for _, e := range meta.Entries {
		if e.Key == assistantwire.SettingKey(settings.NextSuggestionsKey) {
			if e.Default != "bool:true" {
				t.Fatalf("metadata default %q, want bool:true", e.Default)
			}
			return
		}
	}
	t.Fatal("no metadata")
}
