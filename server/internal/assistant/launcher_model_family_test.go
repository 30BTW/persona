//go:build !assistant_shard || assistant_launcher

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// A bare family name ("gemini", "gpt", "claude") is never a model ID: whichever start path carries it (agent_start,
// task_plan's task start, a tier or one of its candidates, a2a_send's tier, an owner hand-off), the node is sent the
// launcher's model of that family, or no model at all for the launcher's own default, never the bare name, and it is
// refused before anything runs where neither holds. These are the regressions behind "Unknown model ID: gemini".

func familyModelFixture(t *testing.T, agyModels []proto.AgentModel) (*Service, *fakeHub) {
	t.Helper()
	s, f := newSpeedAgentService11141(t)
	f.agentModels = map[string][]proto.AgentModel{"agy": agyModels, "codex": {{ID: "gpt-test-main", Default: true}}}
	return s, f
}

var agyFamilyList = []proto.AgentModel{{ID: "claude-test-x"}, {ID: "gemini-test-pro"}, {ID: "gemini-test-neon-xhigh", Default: true}}

// agentStartOnce runs agent_start with args, approving its card, and answers the one session.start it sent.
func agentStartOnce(t *testing.T, s *Service, f *fakeHub, args string) (proto.ToolResult, map[string]any) {
	t.Helper()
	out := runSpeedTool11141(t, s, f, ToolCall{MachineID: "server", SessionID: "sleep-000-0000", Name: "agent_start",
		Arguments: json.RawMessage(`{"machine":"server","cwd":"/home/me/src/app","prompt":"check the build",` + args + `}`)}, true)
	starts := startsOf(f)
	if out.result.IsError {
		if len(starts) != 0 {
			t.Fatalf("a refused start reached the node: %v", starts)
		}
		return out.result, nil
	}
	if len(starts) != 1 {
		t.Fatalf("agent_start(%s): starts = %v, result %+v", args, starts, out.result)
	}
	return out.result, starts[0]
}

// The live failure: agent_start(launcher agy, model gemini) on a computer whose agy lists its models. The fit named
// the concrete model, but the launcher was not swapped and the bare name went out anyway.
func TestAgentStartSendsTheFittedModelWithoutASwap(t *testing.T) {
	s, f := familyModelFixture(t, agyFamilyList)
	res, st := agentStartOnce(t, s, f, `"launcher":"agy","model":"gemini"`)
	if res.IsError {
		t.Fatalf("agent_start: %+v", res)
	}
	if st["launcher"] != "agy" || st["model"] != "gemini-test-neon-xhigh" || st["explicit_model"] != "gemini-test-neon-xhigh" {
		t.Fatalf("session.start = %v, want agy with gemini-test-neon-xhigh (model and explicit_model)", st)
	}
	// The family name in any case, and a model ID the list has, as before.
	s, f = familyModelFixture(t, agyFamilyList)
	if _, st = agentStartOnce(t, s, f, `"launcher":"agy","model":" Gemini "`); st["model"] != "gemini-test-neon-xhigh" {
		t.Fatalf("a family name in another case: %v", st)
	}
	s, f = familyModelFixture(t, agyFamilyList)
	if _, st = agentStartOnce(t, s, f, `"launcher":"agy","model":"gemini-test-pro"`); st["model"] != "gemini-test-pro" {
		t.Fatalf("a listed model ID changed: %v", st)
	}
}

// agy's node answers an empty list on some paths (the companion away, launcher_models.go): the hub cannot read it, and
// the bare name used to go out as it was. Now agy starts on its own default, which is a Gemini model.
func TestAgentStartFamilyOnAnUnreadableListRunsTheDefault(t *testing.T) {
	s, f := familyModelFixture(t, nil)
	res, st := agentStartOnce(t, s, f, `"launcher":"agy","model":"gemini"`)
	if res.IsError {
		t.Fatalf("agent_start: %+v", res)
	}
	if !unset(st["model"]) || !unset(st["explicit_model"]) {
		t.Fatalf("session.start = %v, want no model (agy's own default)", st)
	}
	// Another family's bare name on that launcher is refused before anything starts.
	s, f = familyModelFixture(t, nil)
	if res, _ = agentStartOnce(t, s, f, `"launcher":"agy","model":"gpt"`); !res.IsError {
		t.Fatalf("gpt on agy with no list was not refused: %+v", res)
	}
}

