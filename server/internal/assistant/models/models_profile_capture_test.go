package models

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func putCaptureRecord(t *testing.T, s *Component, id string, binding assistantwire.ModelBinding) {
	t.Helper()
	if err := s.host.Store().PutSetting(context.Background(), ModelRecordKey(id), ModelRecord{
		Revision: 0,
		Binding:  binding,
	}); err != nil {
		t.Fatal(err)
	}
}

func codexCaptureModels() []proto.AgentModel {
	return []proto.AgentModel{
		{
			ID:            "gpt-6.2-astra",
			Name:          "GPT-6.2 Astra",
			Efforts:       []string{"low", "medium", "high", "xhigh"},
			DefaultEffort: "high",
			Default:       true,
		},
		{ID: "gpt-6.2-mini", Name: "GPT-6.2 Mini", Efforts: []string{"low", "medium", "high"}, DefaultEffort: "medium"},
	}
}

// codexCaptureService wires an unmanaged codex launcher whose local settings select
// gpt-6.2-astra with xhigh effort; the returned counter counts codex.settings probes.
func codexCaptureService(t *testing.T, answer nodeAnswer) (*Component, *serviceHost, *int) {
	t.Helper()
	s, f, _ := modelService(t)
	settingsCalls := 0
	f.hello.Models.Launchers = map[string][]assistantwire.ConfiguredLauncher{
		"server": {{Launcher: proto.Launcher{Name: "codex", Agent: "codex"}, AgentType: "codex"}},
	}
	f.zshrc = map[string][]proto.Launcher{
		"server": {{Name: "codex", Agent: "codex", Source: "zshrc"}},
	}
	f.answerNode("codex.settings", func(device string, raw json.RawMessage) (any, error) {
		settingsCalls++
		return answer(device, raw)
	})
	f.answerNode(assistantwire.DeviceLaunchersModels, func(_ string, _ json.RawMessage) (any, error) {
		return proto.LauncherModels{Agent: "codex", Models: codexCaptureModels()}, nil
	})
	return s, f, &settingsCalls
}

func codexSettingsAnswer(_ string, _ json.RawMessage) (any, error) {
	return map[string]any{
		"settings": []map[string]any{
			{"key": "model", "value": "gpt-6.2-astra"},
			{"key": "model_reasoning_effort", "value": "xhigh", "default": "medium"},
		},
	}, nil
}

func warmCodexModelRows(t *testing.T, s *Component) {
	t.Helper()
	if rm := request(s, http.MethodGet, "/api/v1/model-config/providers/launcher.codex/models", ""); rm.Code != http.StatusOK {
		t.Fatalf("warm codex models = %d %s", rm.Code, rm.Body.String())
	}
}

func putProfile(t *testing.T, s *Component, id, body string) ModelProfileView {
	t.Helper()
	res := request(s, http.MethodPut, "/api/v1/model-profiles/"+id, body)
	if res.Code != http.StatusOK {
		t.Fatalf("PUT profile %s = %d %s", id, res.Code, res.Body.String())
	}
	var view ModelProfilesView
	if err := json.Unmarshal(res.Body.Bytes(), &view); err != nil {
		t.Fatalf("decode profile view: %v", err)
	}
	idx := slices.IndexFunc(view.Profiles, func(p ModelProfileView) bool { return p.ID == id })
	if idx < 0 {
		t.Fatalf("profile %q missing from view %+v", id, view.Profiles)
	}
	return view.Profiles[idx]
}

func profileRevision(t *testing.T, s *Component) int64 {
	t.Helper()
	return profilesOf(t, s).Revision
}

