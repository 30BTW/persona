package models

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// patchAgentNew saves provider as New Agents' default through Model settings, as the apps do.
func patchAgentNew(t *testing.T, s *Component, provider string) (int, string) {
	t.Helper()
	p := purposeOf(t, s, "agent.new")
	r := modelRequest(s, http.MethodPatch, "agent.new", fmt.Sprintf(`{"revision":%d,"provider":%q}`, p.Revision, provider))
	return r.Code, r.Body.String()
}

// New Agents may default to a runtime's launcher (Kiro, DSH) that the New Agent picker offers but Model settings'
// provider list leaves out (#44338), as the main chat may (#11772): saving it is not "Provider missing", and its status
// is the one any launcher gets.
func TestAgentsDefaultOnARuntimeIsNotMissing(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	f.mu.Lock()
	f.zshrc = map[string][]proto.Launcher{"server": {{Name: "kiro", Source: "kiro", Agent: "kiro", Assistant: true}, {Name: "cc", Source: "zshrc"}}}
	f.mu.Unlock()
	if names := pickerNamesL1(t, s, "agent.new"); !slices.Contains(names, "kiro") {
		t.Fatalf("New Agent's picker does not offer kiro, so this proves nothing: %v", names)
	}
	if slices.ContainsFunc(s.ModelProviders(ctx), func(v ModelProvider) bool { return v.ID == "launcher.kiro" }) {
		t.Fatal("the provider list names kiro, so this proves nothing")
	}
	if code, body := patchAgentNew(t, s, "launcher.kiro"); code != http.StatusOK {
		t.Fatalf("saving kiro as New Agents' default: %d %s", code, body)
	}
	if p := purposeOf(t, s, "agent.new"); p.Effective.Provider != "launcher.kiro" || p.Status != ModelUnverified || p.ProviderIncompatible {
		t.Fatalf("agent.new on kiro: %+v; want status %q", p, ModelUnverified)
	}
}

// A runtime's launcher no computer's picker offers is still missing, and a launcher the provider list does name keeps
// its own compatibility check.
func TestAgentsDefaultOnAMissingRuntimeIsMissing(t *testing.T) {
	s, f, _ := modelService(t)
	f.mu.Lock()
	f.zshrc = map[string][]proto.Launcher{"server": {{Name: "cc", Source: "zshrc"}}}
	f.mu.Unlock()
	code, body := patchAgentNew(t, s, "launcher.kiro")
	if missing := i18n.T(i18n.Default, "assistant-models.err_provider_missing"); code != http.StatusBadRequest || !strings.Contains(body, missing) {
		t.Fatalf("a runtime no computer offers: %d %s; want %q", code, body, missing)
	}
	if code, body := patchAgentNew(t, s, "launcher.cc"); code != http.StatusOK {
		t.Fatalf("a listed launcher: %d %s", code, body)
	}
}