// Existing behaviour is kept: a model of another family the list says nothing of is refused, and a model ID of no
// family the hub can tell goes on unchanged.
func TestAgentStartKeepsRefusalsAndUnknownModels(t *testing.T) {
	s, f := familyModelFixture(t, agyFamilyList)
	if res, _ := agentStartOnce(t, s, f, `"launcher":"agy","model":"gpt"`); !res.IsError {
		t.Fatalf("gpt on agy was not refused: %+v", res)
	}
	s, f = familyModelFixture(t, agyFamilyList)
	s.launcherModelSet(context.Background(), "server", "agy") // a list read a moment ago, as fitStartModel checks IDs against
	if res, _ := agentStartOnce(t, s, f, `"launcher":"agy","model":"gpt-test-9"`); !res.IsError {
		t.Fatalf("a GPT model on agy was not refused: %+v", res)
	}
	s, f = familyModelFixture(t, nil)
	if _, st := agentStartOnce(t, s, f, `"launcher":"agy","model":"vendor-custom-z"`); st["model"] != "vendor-custom-z" {
		t.Fatalf("a model of no known family was touched: %v", st)
	}
}

// A preset (tier) that names a bare family, as a routing profile's dev tier may: one candidate (no candidate check)
// and several (chooseTierCandidate) both send the concrete model.
func TestAgentStartTierWithAFamilyName(t *testing.T) {
	for _, tc := range []struct {
		name string
		tier ModelTier
	}{
		{name: "one candidate", tier: ModelTier{Launcher: "agy", Model: "gemini"}},
		{name: "candidates", tier: ModelTier{Launcher: "agy", Model: "gemini", Candidates: []TierCandidate{
			{Launcher: "agy", Model: "gemini"}, {Launcher: "codex", Model: "gpt"}}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := familyModelFixture(t, agyFamilyList)
			putTierProfiles(t, s, "economy", map[string]ModelTier{"dev": tc.tier}, nil)
			res, st := agentStartOnce(t, s, f, `"tier":"dev"`)
			if res.IsError {
				t.Fatalf("agent_start: %+v", res)
			}
			if st["launcher"] != "agy" || st["model"] != "gemini-test-neon-xhigh" {
				t.Fatalf("session.start = %v, want agy with gemini-test-neon-xhigh", st)
			}
		})
	}
}

// chooseTierCandidate and keepTierCandidate read a candidate's bare family name as the launcher's model of it: a list
// that has one offers it, a list that says what it runs without one rejects the candidate, an unreadable list leaves
// it to the start's fit.
func TestResolveCandidateModelFamilies(t *testing.T) {
	s, f := familyModelFixture(t, agyFamilyList)
	f.agentModels["claude-only"] = []proto.AgentModel{{ID: "claude-test-x", Default: true}}
	ctx := context.Background()
	for _, tc := range []struct {
		launcher, model, want string
		offered               bool
	}{
		{launcher: "agy", model: "gemini", want: "gemini-test-neon-xhigh", offered: true},
		{launcher: "agy", model: "claude", want: "claude-test-x", offered: true},
		{launcher: "agy", model: "gpt", offered: false},
		{launcher: "codex", model: "gpt", want: "gpt-test-main", offered: true},
		{launcher: "claude-only", model: "gemini", offered: false},
		{launcher: "unread", model: "gemini", want: "gemini", offered: true},
		{launcher: "agy", model: "gemini-test-pro", want: "gemini-test-pro", offered: true},
	} {
		got, offered := s.resolveCandidateModel(ctx, "server", tc.launcher, tc.model)
		if offered != tc.offered || offered && got != tc.want {
			t.Errorf("resolveCandidateModel(%s, %s) = %q, %v; want %q, %v", tc.launcher, tc.model, got, offered, tc.want, tc.offered)
		}
	}
}

