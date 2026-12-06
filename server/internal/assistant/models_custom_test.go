//go:build !assistant_shard || assistant_models

package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// customIDs are the ids of a /model list's custom entries, in order.
func customIDs(res proto.LauncherModels) []string {
	var out []string
	for _, m := range res.Models {
		if m.Custom {
			out = append(out, m.ID)
		}
	}
	return out
}

func machineModels(t *testing.T, s *Service, machine, launcher string) proto.LauncherModels {
	t.Helper()
	r := request(s, "GET", "/api/v1/machines/"+machine+"/launchers/"+launcher+"/models", "")
	if r.Code != http.StatusOK {
		t.Fatalf("models: %d %s", r.Code, r.Body.String())
	}
	var res proto.LauncherModels
	if err := json.Unmarshal(r.Body.Bytes(), &res); err != nil {
		t.Fatal(err)
	}
	return res
}

// A typed model id that ran is remembered for its machine and launcher (#1644): not one the launcher lists itself (an
// alias, an id, what an alias resolves to), not one that is no model id, most recent first, at most maxCustomModels; the
// /model list offers them after its own as custom entries, and Forget drops one.
func TestCustomModelsRememberedPerMachineAndLauncher(t *testing.T) {
	ctx := context.Background()
	s, f, _ := modelService(t)
	f.agentModels = map[string][]proto.AgentModel{"work": {{ID: "default", Default: true, Resolved: "claude-x-1"}, {ID: "opus"}}}
	used := func(machine, launcher, model string) {
		s.models().ModelUsed(ctx, assistantwire.ModelUsed{MachineID: machine, Launcher: launcher, Model: model})
	}
	used("server", "work", "opus")       // listed
	used("server", "work", "claude-x-1") // what default resolves to
	used("server", "work", "a b")        // no model id
	used("server", "work", "")
	used("server", "", "gw/x")
	if got := s.models().CustomModels(ctx, "server", "work"); len(got) != 0 {
		t.Fatalf("remembered what needs no typing or is no id: %v", got)
	}
	used("server", "work", " gw/model-x ")
	used("server", "work", "gw/model-y")
	used("server", "work", "gw/model-x") // again: first again, once
	used("server", "other", "gw/model-z")
	used("box", "work", "gw/model-w")
	if got := s.models().CustomModels(ctx, "server", "work"); fmt.Sprint(got) != "[gw/model-x gw/model-y]" {
		t.Fatalf("server/work: %v", got)
	}
	if got := s.models().CustomModels(ctx, "server", "other"); fmt.Sprint(got) != "[gw/model-z]" {
		t.Fatalf("server/other: %v", got)
	}

	res := machineModels(t, s, "server", "work")
	if ids := customIDs(res); fmt.Sprint(ids) != "[gw/model-x gw/model-y]" || len(res.Models) != 4 || res.Models[0].ID != "default" || res.Models[1].ID != "opus" {
		t.Fatalf("list: %+v", res.Models)
	}
	if m := res.Models[2]; m.Name != "gw/model-x" || m.Description == "" || m.Default || len(m.Efforts) != 0 {
		t.Fatalf("a custom entry: %+v", m)
	}
	// It counts as the launcher's for a message that carries it over (sendModel).
	if !s.models().LauncherHasModel(ctx, "server", "work", "gw/model-y") || s.models().LauncherHasModel(ctx, "server", "work", "gw/never") {
		t.Fatal("launcherHasModel and the remembered ids")
	}

	// At most maxCustomModels per machine and launcher: the oldest goes; the others' stay.
	for i := range models.MaxCustomModels + 2 {
		used("server", "work", fmt.Sprintf("gw/m-%d", i))
	}
	got := s.models().CustomModels(ctx, "server", "work")
	if len(got) != models.MaxCustomModels || got[0] != fmt.Sprintf("gw/m-%d", models.MaxCustomModels+1) || slices.Contains(got, "gw/model-x") {
		t.Fatalf("capped: %v", got)
	}
	if fmt.Sprint(s.models().CustomModels(ctx, "server", "other")) != "[gw/model-z]" || fmt.Sprint(s.models().CustomModels(ctx, "box", "work")) != "[gw/model-w]" {
		t.Fatal("another machine's or launcher's went too")
	}

	// Forget: that one, there; forgetting again or one never typed is no error; a bad id is refused.
	forget := func(machine, launcher, model string) int {
		return request(s, "DELETE", "/api/v1/machines/"+machine+"/launchers/"+launcher+"/models/custom?model="+url.QueryEscape(model), "").Code
	}
	if c := forget("server", "work", got[0]); c != http.StatusOK || slices.Contains(s.models().CustomModels(ctx, "server", "work"), got[0]) ||
		len(s.models().CustomModels(ctx, "server", "work")) != models.MaxCustomModels-1 {
		t.Fatalf("forget: %d %v", c, s.models().CustomModels(ctx, "server", "work"))
	}
	if c := forget("server", "work", got[0]); c != http.StatusOK {
		t.Fatalf("forget again: %d", c)
	}
	if c := forget("server", "work", "a b"); c != http.StatusBadRequest {
		t.Fatalf("forget a bad id: %d", c)
	}
	if c := forget("box", "work", "gw/model-w"); c != http.StatusOK || len(s.models().CustomModels(ctx, "box", "work")) != 0 {
		t.Fatalf("forget on box: %d", c)
	}
	r := request(s, "DELETE", "/api/v1/machines/server/launchers/other/models/custom?model=gw/model-z", "")
	if r.Code != http.StatusOK || !strings.Contains(r.Body.String(), `"ok":true`) {
		t.Fatalf("forget answer: %d %s", r.Code, r.Body.String())
	}
}

