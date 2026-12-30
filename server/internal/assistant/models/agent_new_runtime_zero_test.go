package models

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

func saveAgentNewOn(t *testing.T, s *Component, provider, mode string) int {
	t.Helper()
	p := purposeOf(t, s, "agent.new")
	return modelRequest(s, http.MethodPatch, "agent.new", fmt.Sprintf(`{"revision":%d,"provider":%q,"permission_mode":%q}`, p.Revision, provider, mode)).Code
}

// #44732 review: an empty mode set means every mode only for an agent whose empty set has its default modes. pi has
// none (dispatchcap: no modes without an advertised set), so a computer reporting pi with no set adds nothing and
// does not drop another computer's explicit set, in either order. Kiro (the standard profile) keeps "no set = every
// mode".
func TestAgentsDefaultOnARuntimeJoinsAnEmptySetByItsAgent(t *testing.T) {
	pi := func(modes ...string) proto.Launcher {
		l := proto.Launcher{Name: "pi-rt", Source: "pi", Agent: "pi", Assistant: true}
		if len(modes) > 0 {
			l.PermissionModes = proto.PermissionModeSetOf(modes...)
		}
		return l
	}
	for _, tc := range []struct {
		name         string
		provider     string
		server, mac  proto.Launcher
		take, refuse []string
	}{
		{"pi, explicit first", "launcher.pi-rt", pi("default", "bypassPermissions"), pi(), []string{"default", "bypassPermissions"}, []string{"plan"}},
		{"pi, empty first", "launcher.pi-rt", pi(), pi("default", "bypassPermissions"), []string{"default", "bypassPermissions"}, []string{"plan"}},
		{"kiro, explicit first", "launcher.kiro", kiroOn("default"), kiroOn(), []string{"default", "plan", "bypassPermissions"}, nil},
		{"kiro, empty first", "launcher.kiro", kiroOn(), kiroOn("default"), []string{"default", "plan", "bypassPermissions"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := scopeService(t)
			f.mu.Lock()
			// scopeService also has an online "work" node; explicitly report that it offers no launchers.
			f.zshrc = map[string][]proto.Launcher{"server": {tc.server}, "mac": {tc.mac}, "work": {}}
			f.mu.Unlock()
			for _, mode := range tc.take {
				if code := saveAgentNewOn(t, s, tc.provider, mode); code != http.StatusOK {
					t.Fatalf("%s: %d; want 200", mode, code)
				}
			}
			for _, mode := range tc.refuse {
				if code := saveAgentNewOn(t, s, tc.provider, mode); code != http.StatusBadRequest {
					t.Fatalf("%s: %d; want 400", mode, code)
				}
			}
		})
	}
}