// A launcher a channel keeps for agy (an alias folded into a unified channel) declares the channel's models on the
// manager: with the node's list unreadable, a bare family name still becomes the alias's default model, else the
// first of the family the channel lists (effort-suffixed wire ids included), never the bare name.
func TestFitStartModelOnAChannelAlias(t *testing.T) {
	s, f := familyModelFixture(t, nil)
	ch := storedChannel{Name: "chan", BaseURL: "https://gateway.example", Models: []proto.ChannelModel{
		{Canonical: "claude-test-x"},
		{Canonical: "gemini-test-neon", Efforts: []string{"low", "xhigh"}, EffortWire: &proto.EffortWire{Via: proto.EffortModelSuffix}},
	}}
	plain := ch.alias(channelRun{channelAliasName: channelAliasName{Runtime: "agy", Name: "agy-chan"}, baseURL: ch.BaseURL})
	pinned := ch.alias(channelRun{channelAliasName: channelAliasName{Runtime: "agy", Name: "agy-chan-pinned", Model: "gemini-test-neon-xhigh"}, baseURL: ch.BaseURL})
	putLaunchers(t, s, plain, pinned)
	f.agentModels["agy-chan"], f.agentModels["agy-chan-pinned"] = nil, nil
	ctx := context.Background()
	m := Device{ID: "server", Name: "server"}
	for _, tc := range []struct{ launcher, model, want string }{
		{launcher: "agy-chan", model: "gemini", want: "gemini-test-neon"},
		{launcher: "agy-chan-pinned", model: "gemini", want: "gemini-test-neon-xhigh"},
		{launcher: "agy-chan", model: "claude", want: "claude-test-x"},
	} {
		params := map[string]any{"launcher": tc.launcher, "model": tc.model, "explicit_model": tc.model}
		if err := s.fitStartModel(ctx, m, startPick{model: tc.model}, startAgent{agent: "agy"}, params); err != nil ||
			params["model"] != tc.want || params["explicit_model"] != tc.want {
			t.Errorf("%s %s: params = %v, err = %v; want %q", tc.launcher, tc.model, params, err, tc.want)
		}
	}
	params := map[string]any{"launcher": "agy-chan", "model": "gpt"}
	err := s.fitStartModel(ctx, m, startPick{model: "gpt"}, startAgent{agent: "agy"}, params)
	var msg *i18n.Message
	if !errors.As(err, &msg) || msg.Key != "assistant-tasks.model_not_on_launcher" {
		t.Fatalf("gpt on a channel that lists no GPT model: err = %v", err)
	}
}

// task_plan's start (startTaskAgent): the task's bare family name is fitted on the node's start and on the task, with
// and without a swap of launcher.
func TestTaskStartSendsTheFittedModel(t *testing.T) {
	for _, tc := range []struct {
		name      string
		agyModels []proto.AgentModel
		want      string
	}{
		{name: "a readable list", agyModels: agyFamilyList, want: "gemini-test-neon-xhigh"},
		{name: "an unreadable list", want: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := newQuietService(t)
			f.launcherList = []proto.Launcher{{Name: "agy", Agent: "agy"}, {Name: "codex", Agent: "codex"}}
			f.agentModels = map[string][]proto.AgentModel{"agy": tc.agyModels}
			task := PlanTask{Title: "Draft a synthetic summary", Prompt: "Draft a synthetic summary", Machine: "box",
				Cwd: "/code/app", Launcher: "agy", Model: "gemini"}
			if _, _, err := s.startTaskAgent(context.Background(), &task, false); err != nil {
				t.Fatalf("startTaskAgent: %v", err)
			}
			starts := startsOf(f)
			if len(starts) != 1 {
				t.Fatalf("starts: %v", starts)
			}
			st := starts[0]
			if tc.want == "" {
				if !unset(st["model"]) || !unset(st["explicit_model"]) || task.Model != "" {
					t.Fatalf("session.start = %v, task model %q; want the launcher's default", st, task.Model)
				}
				return
			}
			if st["model"] != tc.want || st["explicit_model"] != tc.want || task.Model != tc.want {
				t.Fatalf("session.start = %v, task model %q; want %q", st, task.Model, tc.want)
			}
		})
	}
}