// The ids remembered on one machine are not another's, and a list that already has one shows it once, as its own.
func TestCustomModelsMergedOnce(t *testing.T) {
	ctx := context.Background()
	s, f, _ := modelService(t)
	f.agentModels = map[string][]proto.AgentModel{"work": {{ID: "opus"}}}
	s.models().ModelUsed(ctx, assistantwire.ModelUsed{MachineID: "server", Launcher: "work", Model: "gw/new"})
	f.agentModels["work"] = []proto.AgentModel{{ID: "opus"}, {ID: "gw/new", Name: "New"}} // the gateway lists it now
	res := s.models().WithCustomModels(ctx, "server", "work", proto.LauncherModels{Agent: "claude", Models: f.agentModels["work"]})
	if len(res.Models) != 2 || res.Models[1].Custom || res.Models[1].Name != "New" {
		t.Fatalf("listed twice: %+v", res.Models)
	}
	if res := s.models().WithCustomModels(ctx, "elsewhere", "work", proto.LauncherModels{Agent: "claude", Models: []proto.AgentModel{}}); len(res.Models) != 0 {
		t.Fatalf("another machine's: %+v", res.Models)
	}
}

// A typed id is only for a launcher whose agent would start with it (#1644): Claude Code or Codex, with no --model of
// the launcher's own over it. Another agent's list (empty: the apps show no model row) and a locked one get no custom
// entries, and an id used with them is not remembered.
func TestCustomModelsOnlyWhereATypedModelReachesTheAgent(t *testing.T) {
	ctx := context.Background()
	s, f, _ := modelService(t)
	f.agentModels = map[string][]proto.AgentModel{"work": {{ID: "opus"}}, "codex-w": {{ID: "gpt-x"}}}
	f.modelsLocked = map[string]string{"fixed": "the launcher sets its own --model"}
	for _, launcher := range []string{"gemini-w", "fixed", "work", "codex-w"} {
		s.models().ModelUsed(ctx, assistantwire.ModelUsed{MachineID: "server", Launcher: launcher, Model: "gw/typed"})
	}
	for launcher, want := range map[string]string{"gemini-w": "[]", "fixed": "[]", "work": "[gw/typed]", "codex-w": "[gw/typed]"} {
		if got := s.models().CustomModels(ctx, "server", launcher); fmt.Sprint(got) != want {
			t.Errorf("%s remembered %v, want %s", launcher, got, want)
		}
	}
	// Remembered before (an older hub, a launcher changed since): not offered where it would not reach the agent.
	s.models().ModelUsed(ctx, assistantwire.ModelUsed{MachineID: "server", Launcher: "work", Model: "gw/other"})
	for _, res := range []proto.LauncherModels{{Agent: "gemini", Models: []proto.AgentModel{}}, {Agent: "agy", Models: []proto.AgentModel{}},
		{Agent: "claude", Models: []proto.AgentModel{{ID: "opus"}}, Locked: "fixed"}} {
		if got := s.models().WithCustomModels(ctx, "server", "work", res); len(got.Models) != len(res.Models) {
			t.Errorf("%+v got custom entries: %+v", res, got.Models)
		}
	}
	if got := customIDs(machineModels(t, s, "server", "fixed")); len(got) != 0 {
		t.Fatalf("the locked launcher's list: %v", got)
	}
	if got := customIDs(machineModels(t, s, "server", "codex-w")); fmt.Sprint(got) != "[gw/typed]" {
		t.Fatalf("codex's list: %v", got)
	}
}

// A launcher purpose configured before the rule with a model that is no id (#1644) runs on the launcher's default
// instead of failing every run, the main chat's included. An edit that keeps it is refused naming it (the node would
// refuse it too), one that clears it or sets an id is taken; a gateway's ~-alias is an id.
func TestOldConfiguredModelThatIsNoID(t *testing.T) {
	ctx := context.Background()
	s, f, _ := modelService(t)
	f.launcherList = []proto.Launcher{{Name: "claude"}}
	f.agentModels = map[string][]proto.AgentModel{"claude": {{ID: "opus"}}}
	for _, id := range []string{"agent.new", "assistant"} {
		if err := s.models().SaveModelRecord(ctx, id, 0, ModelBinding{Provider: "launcher.claude", Model: "old model+x"}); err != nil {
			t.Fatal(err)
		}
	}
	p, err := s.AgentStartParams(ctx, AgentStartParams{MachineID: "server", Params: map[string]any{}})
	if err != nil || p["launcher"] != "claude" || p["model"] != nil {
		t.Fatalf("New Agent on the old record: %v %v", p, err)
	}
	params := map[string]any{}
	if err := s.models().ApplyModel(ctx, "assistant", params); err != nil || params["model"] != nil {
		t.Fatalf("the main chat on the old record: %v %v", params, err)
	}
	// This start's own pick is still held to the rule.
	if _, err := s.AgentStartParams(ctx, AgentStartParams{MachineID: "server", Params: map[string]any{"model": "a b"}}); err == nil {
		t.Fatal("a pick that is no id went through")
	}
	rev := purposeOf(t, s, "agent.new").Revision
	if r := modelRequest(s, "PATCH", "agent.new", fmt.Sprintf(`{"revision":%d,"effort":"high"}`, rev)); r.Code != http.StatusBadRequest ||
		!strings.Contains(r.Body.String(), "old model+x") {
		t.Fatalf("an edit that keeps it: %d %s", r.Code, r.Body.String())
	}
	if r := modelRequest(s, "PATCH", "agent.new", fmt.Sprintf(`{"revision":%d,"model":"new model"}`, rev)); r.Code != http.StatusBadRequest {
		t.Fatalf("setting a model that is no id: %d %s", r.Code, r.Body.String())
	}
	if r := modelRequest(s, "PATCH", "agent.new", fmt.Sprintf(`{"revision":%d,"model":null,"effort":"high"}`, rev)); r.Code != http.StatusOK {
		t.Fatalf("clearing it: %d %s", r.Code, r.Body.String())
	}
	rev = purposeOf(t, s, "agent.new").Revision
	if r := modelRequest(s, "PATCH", "agent.new", fmt.Sprintf(`{"revision":%d,"model":"~anthropic/claude-opus-latest"}`, rev)); r.Code != http.StatusOK {
		t.Fatalf("a gateway's ~-alias: %d %s", r.Code, r.Body.String())
	}
	if p, err := s.AgentStartParams(ctx, AgentStartParams{MachineID: "server", Params: map[string]any{}}); err != nil || p["model"] != "~anthropic/claude-opus-latest" {
		t.Fatalf("New Agent on the ~-alias: %v %v", p, err)
	}
}

