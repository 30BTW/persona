package extension

import (
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The built-in voice extension reports its calls on a relayed manager with a token of every scope (hub_api, the old
// way): assistant.live_calls.report is therefore in every scope, opens only the report routes, and is worded in every
// language. GET /api/v1/ws needs agents.read, as a scoped device's socket does.
func TestAssistantLiveCallsReportScope(t *testing.T) {
	scope := ScopeAssistantLiveCallsReport
	if scope != extwire.ScopeAssistantLiveCallsReport {
		t.Fatalf("scope alias %q", scope)
	}
	if !slices.Contains(HubScopes, scope) || !InEveryScope(scope) || !slices.Contains(EveryScope(), scope) {
		t.Fatalf("%s must be listed and covered by the legacy full-hub grant", scope)
	}
	if full := (Permissions{HubAPI: true}); !full.FullHub() || !full.HasAnyScope([]string{scope}) || !full.HasAnyScope([]string{ScopeAgentsRead}) {
		t.Fatalf("the legacy full-hub grant must carry %s and %s", scope, ScopeAgentsRead)
	}
	for _, lang := range []i18n.Lang{i18n.En, i18n.ZhHans, i18n.Ja} {
		title, ok := ScopeTitleIn(lang, scope)
		if !ok || title == "" || strings.Contains(title, "extension-permissions.") {
			t.Errorf("%s: missing title for %s: %q", lang, scope, title)
		}
	}
	for _, route := range []string{"PUT /api/v1/assistant/live-calls/{id}", "DELETE /api/v1/assistant/live-calls/{id}"} {
		if got := extwire.RouteScopes[route]; got != scope {
			t.Errorf("%s needs %q, want %s", route, got, scope)
		}
	}
	for _, route := range []string{"GET /api/v1/assistant/live-calls", "POST /api/v1/assistant/live-calls/{id}/end"} {
		if got, ok := extwire.RouteScopes[route]; ok {
			t.Errorf("%s is opened to extensions by %s", route, got)
		}
	}
	if got := extwire.RouteScopes["GET /api/v1/ws"]; got != ScopeAgentsRead {
		t.Errorf("GET /api/v1/ws needs %q, want %s", got, ScopeAgentsRead)
	}
}
