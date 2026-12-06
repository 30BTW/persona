//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestTabSlug(t *testing.T) {
	cases := map[string]string{
		"duo-sidebar":                          "duo-sidebar",
		"  Fix Login\n(because the task…)":     "fix-login",
		"`inbox_agent`":                        "inbox-agent",
		"修复 Duo 侧边栏":                           "duo",
		"--release--notes--":                   "release-notes",
		"a-very-long-name-that-keeps-going-on": "a-very-long-name-that-ke",
		"名字":                                   "",
	}
	for in, want := range cases {
		if got := tabSlug(in); got != want {
			t.Errorf("tabSlug(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLocalTabName(t *testing.T) {
	cases := []struct {
		name   string
		prompt string
		want   string
	}{
		{"english", "Fix login", "fix-login"},
		{"english with issue number", "Fix PR #13875", "fix-pr-13875"},
		{"english with punctuation", "Fix login…", "fix-login"},
		{"english first line", "  Fix login\n修登录", "fix-login"},
		{"chinese", "修登录", "persona"},
		{"cjk with two issue numbers", "重开#13841新PR并关旧#13875", "persona"},
		{"cjk with spaced fragments", "再解 PR #13875 合并冲突", "persona"},
		{"cjk with priority", "修PR#22914评审P1", "persona"},
		{"cjk with acronym", "检查 URL", "persona"},
		{"cjk with product name", "修复 Duo 侧边栏", "persona"},
		{"issue numbers only", "#13841 / #13875", "persona"},
		{"issue with short fragments", "PR#22914 P1", "persona"},
		{"joined short fragments", "PR.QA", "persona"},
		{"word beyond slug limit", strings.Repeat("1", 24) + " Fix login", "persona"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tab := localTabName(tc.prompt)
			if tab != tc.want {
				t.Fatalf("localTabName(%q) = %q, want %q", tc.prompt, tab, tc.want)
			}
			wantDue := tc.want == "persona"
			c := proto.Session{SessionID: "s1", SpaceKind: "herdr", TabID: "t1", SlotName: tab}
			if got := unchosenTabName(c); got != wantDue {
				t.Errorf("unchosenTabName(%q) = %v, want %v", tab, got, wantDue)
			}
			if got := agentNameDue(Settings{}, agentNameRecord{}, c, time.Now(), c.HerdrTabName()); got != wantDue {
				t.Errorf("agentNameDue for %q = %v, want %v", tab, got, wantDue)
			}
		})
	}
}

func TestDefaultTabName(t *testing.T) {
	for _, n := range []string{"", "persona", "persona-3", "1", "12", "agent-4"} {
		if !defaultTabName.MatchString(n) {
			t.Errorf("%q should count as nobody's choice", n)
		}
	}
	for _, n := range []string{"leader", "leader-kiro", "ai-person-kiro", "persona-app", "agent"} {
		if defaultTabName.MatchString(n) {
			t.Errorf("%q was chosen by someone", n)
		}
	}
	if got := uniqueName("fix-login", map[string]bool{"fix-login": true, "fix-login-2": true}); got != "fix-login-3" {
		t.Errorf("uniqueName = %q", got)
	}
}

func TestGoldenTabName(t *testing.T) {
	f := newFakeHub()
	f.tabReply = "Fix-Login\n(the task)"
	s := newTestService(t, f)
	if got := s.tabName(context.Background(), "  修一下登录页的报错  "); got != "fix-login" {
		t.Fatalf("%q", got)
	}
	if len(f.tabAsked) != 1 {
		t.Fatalf("%d calls", len(f.tabAsked))
	}
	system, user, _ := strings.Cut(f.tabAsked[0], "\n---\n")
	golden(t, "tab_name.system", system)
	golden(t, "tab_name.user", user)
	if got := s.tabName(context.Background(), "   "); got != "" || len(f.tabAsked) != 1 {
		t.Fatalf("no prompt, no name: %q", got)
	}
}

// agents.start_params: what a new Agent runs on is Model Settings › Agents (with what the app picked over it), its tab gets
// a local placeholder without asking the model; a resume keeps what it runs on; a refusal is the app's to see.
func TestAgentStartParams(t *testing.T) {
	f := newFakeHub()
	s := newTestService(t, f)
	setModel(t, s, "agent.new", ModelBinding{Provider: "launcher.agents-l"})
	ctx := context.Background()
	p, err := s.AgentStartParams(ctx, AgentStartParams{MachineID: "box", Params: map[string]any{"cwd": "/code", "launcher": ""},
		NameFrom: "Fix login"})
	if err != nil || p["launcher"] != "agents-l" || p["tab_name"] != "fix-login" || p["cwd"] != "/code" {
		t.Fatalf("new: %v %v", p, err)
	}
	p, _ = s.AgentStartParams(ctx, AgentStartParams{MachineID: "box", Params: map[string]any{"launcher": "mine", "tab_name": "kept"},
		NameFrom: "Fix login"})
	if p["launcher"] != "mine" || p["tab_name"] != "kept" {
		t.Fatalf("picked: %v", p)
	}
	p, _ = s.AgentStartParams(ctx, AgentStartParams{MachineID: "box", Params: map[string]any{}, NameFrom: "修登录"})
	if p["tab_name"] != "persona" || len(f.tabAsked) != 0 {
		t.Fatalf("non-ASCII local placeholder: %v (tab names asked %d)", p, len(f.tabAsked))
	}
	p, _ = s.AgentStartParams(ctx, AgentStartParams{MachineID: "box", Params: map[string]any{"resume_session_id": "old"}})
	if p["launcher"] != nil || p["tab_name"] != nil || len(f.tabAsked) != 0 {
		t.Fatalf("resume: %v (tab names asked %d)", p, len(f.tabAsked))
	}
	setModel(t, s, "agent.new", ModelBinding{Provider: "launcher.other-l"})
	// A configuration that cannot run: Agents on a direct API connection that speaks Responses (a Messages one starts
	// Claude on its gateway, #2455).
	s2 := newTestService(t, newFakeHub())
	if err := s2.models().PutSetting(ctx, models.LaunchersManagedKey, []models.StoredLauncher{{ManagedLauncher: proto.ManagedLauncher{Name: "direct", Kind: "api",
		API: "responses", BaseURL: "https://api.example.com", Model: "m"}}}); err != nil {
		t.Fatal(err)
	}
	setModel(t, s2, "agent.new", ModelBinding{Provider: "launcher.direct"})
	if _, err := s2.AgentStartParams(ctx, AgentStartParams{MachineID: "box", Params: map[string]any{}}); err == nil {
		t.Fatal("a configuration that cannot run was taken")
	} else if re := (*rpc.Error)(nil); !errors.As(err, &re) || re.Code != CodeBadRequest {
		t.Fatalf("not the app's to see: %v", err)
	}

	// agents.resume_params: Model Settings › Agents' launcher and model only; none when it cannot say.
	p, _ = s.AgentResumeParams(ctx, AgentResumeParams{MachineID: "box", SessionID: "gone-1", Params: map[string]any{}})
	if p["launcher"] != "other-l" || p["text"] != nil {
		t.Fatalf("resume params: %v", p)
	}
	p, err = s2.AgentResumeParams(ctx, AgentResumeParams{MachineID: "box", SessionID: "gone-1", Params: map[string]any{"text": "hi"}})
	if err != nil || len(p) != 1 || p["text"] != "hi" {
		t.Fatalf("resume params without a configuration: %v %v", p, err)
	}
}

func TestAgentStartParamsResolvesAgyType(t *testing.T) {
	f := newFakeHub().withMachine()
	f.launcherList = []proto.Launcher{{Name: "agy-wrapper", Agent: "agy", Source: "zshrc"}}
	s := newTestService(t, f)
	setModel(t, s, "agent.new", ModelBinding{Provider: "launcher.agy-wrapper"})
	got, err := s.AgentStartParams(t.Context(), AgentStartParams{MachineID: "server", Params: map[string]any{"async": true}})
	if err != nil || got["launcher"] != "agy-wrapper" || got["agent_type"] != "agy" {
		t.Fatalf("resolved start params = %v, %v", got, err)
	}
}

func TestAgentStartParamsExplicitLauncherDefaultEffort(t *testing.T) {
	s := newTestService(t, newFakeHub())
	setModel(t, s, "agent.new", ModelBinding{Provider: "launcher.agy", Model: "configured-model", Effort: "xhigh"})
	for _, tc := range []struct {
		name       string
		params     map[string]any
		wantEffort string
	}{
		{"follow model settings", map[string]any{}, "xhigh"},
		{"existing explicit launcher", map[string]any{"launcher": "agy"}, "xhigh"},
		{"explicit launcher default", map[string]any{"launcher": "agy", "launcher_default_effort": true}, ""},
		{"explicit effort wins", map[string]any{"launcher": "agy", "launcher_default_effort": true, "effort": "low"}, "low"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := s.AgentStartParams(t.Context(), AgentStartParams{Params: tc.params})
			effort, _ := got["effort"].(string)
			if err != nil || got["launcher"] != "agy" || got["model"] != "configured-model" ||
				effort != tc.wantEffort || got["launcher_default_effort"] != nil {
				t.Fatalf("start params = %v, %v, want effort %q", got, err, tc.wantEffort)
			}
		})
	}
}