// A typed model that is no id is refused in the language of the app that sent it (the bus call's lang), not the hub's.
func TestModelRefusalInTheAppsLanguage(t *testing.T) {
	ctx := context.Background()
	s, f, _ := modelService(t)
	f.launcherList = []proto.Launcher{{Name: "claude"}}
	f.setSessions("server", proto.Session{SessionID: "side", Launcher: "claude", Assistant: true})
	for _, l := range []i18n.Lang{i18n.En, i18n.Ja, i18n.ZhHans} {
		want := i18n.T(l, "assistant-models.err_model_invalid", i18n.Args{"model": `"a b"`})
		_, err := s.AgentStartParams(ctx, AgentStartParams{MachineID: "server", Params: map[string]any{"launcher": "claude", "model": "a b"}, Lang: string(l)})
		var re *rpc.Error
		if !errors.As(err, &re) || re.Message != want {
			t.Errorf("%s: New Agent's refusal %v, want %q", l, err, want)
		}
		_, err = s.SendParams(ctx, SendParams{MachineID: "server", SessionID: "side", Params: map[string]any{"text": "hi", "model": "a b"}, Lang: string(l)})
		if !errors.As(err, &re) || re.Message != want {
			t.Errorf("%s: the chip's refusal %v, want %q", l, err, want)
		}
	}
}

// A message to one of the assistant's conversations with a model picked in its chip keeps it though the launcher's
// list does not have it (#1644); a pick that is no model id is refused; a model only carried over from what the
// conversation ran is still dropped when the list has it no more, unless the user typed it there before.
func TestSendParamsKeepsATypedModel(t *testing.T) {
	ctx := context.Background()
	f := newFakeHub().withMachine()
	f.setSessions("server", proto.Session{SessionID: "side", Launcher: "side-l", Model: "gw/dropped", Assistant: true},
		proto.Session{SessionID: "synth", Launcher: "side-l", Model: "<synthetic>", Assistant: true})
	f.launcherList = []proto.Launcher{{Name: "claude"}, {Name: "side-l"}}
	f.agentModels = map[string][]proto.AgentModel{"side-l": {{ID: "m"}}}
	s := newTestService(t, f)

	p, err := s.SendParams(ctx, SendParams{MachineID: "server", SessionID: "side", Params: map[string]any{"text": "hi", "launcher": "side-l", "model": " gw/typed "}})
	if err != nil || p["launcher"] != "side-l" || p["model"] != "gw/typed" || p["model_fingerprint"] == nil {
		t.Fatalf("a typed pick: %v %v", p, err)
	}
	p, err = s.SendParams(ctx, SendParams{MachineID: "server", SessionID: "side", Params: map[string]any{"text": "hi", "model": "gw/typed"}})
	if err != nil || p["launcher"] != "side-l" || p["model"] != "gw/typed" {
		t.Fatalf("a typed pick on the conversation's launcher: %v %v", p, err)
	}
	for _, bad := range []string{"x --dangerously-skip-permissions", "$(id)", "-p"} {
		if p, err := s.SendParams(ctx, SendParams{MachineID: "server", SessionID: "side", Params: map[string]any{"text": "hi", "model": bad}}); err == nil {
			t.Fatalf("%q went through: %v", bad, p)
		}
	}
	p, err = s.SendParams(ctx, SendParams{MachineID: "server", SessionID: "side", Params: map[string]any{"text": "hi"}})
	if err != nil || p["model"] != nil {
		t.Fatalf("a carried-over model the list dropped: %v %v", p, err)
	}
	p, err = s.SendParams(ctx, SendParams{MachineID: "server", SessionID: "synth", Params: map[string]any{"text": "hi"}})
	if err != nil || p["model"] != nil {
		t.Fatalf("a carried-over model that is no id: %v %v", p, err)
	}
	s.models().ModelUsed(ctx, assistantwire.ModelUsed{MachineID: "server", Launcher: "side-l", Model: "gw/dropped"}) // typed there before
	p, err = s.SendParams(ctx, SendParams{MachineID: "server", SessionID: "side", Params: map[string]any{"text": "hi"}})
	if err != nil || p["model"] != "gw/dropped" {
		t.Fatalf("a carried-over model the user typed: %v %v", p, err)
	}
}

