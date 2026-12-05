//go:build !assistant_shard || assistant_launcher

package assistant

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// A caller's model is held to the launcher's own list before anything starts: a bare family name ("gemini") becomes
// the launcher's model of that family instead of reaching it as a model ID, and a model of a family the launcher
// lists none of is refused with the models it lists. Unknown lists and same-family IDs go on unchanged.
func TestFitStartModelMapsFamiliesAndRefusesMismatches(t *testing.T) {
	s, f := mainChatFixture(t)
	ctx := context.Background()
	f.agentModels = map[string][]proto.AgentModel{
		"agy-rt": {{ID: "gemini-9-pro"}, {ID: "gemini-9-flash", Default: true}, {ID: "claude-model-x"}},
		"gw":     {{ID: "claude-model-x", Default: true}, {ID: "claude-model-y"}},
		"claude": {{ID: "default", Default: true}, {ID: "claude-model-x"}}, // an alias of no family: nothing is refused
	}
	m := Device{ID: "server", Name: "server"}
	for _, l := range []string{"agy-rt", "gw", "claude"} {
		s.launcherModelSet(ctx, m.ID, l) // read as a start's earlier list read would have (cachedLauncherModels)
	}
	for _, tc := range []struct {
		name, launcher, agent, model, want string
		refused                            bool
	}{
		{name: "gemini on agy: its default Gemini model", launcher: "agy-rt", model: "gemini", want: "gemini-9-flash"},
		{name: "a family name in any case", launcher: "agy-rt", model: " Gemini ", want: "gemini-9-flash"},
		{name: "claude on agy: the first Claude model it lists", launcher: "agy-rt", model: "claude", want: "claude-model-x"},
		{name: "a listed model stays", launcher: "agy-rt", model: "gemini-9-pro", want: "gemini-9-pro"},
		{name: "an unlisted model of a listed family stays", launcher: "agy-rt", model: "gemini-10-preview", want: "gemini-10-preview"},
		{name: "gpt on agy: refused", launcher: "agy-rt", model: "gpt", refused: true},
		{name: "a GPT model on agy: refused", launcher: "agy-rt", model: "gpt-9", refused: true},
		{name: "gemini on a Claude-only launcher: refused", launcher: "gw", model: "gemini", refused: true},
		{name: "a Gemini model on a Claude-only launcher: refused", launcher: "gw", model: "gemini-9-pro", refused: true},
		{name: "a model of no known family stays", launcher: "gw", model: "vendor-model-z", want: "vendor-model-z"},
		{name: "a launcher whose list is unknown runs its own default for its own family", launcher: "cx", agent: "codex", model: "gpt", want: ""},
		{name: "a launcher whose list is unknown is refused another family's bare name", launcher: "cx", agent: "codex", model: "gemini", refused: true},
		{name: "an unknown list keeps a model ID", launcher: "cx", agent: "codex", model: "gemini-9-pro", want: "gemini-9-pro"},
		{name: "a list with names of no family refuses nothing", launcher: "claude", model: "gemini-9-pro", want: "gemini-9-pro"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			params := map[string]any{"launcher": tc.launcher, "model": tc.model, "explicit_model": tc.model}
			err := s.fitStartModel(ctx, m, startPick{launcher: tc.launcher, model: tc.model}, startAgent{agent: tc.agent}, params)
			if tc.refused {
				var msg *i18n.Message
				if !errors.As(err, &msg) || msg.Key != "assistant-tasks.model_not_on_launcher" {
					t.Fatalf("err = %v, want model_not_on_launcher", err)
				}
				if text := i18n.Localize(err, i18n.En); !strings.Contains(text, tc.launcher) || !strings.Contains(text, "Its models:") {
					t.Fatalf("refusal %q does not name the launcher and its models", text)
				}
				return
			}
			if tc.want == "" {
				if _, set := params["model"]; err != nil || set || params["explicit_model"] != nil {
					t.Fatalf("params = %v, err = %v; want the model left out for the launcher's default", params, err)
				}
				return
			}
			if err != nil || params["model"] != tc.want || params["explicit_model"] != tc.want {
				t.Fatalf("params = %v, err = %v; want model %q", params, err, tc.want)
			}
		})
	}
	// A model ID a tier or the agent.new binding chose (not the caller's own) is not this check's.
	params := map[string]any{"launcher": "gw", "model": "gemini-9-pro"}
	if err := s.fitStartModel(ctx, m, startPick{}, startAgent{agent: "claude"}, params); err != nil || params["model"] != "gemini-9-pro" {
		t.Fatalf("a model ID the caller did not name was touched: %v, %v", params, err)
	}
	// A bare family name is never a model ID, whoever chose it: a tier's or Model configuration's is held too.
	params = map[string]any{"launcher": "agy-rt", "model": "gemini", "explicit_model": "gemini"}
	if err := s.fitStartModel(ctx, m, startPick{}, startAgent{agent: "agy"}, params); err != nil ||
		params["model"] != "gemini-9-flash" || params["explicit_model"] != "gemini-9-flash" {
		t.Fatalf("a tier's bare family name was not fitted: %v, %v", params, err)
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