// TestModelProfileCaptureColdCacheProbesLocalDefault clears the local-default cache right before saving and
// still pins the machine's real agy orchestrator default instead of the catalog rows.
func TestModelProfileCaptureColdCacheProbesLocalDefault(t *testing.T) {
	s, f, st := modelService(t)
	f.hello.Models.Launchers = map[string][]assistantwire.ConfiguredLauncher{
		"server": {{Launcher: proto.Launcher{Name: "agy", Agent: "agy"}, AgentType: "agy"}},
	}
	f.zshrc = map[string][]proto.Launcher{
		"server": {{Name: "agy", Agent: "agy", Source: "zshrc"}},
	}
	agyModels := []proto.AgentModel{
		{ID: "gemini-4-neon-high", Name: "Gemini 4 Neon (High)"},
		{ID: "gemini-4-neon-xhigh", Name: "Gemini 4 Neon (XHigh)"},
		{ID: "gemini-4-hydrogen-medium", Name: "Gemini 4 Hydrogen (Medium)"},
		{ID: "gemini-4-hydrogen-high", Name: "Gemini 4 Hydrogen (High)"},
		{
			ID:   "gemini-pro-orchestrator-neon",
			Name: "Orchestrator (Neon)",
			Orchestrator: &proto.OrchestratorSpec{
				DefaultPlanner:  "gemini-4-neon-high",
				DefaultExecutor: "gemini-4-hydrogen-high",
			},
		},
	}
	settingsCalls := 0
	f.answerNode(assistantwire.DeviceLaunchersModels, func(_ string, _ json.RawMessage) (any, error) {
		return proto.LauncherModels{
			Agent:  "agy",
			Models: agyModels,
			LocalDefault: &proto.LocalCLIDefault{
				Model:          "gemini-pro-orchestrator-neon",
				Orchestrator:   &proto.OrchestratorConfig{Planner: "gemini-4-neon-xhigh", Executor: "gemini-4-hydrogen-medium"},
				OriginFile:     "~/.gemini/antigravity-cli/settings.json",
				SettingsTarget: "agy",
			},
		}, nil
	})
	f.answerNode("agy.settings", func(_ string, _ json.RawMessage) (any, error) {
		settingsCalls++
		return map[string]any{
			"settings": []map[string]any{
				{"key": "model", "value": "gemini-pro-orchestrator-neon"},
				{"key": "orchestrator.planner", "value": "gemini-4-neon-xhigh"},
				{"key": "orchestrator.executor", "value": "gemini-4-hydrogen-medium"},
			},
		}, nil
	})
	if err := st.PutSetting(context.Background(), ModelRecordKey("assistant"), ModelRecord{
		Revision: 0,
		Binding:  assistantwire.ModelBinding{Provider: "launcher.agy", Model: "gemini-pro-orchestrator-neon"},
	}); err != nil {
		t.Fatal(err)
	}
	warm := request(s, http.MethodGet, "/api/v1/model-config/providers/launcher.agy/models", "")
	if warm.Code != http.StatusOK {
		t.Fatalf("warm agy models = %d %s", warm.Code, warm.Body.String())
	}
	// The save must not rely on the cache the settings page warmed.
	s.InvalidateLocalDefault("server", "")

	rev := profileRevision(t, s)
	p := putProfile(t, s, "cold-agy", fmt.Sprintf(
		`{"revision":%d,"name":"Cold AGY","capture":true,"pin_resolved":true}`, rev))
	got := p.Purposes["assistant"].Orchestrator
	if got.Planner != "gemini-4-neon-xhigh" || got.Executor != "gemini-4-hydrogen-medium" {
		t.Fatalf("pinned orchestrator = %+v, want xhigh/medium local default", got)
	}
	if settingsCalls != 1 {
		t.Fatalf("agy.settings calls during save = %d, want 1", settingsCalls)
	}
}