// Every way a model reaches a start is held to the same rule (#1644): New Agent's pick (agents.start_params), Model
// configuration's launcher purposes, agent_start and task_plan from the assistant, a plan card's edit. A typed id the
// list does not have goes through as it is.
func TestModelIDCheckedAtEveryEntry(t *testing.T) {
	ctx := context.Background()
	s, f, _ := modelService(t)
	f.launcherList = []proto.Launcher{{Name: "claude"}}
	f.agentModels = map[string][]proto.AgentModel{"claude": {{ID: "opus"}}}

	p, err := s.AgentStartParams(ctx, AgentStartParams{MachineID: "server", Params: map[string]any{"launcher": "claude", "model": "gw/model-x"}})
	if err != nil || p["model"] != "gw/model-x" || p["launcher"] != "claude" {
		t.Fatalf("a typed id: %v %v", p, err)
	}
	if p, err := s.AgentStartParams(ctx, AgentStartParams{MachineID: "server", Params: map[string]any{"launcher": "claude", "model": "  "}}); err != nil || p["model"] != nil {
		t.Fatalf("a blank model is none: %v %v", p, err)
	}
	for _, bad := range []string{"a b", "--dangerously-skip-permissions", "`id`", "x;y", strings.Repeat("m", proto.MaxModelIDLen+1)} {
		if _, err := s.AgentStartParams(ctx, AgentStartParams{MachineID: "server", Params: map[string]any{"launcher": "claude", "model": bad}}); err == nil {
			t.Errorf("start with %q", bad)
		}
	}

	// Model configuration: a launcher purpose takes a typed id, not one that is no id; an API purpose is not an argument.
	if r := modelRequest(s, "PATCH", "agent.new", `{"revision":0,"provider":"launcher.claude","model":"gw/model-x"}`); r.Code != http.StatusOK {
		t.Fatalf("typed id in Model configuration: %d %s", r.Code, r.Body.String())
	}
	rev := purposeOf(t, s, "agent.new").Revision
	if r := modelRequest(s, "PATCH", "agent.new", fmt.Sprintf(`{"revision":%d,"model":"gw model"}`, rev)); r.Code != http.StatusBadRequest ||
		!strings.Contains(r.Body.String(), "gw model") {
		t.Fatalf("a model with a space: %d %s", r.Code, r.Body.String())
	}
	if r := modelRequest(s, "PATCH", "agent.new", fmt.Sprintf(`{"revision":%d,"model":"-p"}`, rev)); r.Code != http.StatusBadRequest {
		t.Fatalf("a flag for a model: %d %s", r.Code, r.Body.String())
	}

	// The assistant's tools: refused before anything is asked or started.
	tool := func(name, args string) (string, bool) {
		res := s.Tool(ctx, ToolCall{MachineID: "server", SessionID: "c1", Name: name, Arguments: json.RawMessage(args)})
		return res.Content[0].Text, res.IsError
	}
	if out, isErr := tool("agent_start", `{"machine":"server","cwd":"/code","prompt":"x","model":"x; rm -rf ~"}`); !isErr || !strings.Contains(out, "not a model id") || len(f.starts) != 0 {
		t.Fatalf("agent_start: %s, starts %v", out, f.starts)
	}
	if out, isErr := tool("task_plan", `{"tasks":[{"title":"t","permission":"bypassPermissions","prompt":"p","role":"worker","machine":"server","cwd":"/code","readonly":false,"user_requested":false,"why":"w","model":"$(id)"}]}`); !isErr ||
		!strings.Contains(out, "task 1: model") {
		t.Fatalf("task_plan: %s", out)
	}
}

// A plan card's edit with a model that is no model id is the user's to fix (400), and nothing starts; a typed id
// starts as it is.
func TestPlanEditModelChecked(t *testing.T) {
	s, f, st := newProfileTaskService(t)
	p := dispatchProfilePlan(t, s, st, profilePlanTask())
	if w := request(s, http.MethodPost, "/api/v1/task-plans/"+p.ID+"/start", `{"tasks":[{"model":"a b"}]}`); w.Code != http.StatusBadRequest {
		t.Fatalf("an edit with a bad model: %d %s", w.Code, w.Body)
	}
	if cur, err := s.loadPlan(context.Background(), p.ID); err != nil || cur.State != planOpen || len(profileNodeStarts(f)) != 0 {
		t.Fatalf("the plan moved or started: %+v %v", cur, err)
	}
	if w := request(s, http.MethodPost, "/api/v1/task-plans/"+p.ID+"/start", `{"tasks":[{"model":"gw/typed"}]}`); w.Code != http.StatusOK {
		t.Fatalf("a typed id: %d %s", w.Code, w.Body)
	}
	waitFor(t, "the task's start", func() bool { return len(profileNodeStarts(f)) == 1 })
	var params map[string]any
	if err := json.Unmarshal(profileNodeStarts(f)[0].Params, &params); err != nil || params["model"] != "gw/typed" {
		t.Fatalf("session.start: %v %v", params, err)
	}
}

// agent_start's confirmation on the phone (a health conversation's hand-off, health.go) names the model the agent
// would run on, so a model the assistant picked is seen before the user says yes.
func TestAgentStartConfirmationShowsTheModel(t *testing.T) {
	f := healthHub()
	s := newTestService(t, f)
	setSettings(t, s, func(v *Settings) { v.MachineID, v.Main = "server", "main-0000-0000" })
	says := i18n.T(s.lang(context.Background()), "assistant-tools.with_model", i18n.Args{"model": "gw/model-x"})
	answerOutbound(t, s, "sleep-000-0000", "agent_start", says, false)
	out, _ := spaceTool(t, s, "sleep-000-0000", "agent_start", `{"machine":"server","cwd":"/home/me/src/app","prompt":"整理体检报告","model":"gw/model-x"}`)
	if !strings.Contains(out, "declined") || len(f.starts) != 0 {
		t.Fatalf("agent_start: %s, starts %v", out, f.starts)
	}
}

const (
	issue11075Header       = "X-Custom-Header"
	issue11075Value        = "example-value"
	issue11075RouteHeader  = "X-Route"
	issue11075RouteValue   = "route-secret-value"
	issue11075HeaderSecret = "header-secret-value"
)

var issue11075APIs = []string{"messages", "responses", "chat"}

// issue11075Request is one synthetic gateway request. The recorder keeps the
// wire evidence independent of the provider response the manager returns.
type issue11075Request struct {
	Method string
	Path   string
	Header http.Header
}

type issue11075Recorder struct {
	mu       sync.Mutex
	requests []issue11075Request
}

func (r *issue11075Recorder) record(req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.requests = append(r.requests, issue11075Request{Method: req.Method, Path: req.URL.Path, Header: req.Header.Clone()})
}

func (r *issue11075Recorder) all() []issue11075Request {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]issue11075Request(nil), r.requests...)
}

func issue11075Reply(w http.ResponseWriter, api string) {
	switch api {
	case "responses":
		_, _ = fmt.Fprint(w, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"ok\"}\n\ndata: {\"type\":\"response.completed\"}\n\n")
	case "chat":
		_, _ = fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	default:
		_, _ = fmt.Fprint(w, `{"content":[{"type":"text","text":"ok"}]}`)
	}
}

func issue11075GatewayReply(w http.ResponseWriter, r *http.Request, api string) {
	if r.Method == http.MethodGet {
		if strings.HasSuffix(r.URL.Path, "/model-capabilities") {
			_, _ = fmt.Fprint(w, `{"data":[]}`)
			return
		}
		_, _ = fmt.Fprint(w, `{"data":[{"id":"m"}]}`)
		return
	}
	issue11075Reply(w, api)
}