func TestAgentStartParamsKeepsPinWhenLauncherDefaultChanges(t *testing.T) {
	const pin = "gpt-6.2-sol"
	s, _, _ := modelService(t)
	launcher := models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "cx", Agent: "codex", Model: pin}}
	check := func(params map[string]any, model, explicit any) {
		t.Helper()
		got, err := s.AgentStartParams(t.Context(), AgentStartParams{MachineID: "server", Params: params})
		if err != nil || got["launcher"] != "cx" || got["model"] != model || got["explicit_model"] != explicit {
			t.Fatalf("start params = %v, %v, want launcher cx, model %v and explicit_model %v", got, err, model, explicit)
		}
	}

	putLaunchers(t, s, launcher)
	binding := ModelBinding{Provider: "launcher.cx"}
	setModel(t, s, "agent.new", binding)
	check(map[string]any{"launcher": "cx", "model": pin}, pin, pin)
	binding.Model = pin
	setModel(t, s, "agent.new", binding)
	// The model agent.new names is explicit for the start (models_apply.go), so a gateway node keeps it.
	check(nil, pin, pin)
	launcher.Model = "gpt-6.2-astra"
	putLaunchers(t, s, launcher)
	check(nil, pin, pin)

	binding.Model = ""
	setModel(t, s, "agent.new", binding)
	check(map[string]any{"launcher": "cx", "model": ""}, nil, nil)
	check(map[string]any{"launcher": "cx", "model": pin}, pin, pin)
}

