package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings/prvalidation"
	"github.com/nwverse/persona/server/internal/assistant/settingsmeta"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/modapi"
)

func TestPRValidationSettingsHTTPAndTool(t *testing.T) {
	store := &platformtest.MemStore{}
	hub := newTrustSettingsTestHub(assistant.Device{ID: "server", Online: true, Reachable: true})
	s := assistant.New(assistant.Options{
		Hub: hub, Store: func() assistant.Store { return store }, Modules: []modapi.Module{}, Logf: t.Logf,
	})
	request := func(method, body string, want int) map[string]any {
		t.Helper()
		r := httptest.NewRequestWithContext(t.Context(), method, "/api/v1/assistant", strings.NewReader(body))
		r.Header.Set(assistantwire.ManagerHeader, "assistant")
		r.Header.Set(assistant.RoleHeader, "full")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		if w.Code != want {
			t.Fatalf("%s %s: status %d body %s, want %d", method, body, w.Code, w.Body.String(), want)
		}
		var out map[string]any
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return out
	}

	// Defaults keep strict behavior: require_delivery_pr=true, pr_url_prefixes empty.
	view := request(http.MethodGet, "", http.StatusOK)
	if got := view["require_delivery_pr"]; got != true {
		t.Fatalf("default GET require_delivery_pr = %v, want true", got)
	}
	if got := view["pr_url_prefixes"]; got != nil {
		t.Fatalf("default GET pr_url_prefixes = %v, want nil", got)
	}

	// Metadata sidecar advertises both keys with matching defaults.
	if metaView, ok := settingsmeta.New(true).View(); !ok {
		t.Fatal("settingsmeta sidecar disabled")
	} else {
		seen := map[string]string{}
		for _, entry := range metaView.Entries {
			seen[string(entry.Key)] = string(entry.Default)
		}
		if seen[prvalidation.CatalogRequireDeliveryPRKey] != "bool:true" {
			t.Fatalf("settingsmeta default for %s = %q, want bool:true", prvalidation.CatalogRequireDeliveryPRKey, seen[prvalidation.CatalogRequireDeliveryPRKey])
		}
		if seen[prvalidation.CatalogPRURLPrefixesKey] != "empty:list" {
			t.Fatalf("settingsmeta default for %s = %q, want empty:list", prvalidation.CatalogPRURLPrefixesKey, seen[prvalidation.CatalogPRURLPrefixesKey])
		}
	}

	// Invalid prefixes are rejected with 400 on HTTP PUT and error on persona_settings set.
	request(http.MethodPut, `{"pr_url_prefixes":["javascript:alert(1)"]}`, http.StatusBadRequest)
	res := s.Tool(t.Context(), assistant.ToolCall{
		Name:      "persona_settings",
		Arguments: json.RawMessage(`{"action":"set","key":"assistant.pr_url_prefixes","value":["ftp://code.example.com/"]}`),
	})
	if !res.IsError {
		t.Fatalf("invalid pr_url_prefixes via tool succeeded: %q", res.Content[0].Text)
	}

	// Valid HTTP PUT updates both settings and persists normalized prefixes.
	updated := request(http.MethodPut, `{"require_delivery_pr":false,"pr_url_prefixes":["https://Code.Example.com"]}`, http.StatusOK)
	if updated["require_delivery_pr"] != false {
		t.Fatalf("updated require_delivery_pr = %v, want false", updated["require_delivery_pr"])
	}
	prefixes, _ := updated["pr_url_prefixes"].([]any)
	if len(prefixes) != 1 || prefixes[0] != "https://code.example.com/" {
		t.Fatalf("updated pr_url_prefixes = %v, want [https://code.example.com/]", updated["pr_url_prefixes"])
	}

	// persona_settings get reflects the persisted settings.
	r := s.Tool(t.Context(), assistant.ToolCall{
		Name:      "persona_settings",
		Arguments: json.RawMessage(`{"action":"get","key":"assistant.require_delivery_pr"}`),
	})
	if r.IsError || strings.TrimSpace(r.Content[0].Text) != "false" {
		t.Fatalf("persona_settings get require_delivery_pr = %q (err=%v), want false", r.Content[0].Text, r.IsError)
	}
	r = s.Tool(t.Context(), assistant.ToolCall{
		Name:      "persona_settings",
		Arguments: json.RawMessage(`{"action":"get","key":"assistant.pr_url_prefixes"}`),
	})
	if r.IsError || strings.TrimSpace(r.Content[0].Text) != "https://code.example.com/" {
		t.Fatalf("persona_settings get pr_url_prefixes = %q (err=%v), want https://code.example.com/", r.Content[0].Text, r.IsError)
	}
}