func issue11075StoreDirect(t *testing.T, s *Service, api, baseURL, headers, via string) {
	t.Helper()
	key, err := s.models().SealKey(fakeKey)
	if err != nil {
		t.Fatal(err)
	}
	l := models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
		Name: "direct", Kind: "api", API: api, BaseURL: baseURL, Model: "m",
	}, KeySealed: key, ViaMachine: via}
	if headers != "" {
		l.HeadersSealed, err = s.models().SealKey(headers)
		if err != nil {
			t.Fatal(err)
		}
	}
	putLaunchers(t, s, l)
}

// issue11075Call runs one of the three effective manager paths against the
// same stored provider. Its string result is also what redaction tests inspect.
func issue11075Call(t *testing.T, s *Service, operation string) (bool, string) {
	t.Helper()
	ctx := i18n.With(context.Background(), i18n.En)
	switch operation {
	case "test":
		out := s.models().ProviderTest(ctx, models.ProbeInput{Name: "direct"})
		return out["ok"] == true, jsonText(out)
	case "discover":
		out := s.models().ProviderDiscover(ctx, models.ProbeInput{Name: "direct"})
		return out["error"] == nil, jsonText(out)
	case "inference":
		cfg, err := s.models().ApiConfig(ctx, ModelBinding{Provider: "launcher.direct"})
		if err != nil {
			return false, fmt.Sprintf("resolve: %v", err)
		}
		answer, err := s.models().AiClient(cfg).Complete(ctx, "system", "hello", 8)
		return err == nil && answer == "ok", fmt.Sprintf("answer=%q err=%v", answer, err)
	default:
		t.Fatalf("unknown operation %q", operation)
		return false, ""
	}
}

func TestIssue11075DirectAPIHeadersSaveAndPrivacy(t *testing.T) {
	for _, api := range issue11075APIs {
		t.Run(api, func(t *testing.T) {
			s, mux := launcherTestService(t)
			gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				issue11075GatewayReply(w, r, api)
			}))
			defer gw.Close()

			base := map[string]any{
				"name": "direct", "kind": "api", "api": api, "base_url": gw.URL, "model": "m", "api_key": fakeKey,
			}
			save := func(method, path string, extra map[string]any) (int, string) {
				body := map[string]any{}
				for k, v := range base {
					body[k] = v
				}
				for k, v := range extra {
					body[k] = v
				}
				raw, err := json.Marshal(body)
				if err != nil {
					t.Fatal(err)
				}
				return launcherCall(t, mux, method, path, string(raw))
			}
			assertRead := func(wantHeaders bool, secrets ...string) {
				t.Helper()
				code, raw := launcherCall(t, mux, http.MethodGet, "/api/v1/launchers", "")
				if code != http.StatusOK {
					t.Fatalf("read: %d %s", code, raw)
				}
				for _, secret := range append(secrets, fakeKey) {
					if strings.Contains(raw, secret) {
						t.Fatalf("read API exposed %q: %s", secret, raw)
					}
				}
				var got struct {
					Launchers []models.LauncherView `json:"launchers"`
				}
				if err := json.Unmarshal([]byte(raw), &got); err != nil {
					t.Fatal(err)
				}
				if len(got.Launchers) != 1 || got.Launchers[0].HasHeaders != wantHeaders {
					t.Fatalf("read header state: %+v", got.Launchers)
				}
				named := false
				for _, name := range got.Launchers[0].HeaderNames {
					if name == issue11075Header {
						named = true
					}
				}
				if named != wantHeaders {
					t.Fatalf("read header names exposed the wrong state: %+v", got.Launchers[0])
				}
			}

			original := issue11075Header + ": " + issue11075HeaderSecret + "\n" + issue11075RouteHeader + ": " + issue11075RouteValue
			code, raw := save(http.MethodPost, "/api/v1/launchers", map[string]any{"headers": original})
			if code != http.StatusOK {
				t.Fatalf("save custom headers: %d %s", code, raw)
			}
			if strings.Contains(raw, issue11075HeaderSecret) || strings.Contains(raw, issue11075RouteValue) || strings.Contains(raw, fakeKey) {
				t.Fatalf("save response exposed a secret: %s", raw)
			}
			stored := s.models().StoredLaunchers(context.Background())
			if len(stored) != 1 || stored[0].HeadersSealed == "" || stored[0].Headers != "" {
				t.Fatalf("headers were not kept sealed: %+v", stored)
			}
			if opened, err := s.models().OpenKey(stored[0].HeadersSealed); err != nil || opened != original {
				t.Fatalf("sealed headers = %q, %v; want %q", opened, err, original)
			}
			if raw := jsonText(stored); strings.Contains(raw, issue11075HeaderSecret) || strings.Contains(raw, issue11075RouteValue) || strings.Contains(raw, fakeKey) {
				t.Fatalf("stored record contains plaintext: %s", raw)
			}
			assertRead(true, issue11075HeaderSecret, issue11075RouteValue)

			replacement := issue11075Header + ": replacement-header-secret"
			delete(base, "api_key") // an edit without the key retains it, as older clients do
			code, raw = save(http.MethodPut, "/api/v1/launchers/direct", map[string]any{"headers": replacement})
			if code != http.StatusOK || strings.Contains(raw, "replacement-header-secret") {
				t.Fatalf("replace headers: %d %s", code, raw)
			}
			stored = s.models().StoredLaunchers(context.Background())
			if opened, err := s.models().OpenKey(stored[0].HeadersSealed); err != nil || opened != replacement {
				t.Fatalf("replacement = %q, %v", opened, err)
			}
			if stored[0].KeySealed == "" {
				t.Fatal("header replacement removed the retained API key")
			}
			assertRead(true, issue11075HeaderSecret, issue11075RouteValue, "replacement-header-secret")

			// An omitted editor field retains the replacement; an explicit empty
			// value removes it without ever returning either saved value.
			code, raw = save(http.MethodPut, "/api/v1/launchers/direct", nil)
			if code != http.StatusOK {
				t.Fatalf("retain replacement: %d %s", code, raw)
			}
			if opened, err := s.models().OpenKey(s.models().StoredLaunchers(context.Background())[0].HeadersSealed); err != nil || opened != replacement {
				t.Fatalf("omitted headers changed the replacement: %q, %v", opened, err)
			}
			code, raw = save(http.MethodPut, "/api/v1/launchers/direct", map[string]any{"headers": ""})
			if code != http.StatusOK {
				t.Fatalf("remove headers: %d %s", code, raw)
			}
			stored = s.models().StoredLaunchers(context.Background())
			if stored[0].HeadersSealed != "" || stored[0].Headers != "" {
				t.Fatalf("headers were not removed: %+v", stored[0])
			}
			assertRead(false, issue11075HeaderSecret, issue11075RouteValue, "replacement-header-secret")
		})
	}
}

