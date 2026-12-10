//go:build !assistant_shard || assistant_models

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The model configuration (models.go, models_launchers.go): its records, providers and keys are the assistant's; the
// hub's facts (the machines' launchers, the plugins') come from the fake hub.

func TestModelConfigurationExtensionFailureIsVisible(t *testing.T) {
	s, f, _ := modelService(t)
	f.voice = []assistantwire.VoicePlugin{{ID: "voice", Name: "Voice", Error: "读不到扩展模型列表"}}
	if p := purposeOf(t, s, "plugin.voice"); p.Status != "读不到扩展模型列表" || p.Kind != "plugin" {
		t.Fatalf("plugin failure was hidden: %+v", p)
	}
	f.voice = []assistantwire.VoicePlugin{{ID: "voice", Name: "Voice", Models: []models.ModelChoice{{ID: "v1"}}, Default: "v1"}}
	if r := modelRequest(s, "PATCH", "plugin.voice", `{"revision":0,"model":"v2"}`); r.Code != 400 {
		t.Fatalf("a model the plugin does not offer: %d %s", r.Code, r.Body.String())
	}
	if r := modelRequest(s, "PATCH", "plugin.voice", `{"revision":0,"model":"v1"}`); r.Code != 200 {
		t.Fatalf("%d %s", r.Code, r.Body.String())
	}
	params := map[string]any{}
	if err := s.models().ApplyModel(context.Background(), "plugin.voice", params); err != nil || params["model"] != "v1" {
		t.Fatalf("%v %v", params, err)
	}
}

// "Sorting" is not changed to one that cannot be called while plugins that need it are on (the hub names them).
func TestTriageModelInUseByPlugins(t *testing.T) {
	s, f, _ := modelService(t)
	f.needTriage = []string{"Example Notes"}
	r := modelRequest(s, "PATCH", "inbox.triage", `{"revision":0,"provider":"legacy.ai"}`)
	var out map[string]any
	_ = json.Unmarshal(r.Body.Bytes(), &out)
	if r.Code != 422 || out["code"] != "triage_model_in_use" || fmt.Sprint(out["plugins"]) != "[Example Notes]" {
		t.Fatalf("%d %s", r.Code, r.Body.String())
	}
	f.needTriage = nil
	if r := modelRequest(s, "PATCH", "inbox.triage", `{"revision":0,"provider":"legacy.ai"}`); r.Code == 422 {
		t.Fatalf("nothing needs it: %d %s", r.Code, r.Body.String())
	}
}

func TestSixModelCategoriesCatalog(t *testing.T) {
	s, _, _ := modelService(t)
	setTasks(s, schedule.Task{ID: "one", Title: "不应出现在模型配置里的任务", Enabled: true})
	r := modelRequest(s, "GET", "", "")
	if r.Code != http.StatusOK {
		t.Fatal(r.Body.String())
	}
	var catalog struct {
		Purposes []models.ModelPurpose `json:"purposes"`
	}
	if err := json.Unmarshal(r.Body.Bytes(), &catalog); err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, p := range catalog.Purposes {
		ids = append(ids, p.ID)
		if models.AgentsOverride(p.ID) {
			if p.CategoryID != "agent.new" || p.Parent != "agent.new" || len(p.Fields) == 0 {
				t.Fatalf("%s missing independent editor: %+v", p.ID, p)
			}
		} else if p.ID == models.PurposeLarkAgent {
			if p.CategoryID != "assistant" || p.Parent != "assistant" || len(p.Fields) == 0 {
				t.Fatalf("lark.agent must follow conversation defaults: %+v", p)
			}
		} else if p.ID == models.PurposeMain || p.ID == models.PurposeSupervise || p.ID == purposeMeetingRoom {
			if p.CategoryID != "assistant" || p.Parent != "assistant" || p.Launch != "headless" || len(p.Uses) != 0 || len(p.Fields) == 0 {
				t.Fatalf("%s missing independent editor: %+v", p.ID, p)
			}
		} else if p.ID == purposeMeetingMinutes {
			if p.CategoryID != "kb" || p.Parent != "kb" || p.Launch != "" || len(p.Uses) != 0 || len(p.Fields) == 0 {
				t.Fatalf("%s missing independent editor: %+v", p.ID, p)
			}
		} else if p.CategoryID != p.ID || len(p.Uses) == 0 || len(p.Fields) == 0 {
			t.Fatalf("category missing scope or editor: %+v", p)
		}
	}
	want := []string{"assistant", "agent.new", "kb", "inbox.triage", "agent.delegate", "translate", models.PurposeAgent, models.PurposeLarkAgent, models.PurposeSupervise, purposeMeetingRoom, purposeMeetingMinutes, models.PurposeMain, models.PurposeReviewCode, models.PurposeReviewPlan}
	if !reflect.DeepEqual(ids, want) || !reflect.DeepEqual(ids, models.ModelConfigIDs) {
		t.Fatalf("catalog is not the ordered categories, the AI twin, Lark /agent, the background supervisor and the two meeting purposes: %v", ids)
	}
}