func TestAgentStartParamsKeepsExplicitPresetModelAndEffort(t *testing.T) {
	for _, tc := range []struct {
		name, launcher, agent, preset, canonical, model, effort string
	}{
		{name: "codex official", launcher: "codex", agent: "codex", preset: "codex-official", canonical: "codex-official", model: "gpt-6.2-sol", effort: "medium"},
		{name: "deepseek standard", launcher: "deepseek", agent: "claude", preset: "standard", canonical: "dev", model: "deepseek-flash", effort: "max"},
		{name: "deepseek strong", launcher: "deepseek", agent: "claude", preset: "strong", canonical: "core", model: "deepseek-flash", effort: "max"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFakeHub().withMachine()
			f.launcherList = []proto.Launcher{{Name: tc.launcher, Agent: tc.agent, Source: "zshrc"}}
			s := newTestService(t, f)
			setModel(t, s, "agent.new", ModelBinding{Provider: models.LauncherProvider(tc.launcher), Model: tc.model, Effort: "max"})
			saveTier(t, s, tc.preset, models.ModelTier{Launcher: tc.launcher, Model: tc.model, Effort: tc.effort})

			presets, err := s.machinePresets(t.Context(), "server", "")
			if err != nil || len(presets) != 1 || presets[0].Name != tc.canonical || presets[0].Model != tc.model || presets[0].Effort != tc.effort {
				t.Fatalf("launcher-list preset = %+v, %v", presets, err)
			}
			params, err := s.AgentStartParams(t.Context(), AgentStartParams{
				MachineID: "server",
				Params:    map[string]any{"tier": tc.preset, "cwd": "/code"},
			})
			if err != nil || params["launcher"] != tc.launcher || params["model"] != tc.model || params["effort"] != tc.effort {
				t.Fatalf("session start = %+v, %v; want %s/%s/%s", params, err, tc.launcher, tc.model, tc.effort)
			}
		})
	}
}

func TestAgentStartClaudeBypassesPermissions(t *testing.T) {
	for _, tc := range []struct {
		name, launcher, listed, agent, want string
	}{
		{"default Claude", "", "claude", "claude", "bypassPermissions"},
		{"aliased Claude", "cc-grok", "cc-grok", "claude", "bypassPermissions"},
		{"Codex", "codex", "codex", "codex", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, f := newQuietService(t)
			f.launcherList = []proto.Launcher{{Name: tc.listed, Agent: tc.agent}}
			input := map[string]any{"machine": "box", "cwd": "/code/app", "prompt": "Inspect the failure"}
			if tc.launcher != "" {
				input["launcher"] = tc.launcher
			}
			args, err := json.Marshal(input)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := s.runTool(context.Background(), "server", "conv1", "agent_start", args); err != nil {
				t.Fatal(err)
			}
			if len(f.starts) != 1 {
				t.Fatalf("starts = %v", f.starts)
			}
			if got, _ := f.starts[0]["permission_mode"].(string); got != tc.want {
				t.Fatalf("permission_mode = %q, want %q; start = %v", got, tc.want, f.starts[0])
			}
		})
	}
}