func TestIssue11075DirectAPIHeaderProbes(t *testing.T) {
	for _, api := range issue11075APIs {
		for _, operation := range []string{"test", "discover"} {
			t.Run(api+"/"+operation, func(t *testing.T) {
				var recorder issue11075Recorder
				gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					recorder.record(r)
					if r.Header.Get(issue11075Header) != issue11075Value {
						http.Error(w, "required custom header missing", http.StatusUnauthorized)
						return
					}
					issue11075GatewayReply(w, r, api)
				}))
				defer gw.Close()
				s, _ := launcherTestService(t)
				issue11075StoreDirect(t, s, api, gw.URL, issue11075Header+": "+issue11075Value, "")
				if ok, details := issue11075Call(t, s, operation); !ok {
					t.Fatalf("header-dependent %s failed: %s", operation, details)
				}
				requests := recorder.all()
				if len(requests) == 0 {
					t.Fatal("the gateway received no request")
				}
				for _, req := range requests {
					if got := req.Header.Get(issue11075Header); got != issue11075Value {
						t.Errorf("%s %s header = %q, want %q", req.Method, req.Path, got, issue11075Value)
					}
				}
			})
		}
	}
}

func TestIssue11075DirectAPIHeaderInference(t *testing.T) {
	for _, api := range issue11075APIs {
		t.Run(api, func(t *testing.T) {
			var recorder issue11075Recorder
			gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				recorder.record(r)
				if r.Header.Get(issue11075Header) != issue11075Value {
					http.Error(w, "required custom header missing", http.StatusUnauthorized)
					return
				}
				issue11075Reply(w, api)
			}))
			defer gw.Close()
			s, _ := launcherTestService(t)
			issue11075StoreDirect(t, s, api, gw.URL, issue11075Header+": "+issue11075Value, "")
			if ok, details := issue11075Call(t, s, "inference"); !ok {
				t.Fatalf("header-dependent inference failed: %s", details)
			}
			requests := recorder.all()
			wantPath := map[string]string{"messages": "/v1/messages", "responses": "/v1/responses", "chat": "/v1/chat/completions"}[api]
			if len(requests) != 1 || requests[0].Path != wantPath || requests[0].Header.Get(issue11075Header) != issue11075Value {
				t.Fatalf("inference requests: %+v", requests)
			}
		})
	}
}

func TestIssue11075DirectAPINoHeaderWireDefaults(t *testing.T) {
	for _, api := range issue11075APIs {
		t.Run(api, func(t *testing.T) {
			var recorder issue11075Recorder
			gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				recorder.record(r)
				issue11075GatewayReply(w, r, api)
			}))
			defer gw.Close()
			s, _ := launcherTestService(t)
			issue11075StoreDirect(t, s, api, gw.URL, "", "")
			for _, operation := range []string{"test", "discover", "inference"} {
				before := len(recorder.all())
				if ok, details := issue11075Call(t, s, operation); !ok {
					t.Fatalf("no-header %s changed behavior: %s", operation, details)
				}
				requests := recorder.all()[before:]
				if len(requests) == 0 {
					t.Fatalf("no-header %s sent no request", operation)
				}
				for _, req := range requests {
					if got := req.Header.Get(issue11075Header); got != "" {
						t.Errorf("%s gained custom header %q", operation, got)
					}
					if got := req.Header.Get("User-Agent"); got != modelhttp.UserAgent() {
						t.Errorf("%s User-Agent = %q, want %q", operation, got, modelhttp.UserAgent())
					}
					if api == "messages" {
						if got := req.Header.Get("x-api-key"); got != fakeKey || req.Header.Get("Authorization") != "" {
							t.Errorf("%s Messages credentials = x-api-key %q, Authorization %q", operation, got, req.Header.Get("Authorization"))
						}
					} else if got := req.Header.Get("Authorization"); got != "Bearer "+fakeKey || req.Header.Get("x-api-key") != "" {
						t.Errorf("%s OpenAI credentials = Authorization %q, x-api-key %q", operation, got, req.Header.Get("x-api-key"))
					}
					if req.Method == http.MethodPost && req.Header.Get("Content-Type") != "application/json" {
						t.Errorf("%s Content-Type = %q", operation, req.Header.Get("Content-Type"))
					}
				}
			}
		})
	}
}