// TestModelProfileCaptureCodexPinsLocalModelAndEffort covers a Codex purpose with no explicit model: the save
// pins the machine's local model and effort. An ordinary (non-capture) save must not probe the node.
func TestModelProfileCaptureCodexPinsLocalModelAndEffort(t *testing.T) {
	s, _, settingsCalls := codexCaptureService(t, codexSettingsAnswer)
	putCaptureRecord(t, s, "assistant", assistantwire.ModelBinding{Provider: "launcher.codex"})
	warmCodexModelRows(t, s)
	s.InvalidateLocalDefault("server", "")

	// Ordinary save: no capture, so the local-default probe context is not enabled.
	rev := profileRevision(t, s)
	plain := request(s, http.MethodPut, "/api/v1/model-profiles/plain",
		fmt.Sprintf(`{"revision":%d,"name":"Plain","purposes":{"agent.new":{"model":"gpt-6.2-astra"}}}`, rev))
	if plain.Code != http.StatusOK {
		t.Fatalf("ordinary save = %d %s", plain.Code, plain.Body.String())
	}
	if *settingsCalls != 0 {
		t.Fatalf("ordinary save probed codex.settings %d times, want 0", *settingsCalls)
	}

	rev = profileRevision(t, s)
	p := putProfile(t, s, "codex-local", fmt.Sprintf(
		`{"revision":%d,"name":"Codex Local","capture":true,"pin_resolved":true}`, rev))
	if *settingsCalls != 1 {
		t.Fatalf("capture codex.settings calls = %d, want 1", *settingsCalls)
	}
	got := p.Purposes["assistant"]
	if got.Model != "gpt-6.2-astra" {
		t.Fatalf("pinned model = %q, want gpt-6.2-astra", got.Model)
	}
	if got.Effort != "xhigh" {
		t.Fatalf("pinned effort = %q, want xhigh (local setting, not row default high)", got.Effort)
	}
}

// TestModelProfileCaptureProbeFailureMatchesSettingsPage: when the node read fails (or the computer is offline),
// the saved values are the same fallback the settings page shows.
func TestModelProfileCaptureProbeFailureMatchesSettingsPage(t *testing.T) {
	for _, mode := range []string{"node-error", "offline"} {
		t.Run(mode, func(t *testing.T) {
			s, f, settingsCalls := codexCaptureService(t, func(_ string, _ json.RawMessage) (any, error) {
				return nil, errors.New("codex settings unavailable")
			})
			putCaptureRecord(t, s, "assistant", assistantwire.ModelBinding{Provider: "launcher.codex"})
			warmCodexModelRows(t, s)
			if mode == "offline" {
				f.devices = []assistantwire.Device{{ID: "server", Name: "server", Online: false, Reachable: false}}
			}
			s.InvalidateLocalDefault("server", "")

			page := purposeOf(t, s, "assistant")
			if page.EffectiveResolved == nil {
				t.Fatal("settings page has no resolved binding")
			}
			pageModel, pageEffort := page.EffectiveResolved.Model, page.EffectiveResolved.Effort

			// Force the save's own probe/failure rather than reusing the negative cache from the page read.
			s.InvalidateLocalDefault("server", "")
			*settingsCalls = 0
			rev := profileRevision(t, s)
			p := putProfile(t, s, "failed-capture", fmt.Sprintf(
				`{"revision":%d,"name":"Failed Capture","capture":true,"pin_resolved":true}`, rev))
			got := p.Purposes["assistant"]
			t.Logf("page=%q/%q captured=%q/%q", pageModel, pageEffort, got.Model, got.Effort)
			if got.Model != pageModel || got.Effort != pageEffort {
				t.Fatalf("captured %q/%q differs from settings page %q/%q",
					got.Model, got.Effort, pageModel, pageEffort)
			}
			if got.Model == "gpt-6.2-astra" && got.Effort == "xhigh" {
				t.Fatalf("failed read must not pin the local xhigh default: %+v", got)
			}
			if mode == "node-error" && *settingsCalls != 1 {
				t.Fatalf("save probes = %d, want 1", *settingsCalls)
			}
			if mode == "offline" && *settingsCalls != 0 {
				t.Fatalf("offline save must not call the node, got %d calls", *settingsCalls)
			}
		})
	}
}
