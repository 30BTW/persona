//go:build !assistant_shard || assistant_launcher

package assistant

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestFitStartModelMapsFamiliesAndRefusesMismatches(t *testing.T) {
	s, f := mainChatFixture(t)
	ctx := context.Background()
	f.launcherList = []proto.Launcher{
		{Name: "agy-rt", Agent: "agy", Source: "zshrc"},
		{Name: "gw", Agent: "claude", Source: "zshrc"},
		{Name: "claude", Agent: "claude", Source: "path"},
		{Name: "cx", Agent: "codex", Source: "zshrc"},
	}
	f.agentModels = map[string][]proto.AgentModel{
		"agy-rt": {{ID: "gemini-9-pro"}, {ID: "gemini-9-flash", Default: true}, {ID: "claude-model-x"}},
		"gw":     {{ID: "claude-model-x", Default: true}, {ID: "claude-model-y"}},
		"claude": {{ID: "default", Default: true}, {ID: "claude-model-x"}},
	}
	for _, tc := range []struct {
		name, launcher, model, want string
		refused                     bool
	}{
		{"gemini on agy", "agy-rt", "gemini", "gemini-9-flash", false},
		{"case-insensitive family", "agy-rt", " Gemini ", "gemini-9-flash", false},
		{"claude on agy", "agy-rt", "claude", "claude-model-x", false},
		{"listed model stays", "agy-rt", "gemini-9-pro", "gemini-9-pro", false},
		{"gpt on agy refused", "agy-rt", "gpt", "", true},
		{"gpt-9 on agy refused", "agy-rt", "gpt-9", "", true},
		{"gemini on claude-only refused", "gw", "gemini", "", true},
		{"gemini-9-pro on claude-only refused", "gw", "gemini-9-pro", "", true},
		{"unknown-list own family", "cx", "gpt", "", false},
		{"unknown-list other family refused", "cx", "gemini", "", true},
		{"unknown-list model ID", "cx", "gemini-9-pro", "gemini-9-pro", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r, _, err := s.testResolve(ctx, assistantwire.LaunchDraftInput{Machine: "server", Launcher: tc.launcher, Model: tc.model}, true)
			if tc.refused {
				if err == nil {
					t.Fatalf("expected refusal, got %+v", r)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			params := map[string]any{}
			s.models().ApplyResolvedToParams(ctx, r, params)
			if tc.want != "" && (params["model"] != tc.want || params["explicit_model"] != tc.want) {
				t.Fatalf("params = %v; want model %q", params, tc.want)
			}
		})
	}
}

// A start whose launcher refused its model ("Unknown model ID: gemini") suggests that same launcher first: retried
// with only its name, it runs its own default model. agy is no longer left out because it is the one that failed.
func TestRetryLaunchersKeepTheLauncherAfterAModelFailure(t *testing.T) {
	f := newFakeHub().withMachine()
	f.sessions["box"] = nil
	f.devices = []Device{
		{ID: "server", Name: "server", Home: "/home/u", Online: true, Reachable: true},
		{ID: "box", Name: "box", Home: "/home/u", Online: true, Reachable: true, ClaudeVersion: "2.1.300"},
	}
	f.launcherList = []proto.Launcher{
		{Name: "work", Agent: "claude", Source: "zshrc"},
		{Name: "agy", Agent: "agy", Source: proto.HostAgy},
	}
	s := newTestService(t, f)
	ctx := context.Background()
	m := f.devices[1]
	task := PlanTask{Machine: "box", Launcher: "agy", Model: "gemini", Title: "Draft a synthetic summary",
		ErrorArgs: map[string]string{"launcher": "agy"}}
	got := s.retryLaunchers(ctx, m, task, errors.New("Unknown model ID: gemini"))
	if len(got) == 0 || got[0] != "agy" {
		t.Fatalf("retryLaunchers after a model failure = %v, want agy first", got)
	}
	if !slices.Contains(got, "claude") && !slices.Contains(got, "work") {
		t.Fatalf("retryLaunchers dropped the other launchers: %v", got)
	}
	// Any other launcher failure still suggests only the others.
	got = s.retryLaunchers(ctx, m, task, errors.New("401 Unauthorized: invalid api key"))
	if slices.Contains(got, "agy") {
		t.Fatalf("retryLaunchers after an auth failure = %v, want agy left out", got)
	}
}