func TestIssue11075ManagerLauncherFallbackSendsAllHeaders(t *testing.T) {
	for _, withHeaders := range []bool{false, true} {
		t.Run(fmt.Sprint(withHeaders), func(t *testing.T) {
			var recorder issue11075Recorder
			gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				recorder.record(r)
				if withHeaders && (r.Header.Get(issue11075Header) != issue11075Value || r.Header.Get(issue11075RouteHeader) != issue11075RouteValue || r.UserAgent() != "gateway-agent/1") {
					http.Error(w, "required launcher headers missing", http.StatusUnauthorized)
					return
				}
				issue11075Reply(w, "messages")
			}))
			defer gw.Close()
			s, _, _ := modelService(t)
			key, err := s.models().SealKey(fakeKey)
			if err != nil {
				t.Fatal(err)
			}
			l := models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "direct", Kind: "launcher", API: "messages", BaseURL: gw.URL, Model: "m"}, KeySealed: key}
			if withHeaders {
				l.HeadersSealed, err = s.models().SealKey("User-Agent: gateway-agent/1\n" + issue11075Header + ": " + issue11075Value + "\n" + issue11075RouteHeader + ": " + issue11075RouteValue)
				if err != nil {
					t.Fatal(err)
				}
			}
			putLaunchers(t, s, l)
			if ok, details := issue11075Call(t, s, "inference"); !ok {
				t.Fatalf("manager HTTP fallback: %s", details)
			}
			requests := recorder.all()
			if len(requests) != 1 {
				t.Fatalf("fallback requests = %d", len(requests))
			}
			got := requests[0].Header
			if withHeaders {
				if got.Get(issue11075Header) != issue11075Value || got.Get(issue11075RouteHeader) != issue11075RouteValue || got.Get("User-Agent") != "gateway-agent/1" {
					t.Fatalf("fallback headers: %v", got)
				}
			} else if got.Get(issue11075Header) != "" || got.Get(issue11075RouteHeader) != "" || got.Get("User-Agent") != modelhttp.UserAgent() {
				t.Fatalf("no-header fallback defaults changed: %v", got)
			}
		})
	}
}

func TestIssue11075DirectAPIHeadersSendThrough(t *testing.T) {
	for _, api := range issue11075APIs {
		t.Run(api, func(t *testing.T) {
			var recorder issue11075Recorder
			gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				recorder.record(r)
				if r.Header.Get(issue11075Header) != issue11075Value || r.Header.Get("X-Sent-By") != "node" {
					http.Error(w, "Send Through dropped a header", http.StatusUnauthorized)
					return
				}
				issue11075GatewayReply(w, r, api)
			}))
			defer gw.Close()
			s, _, _ := modelService(t)
			devs := &viaDevs{}
			waitFor(t, "the launcher refresh", func() bool {
				s.models().ModelsConfigState().ZshrcMu.Lock()
				defer s.models().ModelsConfigState().ZshrcMu.Unlock()
				return !s.models().ModelsConfigState().ZshrcRefreshing
			})
			s.devs = devs
			t.Cleanup(func() { s.devs = nil })
			issue11075StoreDirect(t, s, api, gw.URL, issue11075Header+": "+issue11075Value, "server")
			for _, operation := range []string{"test", "discover", "inference"} {
				beforeRequests, beforeNodes := len(recorder.all()), devs.calls.Load()
				if ok, details := issue11075Call(t, s, operation); !ok {
					t.Fatalf("Send Through %s: %s", operation, details)
				}
				requests := recorder.all()[beforeRequests:]
				nodeCalls := devs.calls.Load() - beforeNodes
				if len(requests) == 0 || int(nodeCalls) != len(requests) {
					t.Fatalf("%s used %d node calls for %d gateway requests", operation, nodeCalls, len(requests))
				}
				for _, req := range requests {
					if req.Header.Get(issue11075Header) != issue11075Value || req.Header.Get("X-Sent-By") != "node" {
						t.Errorf("%s request headers: %v", operation, req.Header)
					}
				}
			}
		})
	}
}

func TestIssue11075DirectAPIHeaderRedirects(t *testing.T) {
	for _, api := range issue11075APIs {
		for _, operation := range []string{"test", "discover", "inference"} {
			for _, crossOrigin := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%s/cross=%v", api, operation, crossOrigin), func(t *testing.T) {
					var origin, destination issue11075Recorder
					serveDestination := func(w http.ResponseWriter, r *http.Request) {
						destination.record(r)
						want := issue11075Value
						if crossOrigin {
							want = ""
						}
						if r.Header.Get(issue11075Header) != want || r.Header.Get(issue11075RouteHeader) != want {
							http.Error(w, "redirect custom-header policy violated", http.StatusBadRequest)
							return
						}
						issue11075GatewayReply(w, r, api)
					}
					var elsewhere *httptest.Server
					if crossOrigin {
						elsewhere = httptest.NewServer(http.HandlerFunc(serveDestination))
						defer elsewhere.Close()
					}
					gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						if crossOrigin {
							origin.record(r)
							if r.Header.Get(issue11075Header) != issue11075Value || r.Header.Get(issue11075RouteHeader) != issue11075Value {
								http.Error(w, "initial custom headers missing", http.StatusUnauthorized)
								return
							}
							http.Redirect(w, r, elsewhere.URL+r.URL.RequestURI(), http.StatusTemporaryRedirect)
							return
						}
						if r.URL.Query().Get("redirected") == "1" {
							serveDestination(w, r)
							return
						}
						origin.record(r)
						if r.Header.Get(issue11075Header) != issue11075Value || r.Header.Get(issue11075RouteHeader) != issue11075Value {
							http.Error(w, "initial custom headers missing", http.StatusUnauthorized)
							return
						}
						target := *r.URL
						query := target.Query()
						query.Set("redirected", "1")
						target.RawQuery = query.Encode()
						http.Redirect(w, r, target.String(), http.StatusTemporaryRedirect)
					}))
					defer gw.Close()
					s, _ := launcherTestService(t)
					headers := issue11075Header + ": " + issue11075Value + "\n" + issue11075RouteHeader + ": " + issue11075Value
					issue11075StoreDirect(t, s, api, gw.URL, headers, "")
					ok, details := issue11075Call(t, s, operation)
					first, last := origin.all(), destination.all()
					if len(first) == 0 {
						t.Fatalf("%s sent no initial request: %s", operation, details)
					}
					for _, req := range first {
						if req.Header.Get(issue11075Header) != issue11075Value || req.Header.Get(issue11075RouteHeader) != issue11075Value {
							t.Errorf("initial request lost custom headers: %v", req.Header)
						}
					}
					if operation != "inference" {
						if ok {
							t.Fatalf("%s unexpectedly followed the redirect: %s", operation, details)
						}
						if len(last) != 0 {
							t.Fatalf("%s followed the redirect and forwarded request headers: %+v", operation, last)
						}
						return
					}
					if !ok {
						t.Fatalf("redirected inference failed: %s", details)
					}
					if len(last) != len(first) {
						t.Fatalf("redirect hops: origin=%d destination=%d", len(first), len(last))
					}
					for _, req := range last {
						want := issue11075Value
						if crossOrigin {
							want = ""
						}
						if req.Header.Get(issue11075Header) != want || req.Header.Get(issue11075RouteHeader) != want {
							t.Errorf("redirected request custom headers = %q / %q, want %q", req.Header.Get(issue11075Header), req.Header.Get(issue11075RouteHeader), want)
						}
					}
				})
			}
		}
	}
}

