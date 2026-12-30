package models

import (
	"context"
	"fmt"
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/proto"
)

// tierHost is serviceHost with the unified global permission tier set.
type tierHost struct {
	*serviceHost
	tier string
}

func (h *tierHost) Settings(ctx context.Context) SettingsView {
	return h.serviceHost.Settings(ctx).WithPermissionTier(h.tier)
}

// kiroOn is the Kiro runtime's launcher as a computer reports it, taking modes (none: every mode).
func kiroOn(modes ...string) proto.Launcher {
	l := proto.Launcher{Name: "kiro", Source: "kiro", Agent: "kiro", Assistant: true}
	if len(modes) > 0 {
		l.PermissionModes = proto.PermissionModeSetOf(modes...)
	}
	return l
}

func saveAgentNewMode(t *testing.T, s *Component, mode string) (int, string) {
	t.Helper()
	p := purposeOf(t, s, "agent.new")
	r := modelRequest(s, http.MethodPatch, "agent.new", fmt.Sprintf(`{"revision":%d,"provider":"launcher.kiro","permission_mode":%q}`, p.Revision, mode))
	return r.Code, r.Body.String()
}

// #44423 review: the same runtime's launcher on several computers takes the modes any of them takes, as
// LauncherViewsFrom joins them for a purpose bound to no computer (an empty set takes every mode), whatever order the
// computers come in.
func TestAgentsDefaultOnARuntimeJoinsItsComputersPermissionModes(t *testing.T) {
	for _, tc := range []struct {
		name         string
		server, mac  proto.Launcher
		take, refuse []string
	}{
		{"joined sets", kiroOn("default"), kiroOn("bypassPermissions"), []string{"default", "bypassPermissions"}, []string{"plan"}},
		{"joined sets, other order", kiroOn("bypassPermissions"), kiroOn("default"), []string{"default", "bypassPermissions"}, []string{"plan"}},
		{"a computer with no set", kiroOn("default"), kiroOn(), []string{"default", "bypassPermissions", "plan"}, nil},
		{"a computer with no set first", kiroOn(), kiroOn("default"), []string{"default", "bypassPermissions", "plan"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := scopeService(t)
			f.mu.Lock()
			// scopeService also has an online "work" node; explicitly report that it offers no launchers.
			f.zshrc = map[string][]proto.Launcher{"server": {tc.server}, "mac": {tc.mac}, "work": {}}
			f.mu.Unlock()
			for _, mode := range tc.take {
				if code, body := saveAgentNewMode(t, s, mode); code != http.StatusOK {
					t.Fatalf("%s: %d %s", mode, code, body)
				}
			}
			for _, mode := range tc.refuse {
				if code, _ := saveAgentNewMode(t, s, mode); code != http.StatusBadRequest {
					t.Fatalf("%s: %d; want 400", mode, code)
				}
			}
		})
	}
}

// #44423 review: reading New Agents' purpose resolves the global permission tier against the runtime launcher's own
// modes, as ValidateModel does: Kiro takes default and Allow all only, so acceptEdits falls back to default.
func TestAgentsDefaultOnARuntimeResolvesTheTierAgainstItsModes(t *testing.T) {
	s, f, _ := modelService(t)
	f.mu.Lock()
	f.zshrc = map[string][]proto.Launcher{"server": {kiroOn("default", "bypassPermissions"), {Name: "cc", Source: "zshrc"}}}
	f.zshrc["server"][0].DisplayName = "Kiro CLI"
	f.mu.Unlock()
	s.host = &tierHost{serviceHost: f, tier: "acceptEdits"}
	if code, body := patchAgentNew(t, s, "launcher.kiro"); code != http.StatusOK {
		t.Fatalf("saving kiro: %d %s", code, body)
	}
	p := purposeOf(t, s, "agent.new")
	// The resolved binding names the runtime's launcher as its picker does, not by its provider id.
	if p.EffectiveResolved == nil || p.EffectiveResolved.ProviderName != "Kiro CLI" {
		t.Fatalf("effective resolved on kiro: %+v; want provider name %q", p.EffectiveResolved, "Kiro CLI")
	}
	ep := p.EffectivePermission
	if ep == nil || ep.Mode != proto.ModeDefault {
		t.Fatalf("effective permission on kiro with tier acceptEdits: %+v; want %q", ep, proto.ModeDefault)
	}
	if code, _ := saveAgentNewMode(t, s, ep.Mode); code != http.StatusOK {
		t.Fatalf("the resolved mode %q does not save", ep.Mode)
	}
}