// a2a_send's new Agent on a tier: the stored run carries the concrete model, so the start that goes out later does.
func TestAgentStartTierFitsAFamilyNameForA2A(t *testing.T) {
	s, _ := familyModelFixture(t, agyFamilyList)
	putTierProfiles(t, s, "economy", map[string]ModelTier{"dev": {Launcher: "agy", Model: "gemini"}}, nil)
	m, ok := s.device(context.Background(), "server")
	if !ok {
		t.Fatal("no server device")
	}
	run, err := s.agentStartTier(context.Background(), m, "dev", "")
	if err != nil || run.Launcher != "agy" || run.Model != "gemini-test-neon-xhigh" {
		t.Fatalf("agentStartTier = %+v, %v; want agy with gemini-test-neon-xhigh", run, err)
	}
	request := map[string]any{}
	run.lay(request)
	if request["model"] != "gemini-test-neon-xhigh" || request["explicit_model"] != "gemini-test-neon-xhigh" {
		t.Fatalf("laid request = %v", request)
	}
	// And the last check before an a2a start goes out holds a family name Model configuration filled in.
	request = map[string]any{"launcher": "agy", "model": "gemini", "explicit_model": "gemini"}
	if err := s.holdFamilyModel(context.Background(), m, request); err != nil || request["model"] != "gemini-test-neon-xhigh" {
		t.Fatalf("holdFamilyModel = %v, %v", request, err)
	}
}

// The narrowing: with nothing to name a model, a bare family name is refused only where it is known to fail (agy,
// Codex, Claude Code, or a list that says what it runs). An agent the hub cannot speak for, such as a runtime that
// matches a typed name itself, is handed the name as before; nothing is blocked on a guess.
func TestFitFamilyModelLeavesOtherAgentsAlone(t *testing.T) {
	s, _ := familyModelFixture(t, nil)
	ctx := context.Background()
	m := Device{ID: "server", Name: "server"}
	for _, agent := range []string{"pi", "omp", "opencode"} {
		params := map[string]any{"launcher": agent + "-rt", "model": "gemini", "explicit_model": "gemini"}
		if err := s.fitStartModel(ctx, m, startPick{model: "gemini"}, startAgent{agent: agent}, params); err != nil ||
			params["model"] != "gemini" || params["explicit_model"] != "gemini" {
			t.Errorf("%s: params = %v, err = %v; want the name handed on unchanged", agent, params, err)
		}
	}
	for _, tc := range []struct{ agent, model string }{{"agy", "gpt"}, {"codex", "claude"}, {"claude", "gemini"}} {
		params := map[string]any{"launcher": tc.agent + "-rt", "model": tc.model}
		err := s.fitStartModel(ctx, m, startPick{model: tc.model}, startAgent{agent: tc.agent}, params)
		var msg *i18n.Message
		if !errors.As(err, &msg) || msg.Key != "assistant-tasks.model_not_on_launcher" {
			t.Errorf("%s %s with no list: err = %v, want model_not_on_launcher", tc.agent, tc.model, err)
		}
	}
}

// dispatch_start goes out without a launcher fit of its own: a bare family name Model configuration › Agents names for
// its launcher is held as a2a_send's is, so the node gets the launcher's model of that family.
func TestDispatchStartHoldsAFamilyNameFromModelConfiguration(t *testing.T) {
	s, h, _, parent := startedHostFixture(t, companionLaunchers())
	ctx := t.Context()
	h.mu.Lock()
	h.agentModels = map[string][]proto.AgentModel{"agy": agyFamilyList}
	h.mu.Unlock()
	setModel(t, s, "agent.new", ModelBinding{Provider: "launcher.agy", Model: "gemini", PermissionMode: "plan"})
	dispatch := `{"machine":"box","cwd":"/code/app","prompt":"Review the change.","message_id":"d-family"}`
	if res := startedCall(ctx, s, parent, "dispatch_start", dispatch); res.IsError {
		t.Fatalf("dispatch_start: %s", resultText(res))
	}
	starts := startsOf(h.fakeHub)
	if len(starts) != 1 || starts[0]["model"] != "gemini-test-neon-xhigh" {
		t.Fatalf("starts = %v; want one start with gemini-test-neon-xhigh", starts)
	}
}
