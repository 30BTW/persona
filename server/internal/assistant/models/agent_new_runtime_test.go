package models

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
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

// A runtime's launcher the provider list leaves out has a provider record only through its picker entry: a save with
// a model, a later model-only save and an effort all go through the model probe and the effort check, never through a
// missing provider (#44423 review). The probe answers the runtime's own agent; another agent under its name is refused.
func TestAgentsDefaultOnARuntimeChecksItsModelAndEffort(t *testing.T) {
	s, f, _ := modelService(t)
	f.mu.Lock()
	f.zshrc = map[string][]proto.Launcher{"server": {{Name: "kiro", Source: "kiro", Agent: "kiro", Assistant: true}, {Name: "cc", Source: "zshrc"}}}
	f.mu.Unlock()
	var probed []string
	answer := "kiro"
	f.answerNode(assistantwire.DeviceLaunchersModelCheck, func(machine string, raw json.RawMessage) (any, error) {
		var p struct {
			Name  string `json:"name"`
			Model string `json:"model"`
		}
		_ = json.Unmarshal(raw, &p)
		probed = append(probed, machine+"/"+p.Name+"/"+p.Model)
		return map[string]any{"agent": answer}, nil
	})
	save := func(body string) (int, string) {
		p := purposeOf(t, s, "agent.new")
		r := modelRequest(s, http.MethodPatch, "agent.new", fmt.Sprintf(`{"revision":%d,%s}`, p.Revision, body))
		return r.Code, r.Body.String()
	}
	if code, body := save(`"provider":"launcher.kiro","model":"claude-sonnet-5"`); code != http.StatusOK {
		t.Fatalf("kiro with a model: %d %s", code, body)
	}
	if code, body := save(`"model":"claude-haiku-5.5"`); code != http.StatusOK {
		t.Fatalf("a model-only save on kiro: %d %s", code, body)
	}
	if got := strings.Join(probed, ","); got != "server/kiro/claude-sonnet-5,server/kiro/claude-haiku-5.5" {
		t.Fatalf("model probes: %s", got)
	}
	if code, body := save(`"effort":"high"`); code != http.StatusOK {
		t.Fatalf("an effort on kiro: %d %s", code, body)
	}
	if p := purposeOf(t, s, "agent.new"); p.Effective.Provider != "launcher.kiro" || p.Effective.Model != "claude-haiku-5.5" || p.Effective.Effort != "high" {
		t.Fatalf("agent.new after the saves: %+v", p.Effective)
	}
	if code, _ := save(`"effort":"not-a-level"`); code != http.StatusBadRequest {
		t.Fatalf("an unknown effort on kiro: %d; want 400", code)
	}
	answer = "dsh" // the computer runs another agent under kiro's name
	if code, body := save(`"model":"other-model"`); code != http.StatusBadRequest {
		t.Fatalf("a probe naming another agent: %d %s; want 400", code, body)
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
