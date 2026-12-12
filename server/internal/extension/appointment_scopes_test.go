package extension

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/extwire"
)

func TestAppointmentScopesAreRPCOnly(t *testing.T) {
	for _, scope := range []string{ScopeAppointmentsRead, ScopeAppointmentsManage, ScopeAppointmentsCall} {
		if !slices.Contains(HubScopes, scope) || InEveryScope(scope) || (Permissions{HubAPI: true}).coversScopeConsent(scope) {
			t.Fatalf("%s must be granted by name", scope)
		}
		if _, ok := ScopeTitle(scope); !ok {
			t.Fatalf("missing consent text for %s", scope)
		}
		for route, grant := range extwire.RouteScopes {
			if grant == scope {
				t.Errorf("%s unexpectedly authorizes %s", scope, route)
			}
		}
	}
}