// POST /api/v1/tabs/autoname renames the tabs nobody named after their sessions' titles, one name per space.
func TestAutonameTabs(t *testing.T) {
	f := newFakeHub()
	f.tabReply = "fix-login"
	f.setSessions("box",
		proto.Session{SessionID: "a", Title: "修登录", SpaceKind: "herdr", SpaceID: "w1", TabID: "t1", SlotName: "2", Status: proto.StatusIdle},
		proto.Session{SessionID: "b", Title: "修登录页", SpaceKind: "herdr", SpaceID: "w1", TabID: "t2", SlotName: "agent-3", Status: proto.StatusIdle},
		proto.Session{SessionID: "c", Title: "named", SpaceKind: "herdr", SpaceID: "w1", TabID: "t3", SlotName: "leader", Status: proto.StatusIdle},
		proto.Session{SessionID: "d", Title: "gone", SpaceKind: "herdr", SpaceID: "w1", TabID: "t4", SlotName: "4", Status: proto.StatusOffline})
	s := newTestService(t, f)
	w := serve(s, "POST", "/api/v1/tabs/autoname", `{"dry_run":true}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"to":"fix-login"`) || !strings.Contains(w.Body.String(), `"to":"fix-login-2"`) ||
		strings.Contains(w.Body.String(), `"leader"`) {
		t.Fatalf("dry run: %d %s", w.Code, w.Body)
	}
	if f.sent() != 0 {
		t.Fatal("a dry run renamed")
	}
	if w := serve(s, "POST", "/api/v1/tabs/autoname", `{}`); w.Code != 200 || f.sent() != 2 {
		t.Fatalf("renamed %d: %s", f.sent(), w.Body)
	}
}

// Orca's tabs are renamed the same way (#17043): "Terminal", the name Orca gives a tab opened without one, is a name
// nobody chose; a tab someone named is left as it is.
func TestAutonameOrcaTabs(t *testing.T) {
	f := newFakeHub()
	f.tabReply = "fix-login"
	f.setSessions("box",
		proto.Session{SessionID: "a", Title: "Fix the login", SpaceKind: "orca", SpaceID: "repo::/work/app", TabID: "tab1", SlotName: "Terminal", Status: proto.StatusIdle},
		proto.Session{SessionID: "b", Title: "Review", SpaceKind: "orca", SpaceID: "repo::/work/app", TabID: "tab2", SlotName: "persona", Status: proto.StatusDone},
		proto.Session{SessionID: "c", Title: "named", SpaceKind: "orca", SpaceID: "repo::/work/app", TabID: "tab3", SlotName: "leader", Status: proto.StatusIdle})
	s := newTestService(t, f)
	w := serve(s, "POST", "/api/v1/tabs/autoname", `{"dry_run":true}`)
	if w.Code != 200 || !strings.Contains(w.Body.String(), `"from":"Terminal","to":"fix-login"`) ||
		!strings.Contains(w.Body.String(), `"from":"persona","to":"fix-login-2"`) || strings.Contains(w.Body.String(), `"leader"`) {
		t.Fatalf("dry run: %d %s", w.Code, w.Body)
	}
	if w := serve(s, "POST", "/api/v1/tabs/autoname", `{}`); w.Code != 200 || f.sent() != 2 {
		t.Fatalf("renamed %d: %s", f.sent(), w.Body)
	}
}

// A start in plan mode records the mode that follows its plan (#3784); any other start is left as it is.
func TestSetPlanThen(t *testing.T) {
	s := newTestService(t, newFakeHub())
	ctx := context.Background()
	plan := map[string]any{"permission_mode": "plan"}
	s.setPlanThen(ctx, "box", plan)
	if then, _ := plan["plan_then"].(string); then != s.taskPermission(ctx, "box", nil) || then == "" || then == "plan" {
		t.Fatalf("plan_then = %q, want the writable default %q", then, s.taskPermission(ctx, "box", nil))
	}
	own := map[string]any{"permission_mode": "plan", "plan_then": "acceptEdits"}
	s.setPlanThen(ctx, "box", own)
	if own["plan_then"] != "acceptEdits" {
		t.Fatalf("a start's own plan_then was replaced: %v", own["plan_then"])
	}
	for _, mode := range []string{"", "default", "bypassPermissions"} {
		p := map[string]any{"permission_mode": mode}
		s.setPlanThen(ctx, "box", p)
		if _, set := p["plan_then"]; set {
			t.Fatalf("mode %q got a plan_then", mode)
		}
	}
}