func TestModelUsesAreReadOnlyAndIgnoreDeprecatedOverrides(t *testing.T) {
	s, _, _ := modelService(t)
	ctx := context.Background()
	setTasks(s, schedule.Task{ID: "one", Title: "任务", Launcher: "old-task", Model: "old-model", Effort: "low", Enabled: true})
	bindings := map[string]ModelBinding{
		"assistant":    {Provider: "launcher.conversation", Model: "conversation", Effort: "high"},
		"agent.new":    {Provider: "launcher.agent", Model: "agent", Effort: "xhigh"},
		"kb":           {Provider: "legacy.kb", Model: "processing"},
		"inbox.triage": {Provider: "legacy.triage", Model: "screening", Effort: "off"},
	}
	for id, binding := range bindings {
		setModel(t, s, id, binding)
	}
	ids := []string{}
	for _, p := range models.ModelPurposes {
		if p.Parent != "" && !models.OwnModelRecord(p.ID) { // the uses with a record of their own are set apart on purpose
			ids = append(ids, p.ID)
		}
	}
	for _, id := range ids {
		old := ModelBinding{Provider: "launcher.deprecated", Model: "deprecated", Effort: "low"}
		setModel(t, s, id, old)
		b, err := s.models().ResolveModel(ctx, id)
		if err != nil || b != bindings[models.ModelCategoryID(id)] {
			t.Fatalf("%s did not follow its category: %+v %v", id, b, err)
		}
		p, err := s.models().ModelPurpose(ctx, id, s.models().ModelProviders(ctx))
		if err != nil || len(p.Fields) != 0 || p.Override != (ModelBinding{}) || p.CategoryID != models.ModelCategoryID(id) {
			t.Fatalf("%s exposed an editable use: %+v %v", id, p, err)
		}
		if r := modelRequest(s, "PATCH", id, `{"revision":1,"model":"another"}`); r.Code != http.StatusBadRequest {
			t.Fatalf("%s accepted an individual override: %d %s", id, r.Code, r.Body.String())
		}
		stored, err := s.models().ModelRecord(ctx, id)
		if err != nil || stored.Binding != old {
			t.Fatalf("deprecated record was destroyed: %+v %v", stored, err)
		}
	}
}