func TestIssue11075DirectAPIRejectsProtocolManagedHeaders(t *testing.T) {
	for _, api := range issue11075APIs {
		t.Run(api, func(t *testing.T) {
			cases := []string{
				"Host: header-secret-value",
				"Content-Length: header-secret-value",
				"Content-Type: header-secret-value",
				"Authorization: Bearer header-secret-value",
			}
			if api == "messages" {
				cases = append(cases, "X-Api-Key: header-secret-value", "AnThRoPiC-VeRsIoN: header-secret-value")
			}
			for _, headers := range cases {
				t.Run(strings.Split(headers, ":")[0], func(t *testing.T) {
					s, mux := launcherTestService(t)
					body, err := json.Marshal(map[string]any{
						"name": "direct", "kind": "api", "api": api, "base_url": "https://gateway.example.com", "model": "m", "headers": headers,
					})
					if err != nil {
						t.Fatal(err)
					}
					code, raw := launcherCall(t, mux, http.MethodPost, "/api/v1/launchers", string(body))
					if code != http.StatusBadRequest {
						t.Fatalf("reserved or protocol-managed header %q: status %d, body %s", headers, code, raw)
					}
					var response struct {
						Error string `json:"error"`
					}
					if err := json.Unmarshal([]byte(raw), &response); err != nil {
						t.Fatal(err)
					}
					legacy := models.ErrAPITransport
					if api == "chat" {
						legacy = models.ErrChatTransport
					}
					if response.Error == i18n.Localize(legacy, s.lang(context.Background())) {
						t.Fatalf("reserved header was rejected only by the blanket transport ban, not by name validation: %s", raw)
					}
					if strings.Contains(raw, issue11075HeaderSecret) {
						t.Fatalf("validation error exposed the header value: %s", raw)
					}
					if stored := s.models().StoredLaunchers(context.Background()); len(stored) != 0 {
						t.Fatalf("rejected header changed storage: %+v", stored)
					}
				})
			}
			in := models.LauncherInput{Name: "direct", Kind: "api", API: api, BaseURL: "https://gateway.example.com", Model: "m", Headers: ptr(issue11075Header + ": " + issue11075Value)}
			if err := in.Check(); err != nil {
				t.Fatalf("ordinary custom header rejected: %v", err)
			}
		})
	}
}

func TestIssue11075DirectAPIHeaderErrorsRedacted(t *testing.T) {
	for _, api := range issue11075APIs {
		for _, operation := range []string{"test", "discover", "inference"} {
			t.Run(api+"/"+operation, func(t *testing.T) {
				var recorder issue11075Recorder
				gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					recorder.record(r)
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{
						"message": "gateway echoed " + r.Header.Get(issue11075Header) + " and " + fakeKey,
					}})
				}))
				defer gw.Close()
				s, _ := launcherTestService(t)
				issue11075StoreDirect(t, s, api, gw.URL, issue11075Header+": "+issue11075HeaderSecret, "")
				if ok, details := issue11075Call(t, s, operation); ok {
					t.Fatalf("gateway rejection unexpectedly succeeded: %s", details)
				} else {
					if len(recorder.all()) == 0 {
						t.Fatalf("the failing request never reached the gateway: %s", details)
					}
					if strings.Contains(details, issue11075HeaderSecret) || strings.Contains(details, fakeKey) {
						t.Fatalf("error exposed request secrets: %s", details)
					}
				}
			})
		}
	}
}

func TestIssue11075DirectAPIShortHeaderErrorsRedacted(t *testing.T) {
	for _, api := range issue11075APIs {
		for _, operation := range []string{"test", "discover", "inference"} {
			t.Run(api+"/"+operation, func(t *testing.T) {
				gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					w.WriteHeader(http.StatusBadRequest)
					_, _ = w.Write([]byte(`{"error":{"message":"echo z9"}}`))
				}))
				defer gw.Close()
				s, _ := launcherTestService(t)
				issue11075StoreDirect(t, s, api, gw.URL, issue11075Header+": z9", "")
				if ok, details := issue11075Call(t, s, operation); ok {
					t.Fatalf("gateway rejection unexpectedly succeeded: %s", details)
				} else if strings.Contains(details, "z9") {
					t.Fatalf("error exposed a short header value: %s", details)
				}
			})
		}
	}
}

func TestIssue11075DirectAPIHeaderLogsRedacted(t *testing.T) {
	var recorder issue11075Recorder
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recorder.record(r)
		w.WriteHeader(http.StatusTooManyRequests)
		_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{
			"code": "account_quota_exhausted", "message": "quota response echoed " + r.Header.Get(issue11075Header),
		}})
	}))
	defer gw.Close()
	s, _ := launcherTestService(t)
	issue11075StoreDirect(t, s, "messages", gw.URL, issue11075Header+": "+issue11075HeaderSecret, "")

	var logs bytes.Buffer
	oldWriter := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(oldWriter) })
	if ok, details := issue11075Call(t, s, "inference"); ok {
		t.Fatalf("quota rejection unexpectedly succeeded: %s", details)
	} else if strings.Contains(details, issue11075HeaderSecret) {
		t.Fatalf("inference error exposed the header value: %s", details)
	}
	if len(recorder.all()) == 0 {
		t.Fatal("the quota request never reached the gateway")
	}
	if logs.Len() == 0 {
		t.Fatal("the quota gate did not log its hold")
	}
	if strings.Contains(logs.String(), issue11075HeaderSecret) || strings.Contains(logs.String(), fakeKey) {
		t.Fatalf("logs exposed request secrets: %s", logs.String())
	}
}