// One scheduled task can run on its own launcher, model and effort; the others keep following Main chat, and the
// pre-#1570 records (model_config.task.<id>) never come back.
func TestATaskCanOverrideMainChatAndOtherTasksFollowIt(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	setTasks(s, schedule.Task{ID: "job", Title: "发布守护", Repeat: schedule.RepeatInterval, EveryMinutes: 30, Enabled: true},
		schedule.Task{ID: "other", Title: "巡检", Repeat: schedule.RepeatInterval, EveryMinutes: 60, Enabled: true})
	f.zshrc = map[string][]proto.Launcher{"server": {{Name: "cheap", Model: "cheap-default"}}}
	main := ModelBinding{Provider: "launcher.claude", Model: "claude-opus-5-5", Effort: "high"}
	setModel(t, s, "assistant", main)
	// What a task had before #1570: still there, and not what the task runs.
	dormant := models.ModelRecord{Revision: 7, Binding: ModelBinding{Provider: "launcher.cheap", Model: "long-ago"}}
	if err := s.store().PutSetting(ctx, models.ModelKey("task.job"), dormant); err != nil {
		t.Fatal(err)
	}
	if b, err := s.models().ResolveModel(ctx, "task.job"); err != nil || b != main {
		t.Fatalf("the dormant record came back: %+v %v", b, err)
	}
	p := purposeOf(t, s, "task.job")
	if p.CategoryID != "assistant" || p.Parent != "assistant" || p.Revision != 0 || p.Override != (ModelBinding{}) ||
		p.InheritedFrom != models.PurposeName(i18n.ZhHans, "assistant") || len(p.Fields) == 0 || !slices.Contains(p.ProviderIDs, "launcher.cheap") ||
		p.Effective != main || p.MachineID != "server" {
		t.Fatalf("task purpose: %+v", p)
	}
	if p := purposeOf(t, s, "task.other"); p.Override != (ModelBinding{}) || p.Effective != main {
		t.Fatalf("a task without an override already differs: %+v", p)
	}
	// The task's own launcher, model and effort; its own record and revision.
	if r := modelRequest(s, "PATCH", "task.job", `{"revision":0,"provider":"launcher.cheap","model":"cheap-model","effort":"low"}`); r.Code != http.StatusOK {
		t.Fatalf("%d %s", r.Code, r.Body.String())
	}
	if b, err := s.models().ResolveModel(ctx, "task.job"); err != nil || b != (ModelBinding{Provider: "launcher.cheap", Model: "cheap-model", Effort: "low"}) {
		t.Fatalf("the task's override did not apply: %+v %v", b, err)
	}
	if b, _ := s.models().ResolveModel(ctx, "task.other"); b != main {
		t.Fatalf("another task followed the first one's override: %+v", b)
	}
	if b, _ := s.models().ResolveModel(ctx, "assistant"); b != main {
		t.Fatalf("Main chat changed: %+v", b)
	}
	var old models.ModelRecord
	if _, err := s.store().Setting(ctx, models.ModelKey("task.job"), &old); err != nil || old != dormant {
		t.Fatalf("the dormant record was touched: %+v %v", old, err)
	}
	p = purposeOf(t, s, "task.job")
	if p.Revision != 1 || p.Override.Provider != "launcher.cheap" || p.Override.Model != "cheap-model" || p.InheritedFrom != "" {
		t.Fatalf("task purpose after the save: %+v", p)
	}
	// Back to Main chat with nulls, as any other purpose.
	if r := modelRequest(s, "PATCH", "task.job", `{"revision":1,"provider":null,"model":null,"effort":null}`); r.Code != http.StatusOK {
		t.Fatalf("%d %s", r.Code, r.Body.String())
	}
	if b, err := s.models().ResolveModel(ctx, "task.job"); err != nil || b != main {
		t.Fatalf("clearing did not return to Main chat: %+v %v", b, err)
	}
	// The schedule tools' sparse fields: a launcher alone takes that launcher's default model, and "" clears.
	text := func(v string) *string { return &v }
	if err := s.schedule().SetTaskModel(ctx, "other", text("cheap"), nil, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := s.models().ResolveModel(ctx, "task.other"); b.Provider != "launcher.cheap" || b.Model != "" || b.Effort != "" {
		t.Fatalf("tool launcher: %+v", b)
	}
	if err := s.schedule().SetTaskModel(ctx, "other", text("no-such-launcher"), nil, nil); err == nil {
		t.Fatal("an unknown launcher was accepted")
	}
	if err := s.schedule().SetTaskModel(ctx, "other", text(""), nil, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := s.models().ResolveModel(ctx, "task.other"); b != main {
		t.Fatalf("tool clear: %+v", b)
	}
	// A model alone pins the launcher the task runs on now, so a later Main chat change cannot pair it with another
	// agent; clearing returns it to whatever Main chat is then.
	if err := s.schedule().SetTaskModel(ctx, "other", nil, text("pinned-model"), nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := s.models().ResolveModel(ctx, "task.other"); b.Provider != "launcher.claude" || b.Model != "pinned-model" {
		t.Fatalf("model-only did not pin its launcher: %+v", b)
	}
	later := ModelBinding{Provider: "launcher.cheap", Model: "cheap-default"}
	setModel(t, s, "assistant", later)
	if b, _ := s.models().ResolveModel(ctx, "task.other"); b.Provider != "launcher.claude" || b.Model != "pinned-model" {
		t.Fatalf("a later Main chat change moved the task: %+v", b)
	}
	if err := s.schedule().SetTaskModel(ctx, "other", text(""), nil, nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := s.models().ResolveModel(ctx, "task.other"); b != later {
		t.Fatalf("clearing after the pin: %+v", b)
	}
}

// The schedule tools take a task's launcher / model / effort when they create or edit it.
func TestScheduleToolsSetATasksOwnModel(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	f.zshrc = map[string][]proto.Launcher{"server": {{Name: "cheap", Model: "cheap-default"}}}
	main := ModelBinding{Provider: "launcher.claude", Model: "claude-opus-5-5", Effort: "high"}
	setModel(t, s, "assistant", main)
	tool := func(name, args string) string {
		t.Helper()
		out, err := s.runTool(ctx, "server", "main", name, json.RawMessage(args))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		return out
	}
	task := func(title string) schedule.Task {
		t.Helper()
		sc := s.schedule().LoadSchedule(ctx)
		sc.Mu.Lock()
		defer sc.Mu.Unlock()
		for _, t := range sc.Tasks {
			if t.Title == title {
				return t
			}
		}
		t.Fatalf("no task %q", title)
		return schedule.Task{}
	}
	attestScheduleOwner(t, s, "server", "main")
	tool("schedule_routine", `{"title":"巡检","prompt":"看看","time":"09:00","launcher":"cheap","model":"cheap-model","effort":"low","user_requested":true}`)
	rt := task("巡检")
	if b, err := s.models().ResolveModel(ctx, "task."+rt.ID); err != nil ||
		b != (ModelBinding{Provider: "launcher.cheap", Model: "cheap-model", Effort: "low"}) {
		t.Fatalf("routine model: %+v %v", b, err)
	}
	tool("schedule_followup", `{"title":"看一眼","prompt":"看看","at":"30m","new_conversation":true,"launcher":"cheap"}`)
	fu := task("看一眼")
	if b, _ := s.models().ResolveModel(ctx, "task."+fu.ID); b.Provider != "launcher.cheap" || b.Model != "" || b.Effort != "" {
		t.Fatalf("follow-up model: %+v", b)
	}
	// An unknown launcher creates no task that cannot run.
	if _, err := s.runTool(ctx, "server", "main", "schedule_routine",
		json.RawMessage(`{"title":"坏的","prompt":"看看","time":"10:00","launcher":"no-such-launcher","user_requested":true}`)); err == nil {
		t.Fatal("an unknown launcher was accepted")
	}
	if _, ok := func() (schedule.Task, bool) {
		sc := s.schedule().LoadSchedule(ctx)
		sc.Mu.Lock()
		defer sc.Mu.Unlock()
		for _, t := range sc.Tasks {
			if t.Title == "坏的" {
				return t, true
			}
		}
		return schedule.Task{}, false
	}(); ok {
		t.Fatal("a routine that could not take its launcher was left behind")
	}
	// Editing an existing routine checks the model before saving the rest of the change.
	if _, err := s.runTool(ctx, "server", "main", "schedule_routine",
		json.RawMessage(`{"id":"`+rt.ID+`","time":"10:30","launcher":"no-such-launcher"}`)); err == nil {
		t.Fatal("an unknown launcher was accepted on an existing routine")
	}
	if got := task("巡检"); got.Time != "09:00" {
		t.Fatalf("the refused edit was partly saved: %+v", got)
	}
	// A follow-up that continues this conversation keeps its launcher; its own needs new_conversation.
	if _, err := s.runTool(ctx, "server", "main", "schedule_followup",
		json.RawMessage(`{"title":"跟进的","prompt":"看看","at":"30m","launcher":"cheap"}`)); err == nil {
		t.Fatal("a model override for a follow-up into this conversation was accepted")
	}
	if _, ok := func() (schedule.Task, bool) {
		sc := s.schedule().LoadSchedule(ctx)
		sc.Mu.Lock()
		defer sc.Mu.Unlock()
		for _, t := range sc.Tasks {
			if t.Title == "跟进的" {
				return t, true
			}
		}
		return schedule.Task{}, false
	}(); ok {
		t.Fatal("a refused follow-up was saved")
	}
	// The routine has its own model; Main chat still does not.
	if b, _ := s.models().ResolveModel(ctx, "assistant"); b != main {
		t.Fatalf("Main chat changed: %+v", b)
	}
	// Deleting it clears that, so a later task that got the same id cannot inherit it.
	tool("delete_routine", `{"id":"`+rt.ID+`"}`)
	if r, err := s.models().ModelRecord(ctx, "task."+rt.ID); err != nil || r.Binding != (ModelBinding{}) {
		t.Fatalf("deleted task kept its model configuration: %+v %v", r, err)
	}
}

// The keys are sealed with the hub's secret.key, so the keys of the providers added before they were the assistant's
// still open; a missing file is made (once, whoever comes first).
func TestProviderKeysUseTheHubsSecretKey(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "secret.key")
	a := New(Options{Hub: newFakeHub(), SecretKey: path})
	sealed, err := a.models().SealKey("sk-old")
	if err != nil || sealed == "" || sealed == "sk-old" {
		t.Fatalf("%q %v", sealed, err)
	}
	if b, err := os.ReadFile(path); err != nil || len(b) != 32 {
		t.Fatalf("secret.key: %d bytes, %v", len(b), err)
	}
	b := New(Options{Hub: newFakeHub(), SecretKey: path}) // a restart, or the hub: the same file
	if plain, err := b.models().OpenKey(sealed); err != nil || plain != "sk-old" {
		t.Fatalf("%q %v", plain, err)
	}
}

// TestAutoTabNameLive names a few tasks with a real model:
// PERSONA_LIVE_AI='{"base_url":"…","api_key_file":"…","model":"…"}' go test -run AutoTabNameLive -v ./internal/assistant
func TestAutoTabNameLive(t *testing.T) {
	raw := os.Getenv("PERSONA_LIVE_AI")
	if raw == "" {
		t.Skip("PERSONA_LIVE_AI not set")
	}
	var cfg ai.Config
	if err := json.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	f := newFakeHub()
	f.hello.Models.AI = cfg
	s := newTestService(t, f)
	for _, p := range []string{"iPhone Duo 展开点击切换 agent，侧边会先收起再展开请修复", "把终端从 tab 栏去掉",
		"研究和实现怎么做飞书的 AI 分身：自动收集重要信息，判断是否需要处理，用 agent 处理并草拟回复", "fix the flaky login test on CI"} {
		start := time.Now()
		name := s.tabName(context.Background(), p)
		t.Logf("%-6s %q ← %s", time.Since(start).Round(10*time.Millisecond), name, p)
		if name == "" {
			t.Errorf("no name for %q", p)
		}
	}
}

// The model agent.new resolves to is explicit for the start: a managed gateway node keeps that Claude ID instead of
// dropping it as a mere default (node launcher_settings.go). A caller's own explicit_model stays.
func TestAgentNewModelIsExplicit(t *testing.T) {
	s, _, _ := modelService(t)
	ctx := context.Background()
	setModel(t, s, "agent.new", ModelBinding{Provider: "launcher.ag", Model: "claude-opus-5-5"})
	params, err := s.AgentStartParams(ctx, AgentStartParams{MachineID: "server", Params: map[string]any{}})
	if err != nil {
		t.Fatal(err)
	}
	if params["model"] != "claude-opus-5-5" || params["explicit_model"] != "claude-opus-5-5" {
		t.Fatalf("model %v, explicit_model %v, want claude-opus-5-5", params["model"], params["explicit_model"])
	}
	params, err = s.AgentStartParams(ctx, AgentStartParams{MachineID: "server", Params: map[string]any{"model": "claude-sonnet-5-5"}})
	if err != nil {
		t.Fatal(err)
	}
	if params["explicit_model"] != "claude-sonnet-5-5" {
		t.Fatalf("caller's explicit_model replaced: %v", params["explicit_model"])
	}
}
