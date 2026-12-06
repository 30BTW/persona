//go:build !assistant_shard || assistant_models

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type modelRunErrHub struct {
	Hub
	expiredDeviceCalls atomic.Int32
}

func (h *modelRunErrHub) DeviceCall(ctx context.Context, p DeviceCall) (json.RawMessage, error) {
	if p.Device == DeviceAll && p.Method == DeviceDevicesList && ctx.Err() != nil {
		h.expiredDeviceCalls.Add(1)
		return nil, ctx.Err()
	}
	return h.Hub.DeviceCall(ctx, p)
}

// Formatting a model run failure must not make another RPC with the context whose expiry caused that failure.
func TestModelRunErrorDoesNotReuseExpiredContextForDeviceName(t *testing.T) {
	s, f, _ := modelService(t)
	f.devices = []Device{{ID: "server", Name: "Build machine"}}
	hub := &modelRunErrHub{Hub: f}
	s.hub = hub
	var logs logBuffer
	s.logf = logs.logf
	config := ai.Config{ViaMachine: "server", RunLauncher: "claude"}

	ctx, cancel := context.WithTimeout(context.Background(), 0)
	defer cancel()
	<-ctx.Done()
	err := s.models().ModelRunErr(ctx, config, context.DeadlineExceeded)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timeout identity was lost: %v", err)
	}
	want := i18n.T(s.lang(context.Background()), "assistant-models.err_run_timeout", i18n.Args{"name": "server", "launcher": "claude"})
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("timeout %q does not contain %q", err, want)
	}
	if got := hub.expiredDeviceCalls.Load(); got != 0 {
		t.Errorf("expired context made %d devices.list calls", got)
	}
	if strings.Contains(logs.String(), "assistant: devices") {
		t.Errorf("secondary devices log: %s", logs.String())
	}

	err = s.models().ModelRunErr(context.Background(), config, context.DeadlineExceeded)
	want = i18n.T(s.lang(context.Background()), "assistant-models.err_run_timeout", i18n.Args{"name": "Build machine", "launcher": "claude"})
	if !strings.Contains(err.Error(), want) {
		t.Fatalf("live context did not use the display name: %q does not contain %q", err, want)
	}
}

// An API purpose may pick plain claude, codex, or agy (no gateway, no key): Model configuration offers them with the
// main chat's computer, and requests run there as model.run with the system prompt, the turns and the chosen model;
// "off" leaves the effort to the launcher. Offline, logged out and old nodes say so; with no main chat computer the
// status says to choose one; unsupported CLIs (such as omp) are not offered, and a launcher since deleted is an error,
// not a run.
func TestAPIPurposeRunsOnALauncher(t *testing.T) {
	s, f, _ := modelService(t)
	devs := &runDevs{}
	s.devs = devs

	p := purposeOf(t, s, "kb")
	if p.MachineID != "server" || !slices.Contains(p.ProviderIDs, "launcher.claude") {
		t.Fatalf("kb offers %v on %q", p.ProviderIDs, p.MachineID)
	}
	if r := modelRequest(s, "PATCH", "kb", `{"revision":0,"provider":"launcher.claude","model":"bad model"}`); r.Code != 400 {
		t.Fatalf("bad model id: %d %s", r.Code, r.Body.String())
	}
	if r := modelRequest(s, "PATCH", "kb", `{"revision":0,"provider":"launcher.claude","model":"m-1"}`); r.Code != 200 {
		t.Fatalf("pick claude: %d %s", r.Code, r.Body.String())
	}
	if p := purposeOf(t, s, "kb"); p.Status != models.ModelUnverified {
		t.Fatalf("status: %q", p.Status)
	}
	text, err := s.models().PurposeModel("kb.compress").Complete(context.Background(), "sys", "hi", 64)
	if err != nil || text != "answer to hi" || len(devs.saw) != 1 {
		t.Fatalf("complete: %q %v %d", text, err, len(devs.saw))
	}
	if got := devs.saw[0]; got.Launcher != "claude" || got.Model != "m-1" || got.System != "sys" || got.TimeoutMS <= 0 {
		t.Fatalf("params: %+v", got)
	}
	reply, err := s.models().PurposeModel("kb").Chat(context.Background(), ai.Request{Messages: []ai.Message{
		{Role: ai.RoleUser, Content: "first"}, {Role: ai.RoleAssistant, Content: "reply"}, {Role: ai.RoleUser, Content: "second"}}})
	if err != nil || reply.Model != "m-run" {
		t.Fatalf("chat: %+v %v", reply, err)
	}
	if in := devs.saw[1].Prompt; !strings.Contains(in, "User:\nfirst") || !strings.Contains(in, "Assistant:\nreply") || !strings.HasSuffix(strings.TrimSpace(strings.Split(in, "second")[0]), "User:") {
		t.Fatalf("transcript: %q", in)
	}

	// Triage defaults to "off", an API word: the launcher's own effort.
	if r := modelRequest(s, "PATCH", "inbox.triage", `{"revision":0,"provider":"launcher.claude"}`); r.Code != 200 {
		t.Fatalf("triage: %d %s", r.Code, r.Body.String())
	}
	if _, err := s.models().PurposeModel("inbox.judge").Complete(context.Background(), "", "x", 16); err != nil || devs.saw[2].Effort != "" {
		t.Fatalf("triage run: %v %+v", err, devs.saw[2])
	}

	lang := s.lang(context.Background())
	args := i18n.Args{"name": "server", "launcher": "claude"}
	for _, tc := range []struct {
		err  error
		want string
	}{
		{fmt.Errorf("server: %w", apierr.ErrOffline), i18n.T(lang, "assistant-models.err_run_offline", args)},
		{&rpc.Error{Code: proto.CodeModelRunLoggedOut, Message: "x"}, i18n.T(lang, "assistant-models.err_run_logged_out", args)},
		{&rpc.Error{Code: proto.CodeModelRunTimeout, Message: "x"}, i18n.T(lang, "assistant-models.err_run_timeout", args)},
		{&rpc.Error{Code: proto.CodeModelRunQuota, Message: "model.run: You've hit your usage limit · resets 5pm"}, i18n.T(lang, "assistant-models.err_run_quota_reason", i18n.Args{"name": "server", "launcher": "claude", "reason": "You've hit your usage limit · resets 5pm"})},
		{&rpc.Error{Code: proto.CodeModelRunRateLimit, Message: "model.run: 429 Too Many Requests"}, "429 Too Many Requests"},
		{&rpc.Error{Code: proto.CodeNodeOutdated, Message: "Update the node"}, "Update the node"},
	} {
		devs.err = tc.err
		if _, err := s.models().PurposeModel("kb").Complete(context.Background(), "", "x", 16); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("%v: got %v, want %q", tc.err, err, tc.want)
		}
	}

	// Codex and Antigravity launchers are offered and callable via model.run (#12027); unsupported CLIs (such as omp)
	// and deleted launchers remain rejected.
	devs.err = nil
	putLaunchers(t, s,
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "anti", Agent: "agy", API: "responses"}},
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "cx", Agent: "codex", API: "responses"}},
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "myomp", Agent: "omp", API: "responses"}},
	)
	p = purposeOf(t, s, "kb")
	for _, wantID := range []string{"launcher.claude", "launcher.anti", "launcher.cx"} {
		if !slices.Contains(p.ProviderIDs, wantID) {
			t.Fatalf("%s not offered: %v", wantID, p.ProviderIDs)
		}
	}
	if slices.Contains(p.ProviderIDs, "launcher.myomp") {
		t.Fatalf("unsupported omp launcher offered: %v", p.ProviderIDs)
	}
	for _, tc := range []struct {
		name, model, effort string
	}{
		{name: "cx", model: "gpt-6.1-terra", effort: "high"},
		{name: "anti", model: "gemini-4-hydrogen-low", effort: "low"},
	} {
		cur := purposeOf(t, s, "kb")
		body := fmt.Sprintf(`{"revision":%d,"provider":"launcher.%s","model":%q,"effort":%q}`, cur.Revision, tc.name, tc.model, tc.effort)
		if r := modelRequest(s, "PATCH", "kb", body); r.Code != 200 {
			t.Fatalf("pick %s: %d %s", tc.name, r.Code, r.Body.String())
		}
		before := len(devs.saw)
		text, err := s.models().PurposeModel("kb").Complete(context.Background(), "sys-"+tc.name, "hi-"+tc.name, 64)
		if err != nil || text != "answer to hi-"+tc.name || len(devs.saw) != before+1 {
			t.Fatalf("%s complete: %q %v", tc.name, text, err)
		}
		got := devs.saw[len(devs.saw)-1]
		if got.Launcher != tc.name || got.Model != tc.model || got.Effort != tc.effort || got.System != "sys-"+tc.name {
			t.Fatalf("%s params: %+v", tc.name, got)
		}
	}
	// Restore kb back to launcher.claude for the no-machine status check below.
	cur := purposeOf(t, s, "kb")
	if r := modelRequest(s, "PATCH", "kb", fmt.Sprintf(`{"revision":%d,"provider":"launcher.claude","model":"m-1"}`, cur.Revision)); r.Code != 200 {
		t.Fatalf("restore claude: %d %s", r.Code, r.Body.String())
	}
	for _, name := range []string{"myomp", "gone"} {
		if _, err := s.models().ApiConfig(context.Background(), ModelBinding{Provider: "launcher." + name}); err == nil {
			t.Fatalf("%s runs", name)
		}
	}

	// No main chat computer configured: still offered, and the status names the setting.
	f.hello.Assistant.MachineID = ""
	f.hello.Assistant.Machines = nil
	s.settingsChanged(context.Background())
	if p := purposeOf(t, s, "kb"); !slices.Contains(p.ProviderIDs, "launcher.claude") || p.Status != i18n.T(lang, "assistant-models.err_run_no_machine") {
		t.Fatalf("no machine: %v %q", p.ProviderIDs, p.Status)
	}
}

func TestInboxGroupUsageReportsBothRoutes(t *testing.T) {
	s, hub, _ := modelService(t)
	ctx := context.Background()
	var logs logBuffer
	s.logf = logs.logf
	usage := ai.Usage{InputTokens: 14, OutputTokens: 7, CacheReadInputTokens: 95, CacheCreationInputTokens: 83}
	s.devs = &runDevs{usage: usage}

	relay := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
			http.NotFound(w, r)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"model": "relay-model", "usage": usage,
			"content": []map[string]string{{"type": "text", "text": "relay reply"}},
		})
	}))
	defer relay.Close()
	hub.hello.Models.AI = ai.Config{BaseURL: relay.URL, APIKey: "private-test-key", Model: "relay-model"}

	call := func(want string) {
		t.Helper()
		text, err := s.models().PurposeModelFor(purposeTriage, "inbox_group").Complete(ctx, "", "private-test-prompt", 64)
		if err != nil || text != want {
			t.Fatalf("reply: %q %v, want %q", text, err, want)
		}
	}
	call("relay reply")
	if r := modelRequest(s, "PATCH", "inbox.triage", `{"revision":0,"provider":"launcher.claude"}`); r.Code != http.StatusOK {
		t.Fatalf("pick claude: %d %s", r.Code, r.Body.String())
	}
	call("answer to private-test-prompt")

	got := logs.String()
	if strings.Count(got, "model_usage ") != 2 || strings.Contains(got, "private-test-") {
		t.Fatalf("usage log: %s", got)
	}
	const fields = `result=ok usage_reported=true input_tokens=14 output_tokens=7 cache_read_input_tokens=95 cache_creation_input_tokens=83`
	for _, want := range []string{
		`model_usage purpose="inbox.triage" operation="inbox_group" route=api provider="legacy.triage" model="relay-model" ` + fields,
		`model_usage purpose="inbox.triage" operation="inbox_group" route=cli provider="launcher.claude" model="m-run" ` + fields,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in:\n%s", want, got)
		}
	}
}

// An unconfigured API purpose uses the neutral no-model explanation (listing Claude Code, Codex, and Antigravity
// launchers as explicit choices alongside keyed API connections) in each language, even when Codex is installed.
func TestCodexOnlyAPIPurposeStatusExplainsTheLimitation(t *testing.T) {
	s, _, _ := modelService(t)
	putLaunchers(t, s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "codex", Agent: "codex", API: "responses"}})
	for _, lang := range []i18n.Lang{i18n.Default, i18n.En, i18n.Lang("ja")} {
		ctx := i18n.With(context.Background(), lang)
		p, err := s.models().ModelPurpose(ctx, "inbox.judge", s.models().ModelProviders(ctx))
		if err != nil {
			t.Fatal(err)
		}
		want := models.Mc(lang, models.ModelNoAPIStatus)
		if p.Status != want || !strings.Contains(p.Status, "Codex") || !strings.Contains(p.Status, "Claude Code") || !strings.Contains(p.Status, "Antigravity") {
			t.Errorf("%s: status %q, want %q naming Claude Code, Codex, and Antigravity", lang, p.Status, want)
		}
	}
}

// noAPIStatus does not trigger an online node refresh.
func TestNoAPIStatusUsesStoredNodeLauncherSnapshot(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	if err := s.store().PutSetting(ctx, models.LaunchersZshrcKey, map[string][]proto.Launcher{
		"server": {{Name: "cx", Source: "zshrc", Agent: "codex"}},
	}); err != nil {
		t.Fatal(err)
	}
	before := len(f.calls)
	if got := s.models().NoAPIStatus(ctx); got != models.ModelNoAPIStatus {
		t.Fatalf("status key %q, want %q", got, models.ModelNoAPIStatus)
	}
	for _, call := range f.calls[before:] {
		if call.Method == DeviceLaunchersList {
			t.Fatalf("status selection refreshed launchers on %s", call.Device)
		}
	}
}

// Without a model the done judge leaves a visible waiting reason on the task instead of only logging it.
func TestUnconfiguredDoneJudgeLeavesTheReasonOnTheTask(t *testing.T) {
	s, f, _ := modelService(t)
	f.hello.Locale = "en"
	putLaunchers(t, s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "codex", Agent: "codex", API: "responses"}})
	ctx := i18n.With(context.Background(), i18n.En)
	todo, err := s.createTodo(ctx, "Check the result", "", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	_, judgeErr := s.models().PurposeModel("inbox.judge").Complete(ctx, "", "reply", 16)
	if !ai.IsNotConfigured(judgeErr) {
		t.Fatalf("judge error: %v", judgeErr)
	}
	s.applyTaskDone(ctx, todo, todo.CreatedAt, false, taskDoneCheck{}, judgeErr)
	got := todoNow(s, todo.ID)
	want := models.Mc(i18n.En, models.ModelNoAPIStatus)
	if got.DoneAt != nil || got.Check == nil || got.Check.Verdict != verdictWaiting || got.Check.Reason != want {
		t.Fatalf("task: done %v, check %+v, want waiting with %q", got.DoneAt, got.Check, want)
	}
}

// An install without Codex gets the same no-model explanation naming all supported launcher choices.
func TestNoAPIStatusDoesNotBlameCodexWithoutIt(t *testing.T) {
	s, _, _ := modelService(t)
	for _, lang := range []i18n.Lang{i18n.Default, i18n.En, i18n.Lang("ja")} {
		ctx := i18n.With(context.Background(), lang)
		p, err := s.models().ModelPurpose(ctx, "inbox.judge", s.models().ModelProviders(ctx))
		if err != nil {
			t.Fatal(err)
		}
		if want := models.Mc(lang, models.ModelNoAPIStatus); p.Status != want {
			t.Errorf("%s: status %q, want %q", lang, p.Status, want)
		}
	}
}

// The task reason uses the neutral no-model explanation when no model is configured.
func TestUnconfiguredDoneJudgeUsesNeutralReasonWithoutCodex(t *testing.T) {
	s, f, _ := modelService(t)
	f.hello.Locale = "en"
	ctx := i18n.With(context.Background(), i18n.En)
	todo, err := s.createTodo(ctx, "Check the result", "", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	_, judgeErr := s.models().PurposeModel("inbox.judge").Complete(ctx, "", "reply", 16)
	if !ai.IsNotConfigured(judgeErr) {
		t.Fatalf("judge error: %v", judgeErr)
	}
	s.applyTaskDone(ctx, todo, todo.CreatedAt, false, taskDoneCheck{}, judgeErr)
	got := todoNow(s, todo.ID)
	if got.Check == nil || got.Check.Verdict != verdictWaiting || got.Check.Reason != models.Mc(i18n.En, models.ModelNoAPIStatus) {
		t.Fatalf("task check: %+v", got.Check)
	}
}

// The done judge does not refresh nodes just to explain an unavailable model.
func TestUnconfiguredDoneJudgeDoesNotRefreshLaunchers(t *testing.T) {
	s, f, _ := modelService(t)
	f.hello.Locale = "en"
	putLaunchers(t, s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "codex", Agent: "codex", API: "responses"}})
	ctx := i18n.With(context.Background(), i18n.En)
	todo, err := s.createTodo(ctx, "Check the result", "", "conv1", "")
	if err != nil {
		t.Fatal(err)
	}
	_, judgeErr := s.models().PurposeModel("inbox.judge").Complete(ctx, "", "reply", 16)
	if !ai.IsNotConfigured(judgeErr) {
		t.Fatalf("judge error: %v", judgeErr)
	}
	before := len(f.calls)
	s.applyTaskDone(ctx, todo, todo.CreatedAt, false, taskDoneCheck{}, judgeErr)
	for _, call := range f.calls[before:] {
		if call.Method == DeviceLaunchersList {
			t.Fatalf("done judge refreshed launchers on %s just to choose its reason", call.Device)
		}
	}
	if got := todoNow(s, todo.ID); got.Check == nil || got.Check.Reason != models.Mc(i18n.En, models.ModelNoAPIStatus) {
		t.Fatalf("task check: %+v", got.Check)
	}
}

// Runtime provenance (#12043 P1): only the verified built-in Antigravity companion (or shell/PATH/managed CLIs) is
// offered in provider_ids and admitted by apiConfig; external agy runtimes and other runtimes advertising agy or codex
// are excluded from provider_ids, apiConfig, and modelLauncherCompatible.
func TestAPIPurposeRuntimeProvenanceFiltering(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	byMachine := map[string][]proto.Launcher{
		"server": {
			{Name: "agy", Source: "agy", Agent: "agy", BuiltinCompanion: true},
			{Name: "ext-agy", Source: "agy", Agent: "agy", BuiltinCompanion: false},
			{Name: "paseo-agy", Source: "paseo", Agent: "agy"},
			{Name: "paseo-codex", Source: "paseo", Agent: "codex"},
			{Name: "codex", Source: "zshrc", Agent: "codex"},
		},
		"m2": {
			{Name: "mixed-agy", Source: "agy", Agent: "agy", BuiltinCompanion: true},
		},
	}
	f.devices = []Device{{ID: "server", Name: "server", Online: true}, {ID: "m2", Name: "m2", Online: true}}
	f.sessions["m2"] = nil
	f.hello.Assistant.Machines = []string{"server", "m2"}
	f.answerNode(DeviceLaunchersList, func(device string, _ json.RawMessage) (any, error) {
		return map[string]any{"launchers": byMachine[device]}, nil
	})

	p := purposeOf(t, s, "kb")
	for _, want := range []string{"launcher.agy", "launcher.codex"} {
		if !slices.Contains(p.ProviderIDs, want) {
			t.Fatalf("expected %s in provider_ids, got %v", want, p.ProviderIDs)
		}
	}
	for _, reject := range []string{"launcher.ext-agy", "launcher.paseo-agy", "launcher.paseo-codex", "launcher.mixed-agy"} {
		if slices.Contains(p.ProviderIDs, reject) {
			t.Fatalf("unsupported runtime provider %s offered in provider_ids: %v", reject, p.ProviderIDs)
		}
		if _, err := s.models().ApiConfig(ctx, ModelBinding{Provider: reject}); err == nil {
			t.Fatalf("apiConfig unexpectedly admitted %s", reject)
		}
		if r := modelRequest(s, http.MethodPatch, "kb", fmt.Sprintf(`{"revision":%d,"provider":%q}`, p.Revision, reject)); r.Code != http.StatusBadRequest {
			t.Fatalf("PATCH unexpectedly admitted %s: %d %s", reject, r.Code, r.Body.String())
		}
	}

	// Built-in Antigravity companion is accepted by apiConfig and PATCH.
	if c, err := s.models().ApiConfig(ctx, ModelBinding{Provider: "launcher.agy"}); err != nil || c.RunLauncher != "agy" {
		t.Fatalf("apiConfig for built-in agy companion: %+v %v", c, err)
	}
	if r := modelRequest(s, http.MethodPatch, "kb", fmt.Sprintf(`{"revision":%d,"provider":"launcher.agy"}`, p.Revision)); r.Code != http.StatusOK {
		t.Fatalf("PATCH built-in agy companion: %d %s", r.Code, r.Body.String())
	}

	// modelLauncherCompatible also rejects external agy and runtime-backed codex for API purposes while admitting
	// built-in companion agy and shell codex.
	apiPurpose, err := s.models().ModelPurposeDef(ctx, "kb")
	if err != nil {
		t.Fatal(err)
	}
	apiPurpose.MachineID = "server"
	for _, tc := range []struct {
		name string
		l    ConfiguredLauncher
		want bool
	}{
		{"builtin agy companion", ConfiguredLauncher{Launcher: proto.Launcher{Name: "agy", Source: "agy", Agent: "agy", BuiltinCompanion: true}}, true},
		{"external agy runtime", ConfiguredLauncher{Launcher: proto.Launcher{Name: "agy", Source: "agy", Agent: "agy", BuiltinCompanion: false}}, false},
		{"paseo agy runtime", ConfiguredLauncher{Launcher: proto.Launcher{Name: "paseo-agy", Source: "paseo", Agent: "agy"}}, false},
		{"paseo codex runtime", ConfiguredLauncher{Launcher: proto.Launcher{Name: "paseo-codex", Source: "paseo", Agent: "codex"}}, false},
		{"zshrc codex launcher", ConfiguredLauncher{Launcher: proto.Launcher{Name: "codex", Source: "zshrc", Agent: "codex"}}, true},
	} {
		if got := s.models().ModelLauncherCompatible(apiPurpose, tc.l, nil); got != tc.want {
			t.Errorf("modelLauncherCompatible(%s) = %v, want %v", tc.name, got, tc.want)
		}
	}

	// Multi-machine provenance: same launcher name backed by external runtime on "server" and built-in companion on "m2"
	// is excluded when the main chat machine is "server", and admitted only when the main chat machine is "m2".
	t.Run("multi-machine provenance", func(t *testing.T) {
		ms, mf, _ := modelService(t)
		multi := map[string][]proto.Launcher{
			"server": {{Name: "shared-agy", Source: "agy", Agent: "agy", BuiltinCompanion: false}},
			"m2":     {{Name: "shared-agy", Source: "agy", Agent: "agy", BuiltinCompanion: true}},
		}
		mf.devices = []Device{{ID: "server", Name: "server", Online: true}, {ID: "m2", Name: "m2", Online: true}}
		mf.sessions["m2"] = nil
		mf.hello.Assistant.Machines = []string{"server", "m2"}
		mf.answerNode(DeviceLaunchersList, func(device string, _ json.RawMessage) (any, error) {
			return map[string]any{"launchers": multi[device]}, nil
		})
		if p := purposeOf(t, ms, "kb"); slices.Contains(p.ProviderIDs, "launcher.shared-agy") {
			t.Fatalf("external runtime on main machine server should not be offered: %v", p.ProviderIDs)
		}
		if _, err := ms.models().ApiConfig(ctx, ModelBinding{Provider: "launcher.shared-agy"}); err == nil {
			t.Fatal("apiConfig admitted external runtime on main machine server")
		}
		mf.hello.Assistant.MachineID = "m2"
		ms.settingsChanged(ctx)
		if p := purposeOf(t, ms, "kb"); !slices.Contains(p.ProviderIDs, "launcher.shared-agy") {
			t.Fatalf("built-in companion on main machine m2 should be offered: %v", p.ProviderIDs)
		}
		if c, err := ms.models().ApiConfig(ctx, ModelBinding{Provider: "launcher.shared-agy"}); err != nil || c.RunLauncher != "shared-agy" || c.ViaMachine != "m2" {
			t.Fatalf("apiConfig for built-in companion on m2: %+v %v", c, err)
		}
	})
}

// Codex-only efforts (#12043 P2): saving and running minimal and ultra on an API purpose is allowed for Codex
// launchers (managed and shell), while remaining rejected for Claude, Antigravity, and direct HTTP API providers.
func TestAPIPurposeCodexEffortsValidationAndRun(t *testing.T) {
	s, _, _ := modelService(t)
	ctx := context.Background()
	devs := &runDevs{}
	s.devs = devs

	putLaunchers(t, s,
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "cx", Agent: "codex", API: "responses"}},
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "cx-msg-unkeyed", Agent: "codex"}},
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "cx-msg-explicit", Agent: "codex", API: "messages"}},
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "cx-msg-keyed", Agent: "codex", API: "messages", BaseURL: "https://api.example.com", Model: "m-1"}, KeySealed: "sealed"},
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "anti", Agent: "agy", API: "responses"}},
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "direct", Kind: "api", API: "responses", BaseURL: "https://api.example.com", Model: "m-1"}, KeySealed: "sealed"},
	)
	if err := s.store().PutSetting(ctx, models.LaunchersZshrcKey, map[string][]proto.Launcher{
		"server": {
			{Name: "codex", Source: "zshrc", Agent: "codex"},
			{Name: "agy", Source: "zshrc", Agent: "agy"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	// Both managed and shell Codex launchers accept and forward minimal and ultra.
	for _, launcher := range []string{"cx", "codex"} {
		for _, effort := range []string{"minimal", "ultra"} {
			cur := purposeOf(t, s, "kb")
			body := fmt.Sprintf(`{"revision":%d,"provider":"launcher.%s","model":"gpt-6.1-terra","effort":%q}`, cur.Revision, launcher, effort)
			if r := modelRequest(s, http.MethodPatch, "kb", body); r.Code != http.StatusOK {
				t.Fatalf("PATCH %s effort=%s: %d %s", launcher, effort, r.Code, r.Body.String())
			}
			before := len(devs.saw)
			text, err := s.models().PurposeModel("kb").Complete(ctx, "sys", "hello-"+effort, 64)
			if err != nil || text != "answer to hello-"+effort || len(devs.saw) != before+1 {
				t.Fatalf("Complete %s effort=%s: %q %v", launcher, effort, text, err)
			}
			got := devs.saw[len(devs.saw)-1]
			if got.Launcher != launcher || got.Effort != effort {
				t.Fatalf("model.run params for %s effort=%s: %+v", launcher, effort, got)
			}
		}
	}

	// Managed Messages-backed Codex launchers (both unkeyed and keyed), Claude, Antigravity (managed and shell), and
	// direct HTTP API providers reject minimal and ultra.
	for _, provider := range []string{"launcher.cx-msg-unkeyed", "launcher.cx-msg-explicit", "launcher.cx-msg-keyed", "launcher.claude", "launcher.anti", "launcher.agy", "launcher.direct"} {
		for _, effort := range []string{"minimal", "ultra"} {
			cur := purposeOf(t, s, "kb")
			body := fmt.Sprintf(`{"revision":%d,"provider":%q,"effort":%q}`, cur.Revision, provider, effort)
			if r := modelRequest(s, http.MethodPatch, "kb", body); r.Code != http.StatusBadRequest {
				t.Fatalf("PATCH %s effort=%s unexpectedly succeeded: %d %s", provider, effort, r.Code, r.Body.String())
			}
		}
	}

	// Regression test (#12043 review 5996865114 P1): an existing stored Claude or Antigravity configuration carrying
	// Codex-only effort (minimal or ultra) must NOT forward that effort to model.run; it omits Effort so the launcher
	// uses its own default rather than failing with "unknown effort level" on the node.
	for _, tc := range []struct {
		launcher string
		effort   string
	}{
		{"claude", "ultra"},
		{"claude", "minimal"},
		{"anti", "ultra"},
		{"agy", "minimal"},
	} {
		before := len(devs.saw)
		cfg := ai.Config{RunLauncher: tc.launcher, ViaMachine: "server", ReasoningEffort: tc.effort}
		if _, err := s.models().RunClient(cfg).Complete(ctx, "sys", "legacy-"+tc.launcher+"-"+tc.effort, 64); err != nil {
			t.Fatalf("runClient(%s, %s): %v", tc.launcher, tc.effort, err)
		}
		if len(devs.saw) != before+1 {
			t.Fatalf("expected 1 model.run call for %s, got %d", tc.launcher, len(devs.saw)-before)
		}
		if got := devs.saw[len(devs.saw)-1]; got.Effort != "" {
			t.Fatalf("model.run forwarded Codex-only effort %q to non-Codex launcher %q: %+v", tc.effort, tc.launcher, got)
		}
	}

	// ModelProvider exposes Source so Web/clients can distinguish Persona-managed empty-API Messages launchers from
	// shell/PATH launchers without inferring from HasKey (#12120 P2).
	providers := s.models().ModelProviders(ctx)
	checkSource := func(id, want string) {
		t.Helper()
		i := slices.IndexFunc(providers, func(p models.ModelProvider) bool { return p.ID == id })
		if i < 0 || providers[i].Source != want {
			t.Fatalf("provider %s source = %q (idx=%d), want %q", id, func() string {
				if i < 0 {
					return ""
				}
				return providers[i].Source
			}(), i, want)
		}
	}
	checkSource("launcher.cx-msg-unkeyed", "persona")
	checkSource("launcher.codex", "zshrc")

	// Machine-specific agent resolution (#12120 P2 comment 4647228894): when equally named shell launchers back
	// different agents on different machines, effort validation must follow the actual run machine (main chat machine),
	// not the cross-machine first-merged ModelProvider.Agent.
	t.Run("multi-machine same launcher name different agents", func(t *testing.T) {
		ms, mf, _ := modelService(t)
		mDevs := &runDevs{}
		ms.devs = mDevs
		byMachine := map[string][]proto.Launcher{
			"a-box": {
				{Name: "dual", Source: "zshrc", Agent: "claude"},
				{Name: "dual-rev", Source: "zshrc", Agent: "codex"},
			},
			"server": {
				{Name: "dual", Source: "zshrc", Agent: "codex"},
				{Name: "dual-rev", Source: "zshrc", Agent: "claude"},
			},
		}
		mf.devices = []Device{{ID: "a-box", Name: "a-box", Online: true}, {ID: "server", Name: "server", Online: true}}
		mf.sessions["a-box"] = nil
		mf.hello.Assistant.Machines = []string{"a-box", "server"}
		mf.hello.Assistant.MachineID = "server"
		mf.answerNode(DeviceLaunchersList, func(device string, _ json.RawMessage) (any, error) {
			return map[string]any{"launchers": byMachine[device]}, nil
		})

		// "dual" is Claude on earlier machine a-box, but Codex on main chat machine server -> minimal & ultra accepted.
		for _, effort := range []string{"minimal", "ultra"} {
			cur := purposeOf(t, ms, "kb")
			body := fmt.Sprintf(`{"revision":%d,"provider":"launcher.dual","effort":%q}`, cur.Revision, effort)
			if r := modelRequest(ms, http.MethodPatch, "kb", body); r.Code != http.StatusOK {
				t.Fatalf("PATCH dual (Codex on main machine server) effort=%s: %d %s", effort, r.Code, r.Body.String())
			}
		}
		// "dual-rev" is Codex on earlier machine a-box, but Claude on main chat machine server -> minimal & ultra rejected.
		for _, effort := range []string{"minimal", "ultra"} {
			cur := purposeOf(t, ms, "kb")
			body := fmt.Sprintf(`{"revision":%d,"provider":"launcher.dual-rev","effort":%q}`, cur.Revision, effort)
			if r := modelRequest(ms, http.MethodPatch, "kb", body); r.Code != http.StatusBadRequest {
				t.Fatalf("PATCH dual-rev (Claude on main machine server) effort=%s unexpectedly succeeded: %d %s", effort, r.Code, r.Body.String())
			}
		}
	})
}

func TestModelRunDisableThinkingAndOffEffortForAgy(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	devs := &runDevs{}
	s.devs = devs

	putLaunchers(t, s,
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{
			Name: "anti", Agent: "agy", API: "responses",
			Models: []proto.ProviderModel{
				{ID: "gemini-2.5-flash-lite", NoEffort: true},
				{ID: "gemini-pro-no-low", Efforts: []string{"medium", "high"}},
				{ID: "gemini-4-hydrogen", Efforts: []string{"low", "medium", "high"}},
			},
		}},
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "anti-high", Agent: "agy", API: "responses", Model: "gemini-4-hydrogen-high"}},
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "anti-low", Agent: "agy", API: "responses", Model: "gemini-4-hydrogen-low"}},
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "anti-orch", Agent: "agy", API: "responses", Model: "gemini-pro-orchestrator"}},
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "anti-override", Agent: "agy", API: "responses", Model: "gemini-4-hydrogen"}},
		models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "cx", Agent: "codex", API: "responses"}},
	)
	f.hello.Models.Launchers = map[string][]ConfiguredLauncher{
		"server": {
			{Launcher: proto.Launcher{Name: "cfg-agy-high", Agent: "agy", Model: "gemini-4-hydrogen-high"}, AgentType: "agy"},
			{Launcher: proto.Launcher{Name: "cfg-agy-orch", Agent: "agy", Model: "gemini-pro-orchestrator-neon"}, AgentType: "agy"},
			{Launcher: proto.Launcher{Name: "anti-override", Agent: "agy", Model: "gemini-4-hydrogen-high"}, AgentType: "agy"},
		},
	}
	s.models().CacheLauncherModelRows(ctx, "server", "agy", []proto.AgentModel{
		{ID: "gemini-catalog-no-low", Efforts: []string{"medium", "high"}},
		{ID: "gemini-catalog-orch", Orchestrator: &proto.OrchestratorSpec{DefaultPlanner: "gemini-4-neon-high"}},
		{ID: "gemini-catalog-ok", Efforts: []string{"low", "medium", "high"}},
	})
	f.answerNode(DeviceLaunchersList, func(device string, _ json.RawMessage) (any, error) {
		if device != "server" {
			return map[string]any{"launchers": []proto.Launcher{}}, nil
		}
		return map[string]any{"launchers": []proto.Launcher{
			{Name: "agy", Source: "agy", Agent: "agy", Model: "gemini-4-hydrogen-high", BuiltinCompanion: true},
			{Name: "custom-agy", Source: "zshrc", Agent: "agy"},
			{Name: "zshrc-agy-high", Source: "zshrc", Agent: "agy", Model: "gemini-4-hydrogen-high"},
			{Name: "zshrc-agy-orch", Source: "zshrc", Agent: "agy", Model: "gemini-pro-orchestrator"},
			{Name: "codex", Source: "zshrc", Agent: "codex"},
		}}, nil
	})
	if err := s.store().PutSetting(ctx, models.LaunchersZshrcKey, map[string][]proto.Launcher{
		"server": {
			{Name: "agy", Source: "agy", Agent: "agy", Model: "gemini-4-hydrogen-high", BuiltinCompanion: true},
			{Name: "custom-agy", Source: "zshrc", Agent: "agy"},
			{Name: "zshrc-agy-high", Source: "zshrc", Agent: "agy", Model: "gemini-4-hydrogen-high"},
			{Name: "zshrc-agy-orch", Source: "zshrc", Agent: "agy", Model: "gemini-pro-orchestrator"},
			{Name: "codex", Source: "zshrc", Agent: "codex"},
		},
	}); err != nil {
		t.Fatal(err)
	}

	cases := []struct {
		name            string
		cfg             ai.Config
		disableThinking bool
		wantEffort      string
		wantOptional    bool
	}{
		{
			name:            "builtin agy DisableThinking with empty effort maps to optional low (ignores runtime settings.json default)",
			cfg:             ai.Config{ViaMachine: "server", RunLauncher: "agy"},
			disableThinking: true,
			wantEffort:      "low",
			wantOptional:    true,
		},
		{
			name:            "builtin agy DisableThinking overrides inherited high effort",
			cfg:             ai.Config{ViaMachine: "server", RunLauncher: "agy", ReasoningEffort: "high"},
			disableThinking: true,
			wantEffort:      "low",
			wantOptional:    true,
		},
		{
			name:            "managed agy DisableThinking overrides inherited high effort",
			cfg:             ai.Config{ViaMachine: "server", RunLauncher: "anti", Model: "gemini-4-hydrogen", ReasoningEffort: "high"},
			disableThinking: true,
			wantEffort:      "low",
			wantOptional:    true,
		},
		{
			name:            "custom zshrc agy DisableThinking maps to optional low",
			cfg:             ai.Config{ViaMachine: "server", RunLauncher: "custom-agy"},
			disableThinking: true,
			wantEffort:      "low",
			wantOptional:    true,
		},
		{
			name:         "builtin agy effort off maps to optional low",
			cfg:          ai.Config{ViaMachine: "server", RunLauncher: "agy", ReasoningEffort: "off"},
			wantEffort:   "low",
			wantOptional: true,
		},
		{
			name:         "builtin agy effort OFF case-insensitive maps to optional low",
			cfg:          ai.Config{ViaMachine: "server", RunLauncher: "agy", ReasoningEffort: " OFF "},
			wantEffort:   "low",
			wantOptional: true,
		},
		{
			name:         "builtin agy effort none maps to optional low",
			cfg:          ai.Config{ViaMachine: "server", RunLauncher: "agy", ReasoningEffort: "none"},
			wantEffort:   "low",
			wantOptional: true,
		},
		{
			name:         "managed agy effort None case-insensitive maps to optional low",
			cfg:          ai.Config{ViaMachine: "server", RunLauncher: "anti", ReasoningEffort: "None"},
			wantEffort:   "low",
			wantOptional: true,
		},
		{
			name:       "builtin agy preserves explicit high effort (non-optional) when DisableThinking is false",
			cfg:        ai.Config{ViaMachine: "server", RunLauncher: "agy", Model: "gemini-4-hydrogen", ReasoningEffort: "high"},
			wantEffort: "high",
		},
		{
			name:       "builtin agy preserves explicit low effort (non-optional) when DisableThinking is false",
			cfg:        ai.Config{ViaMachine: "server", RunLauncher: "agy", Model: "gemini-4-hydrogen", ReasoningEffort: "low"},
			wantEffort: "low",
		},
		{
			name:       "builtin agy keeps empty effort when DisableThinking is false and effort is empty",
			cfg:        ai.Config{ViaMachine: "server", RunLauncher: "agy"},
			wantEffort: "",
		},
		{
			name:            "agy model with conflicting -high suffix omits effort on DisableThinking",
			cfg:             ai.Config{ViaMachine: "server", RunLauncher: "agy", Model: "gemini-4-hydrogen-high", ReasoningEffort: "high"},
			disableThinking: true,
			wantEffort:      "",
		},
		{
			name:            "agy model with conflicting -medium suffix omits effort on DisableThinking",
			cfg:             ai.Config{ViaMachine: "server", RunLauncher: "agy", Model: "gemini-4-hydrogen-medium"},
			disableThinking: true,
			wantEffort:      "",
		},
		{
			name:       "agy model with conflicting -xhigh suffix omits effort on off",
			cfg:        ai.Config{ViaMachine: "server", RunLauncher: "agy", Model: "gemini-4-hydrogen-xhigh", ReasoningEffort: "off"},
			wantEffort: "",
		},
		{
			name:       "agy model with conflicting -max[1m] suffix omits effort on none",
			cfg:        ai.Config{ViaMachine: "server", RunLauncher: "agy", Model: "gemini-4-hydrogen-max[1m]", ReasoningEffort: "none"},
			wantEffort: "",
		},
		{
			name:            "agy model with matching -low suffix maps to optional low without conflict",
			cfg:             ai.Config{ViaMachine: "server", RunLauncher: "agy", Model: "gemini-4-hydrogen-low"},
			disableThinking: true,
			wantEffort:      "low",
			wantOptional:    true,
		},
		{
			name:         "agy model with matching -low[1m] suffix maps to optional low on off",
			cfg:          ai.Config{ViaMachine: "server", RunLauncher: "agy", Model: "gemini-4-hydrogen-low[1m]", ReasoningEffort: "off"},
			wantEffort:   "low",
			wantOptional: true,
		},
		{
			name:            "managed agy catalog NoEffort model omits low on DisableThinking",
			cfg:             ai.Config{ViaMachine: "server", RunLauncher: "anti", Model: "gemini-2.5-flash-lite"},
			disableThinking: true,
			wantEffort:      "",
		},
		{
			name:       "managed agy catalog Efforts without low omits low on off",
			cfg:        ai.Config{ViaMachine: "server", RunLauncher: "anti", Model: "gemini-pro-no-low", ReasoningEffort: "off"},
			wantEffort: "",
		},
		{
			name:            "cached launcher catalog Efforts without low omits low on DisableThinking",
			cfg:             ai.Config{ViaMachine: "server", RunLauncher: "agy", Model: "gemini-catalog-no-low"},
			disableThinking: true,
			wantEffort:      "",
		},
		{
			name:            "cached launcher catalog Orchestrator spec omits low on DisableThinking",
			cfg:             ai.Config{ViaMachine: "server", RunLauncher: "agy", Model: "gemini-catalog-orch"},
			disableThinking: true,
			wantEffort:      "",
		},
		{
			name:            "cached launcher catalog with low allows optional low on DisableThinking",
			cfg:             ai.Config{ViaMachine: "server", RunLauncher: "agy", Model: "gemini-catalog-ok"},
			disableThinking: true,
			wantEffort:      "low",
			wantOptional:    true,
		},
		{
			name:            "managed agy with conflicting default model suffix omits effort when c.Model is empty",
			cfg:             ai.Config{ViaMachine: "server", RunLauncher: "anti-high"},
			disableThinking: true,
			wantEffort:      "",
		},
		{
			name:       "managed agy with conflicting default model suffix omits effort on off",
			cfg:        ai.Config{ViaMachine: "server", RunLauncher: "anti-high", ReasoningEffort: "off"},
			wantEffort: "",
		},
		{
			name:            "managed agy explicit unsuffixed model override allows optional low on DisableThinking",
			cfg:             ai.Config{ViaMachine: "server", RunLauncher: "anti-high", Model: "gemini-4-hydrogen"},
			disableThinking: true,
			wantEffort:      "low",
			wantOptional:    true,
		},
		{
			name:            "managed agy with matching -low default model maps to optional low on DisableThinking",
			cfg:             ai.Config{ViaMachine: "server", RunLauncher: "anti-low"},
			disableThinking: true,
			wantEffort:      "low",
			wantOptional:    true,
		},
		{
			name:            "configuredLauncher default -high model omits effort on DisableThinking",
			cfg:             ai.Config{ViaMachine: "server", RunLauncher: "cfg-agy-high"},
			disableThinking: true,
			wantEffort:      "",
		},
		{
			name:            "configuredLauncher default Orchestrator model omits effort on DisableThinking",
			cfg:             ai.Config{ViaMachine: "server", RunLauncher: "cfg-agy-orch"},
			disableThinking: true,
			wantEffort:      "",
		},
		{
			name:            "configuredLauncher default model takes precedence over storedLauncher",
			cfg:             ai.Config{ViaMachine: "server", RunLauncher: "anti-override"},
			disableThinking: true,
			wantEffort:      "",
		},
		{
			name:            "zshrc shell agy default -high model omits effort on DisableThinking",
			cfg:             ai.Config{ViaMachine: "server", RunLauncher: "zshrc-agy-high"},
			disableThinking: true,
			wantEffort:      "",
		},
		{
			name:            "zshrc shell agy default Orchestrator model omits effort on DisableThinking",
			cfg:             ai.Config{ViaMachine: "server", RunLauncher: "zshrc-agy-orch"},
			disableThinking: true,
			wantEffort:      "",
		},
		{
			name:            "agy orchestrator model omits effort on DisableThinking",
			cfg:             ai.Config{ViaMachine: "server", RunLauncher: "agy", Model: "gemini-pro-orchestrator"},
			disableThinking: true,
			wantEffort:      "",
		},
		{
			name:            "managed agy orchestrator default model omits effort on DisableThinking",
			cfg:             ai.Config{ViaMachine: "server", RunLauncher: "anti-orch"},
			disableThinking: true,
			wantEffort:      "",
		},
		{
			name:            "agy orchestrator planner/executor with empty model omits effort on DisableThinking",
			cfg:             ai.Config{ViaMachine: "server", RunLauncher: "agy", OrchestratorPlanner: "gemini-4-neon-xhigh"},
			disableThinking: true,
			wantEffort:      "",
		},
		{
			name:       "claude off stays empty",
			cfg:        ai.Config{ViaMachine: "server", RunLauncher: "claude", ReasoningEffort: "off"},
			wantEffort: "",
		},
		{
			name:            "claude DisableThinking with empty effort stays empty",
			cfg:             ai.Config{ViaMachine: "server", RunLauncher: "claude"},
			disableThinking: true,
			wantEffort:      "",
		},
		{
			name:       "claude explicit high stays high",
			cfg:        ai.Config{ViaMachine: "server", RunLauncher: "claude", ReasoningEffort: "high"},
			wantEffort: "high",
		},
		{
			name:       "codex off stays empty",
			cfg:        ai.Config{ViaMachine: "server", RunLauncher: "codex", ReasoningEffort: "off"},
			wantEffort: "",
		},
		{
			name:            "codex DisableThinking with empty effort stays empty",
			cfg:             ai.Config{ViaMachine: "server", RunLauncher: "codex"},
			disableThinking: true,
			wantEffort:      "",
		},
		{
			name:       "codex minimal stays minimal",
			cfg:        ai.Config{ViaMachine: "server", RunLauncher: "cx", ReasoningEffort: "minimal"},
			wantEffort: "minimal",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := len(devs.saw)
			_, err := s.models().RunClient(tc.cfg).Chat(ctx, ai.Request{
				Messages:        []ai.Message{{Role: ai.RoleUser, Content: "ping"}},
				DisableThinking: tc.disableThinking,
			})
			if err != nil {
				t.Fatalf("Chat failed: %v", err)
			}
			if len(devs.saw) != before+1 {
				t.Fatalf("expected 1 model.run call, got %d", len(devs.saw)-before)
			}
			got := devs.saw[len(devs.saw)-1]
			if got.Effort != tc.wantEffort || got.EffortOptional != tc.wantOptional {
				t.Fatalf("model.run Effort=%q Optional=%v, want Effort=%q Optional=%v (params=%+v)",
					got.Effort, got.EffortOptional, tc.wantEffort, tc.wantOptional, got)
			}
		})
	}

	// End-to-end purpose resolution: kb set to launcher.agy with effort=high;
	// kb.compress keeps "high" (non-optional), assistant.title (DisableThinking: true) overrides to optional "low",
	// and inbox.triage (default effort="off") maps to optional "low".
	t.Run("end-to-end purposes on launcher.agy", func(t *testing.T) {
		curKB := purposeOf(t, s, "kb")
		if r := modelRequest(s, http.MethodPatch, "kb", fmt.Sprintf(`{"revision":%d,"provider":"launcher.agy","effort":"high"}`, curKB.Revision)); r.Code != http.StatusOK {
			t.Fatalf("PATCH kb: %d %s", r.Code, r.Body.String())
		}
		before := len(devs.saw)
		if _, err := s.models().PurposeModel("kb.compress").Complete(ctx, "sys", "compress", 64); err != nil {
			t.Fatalf("kb.compress: %v", err)
		}
		if got := devs.saw[before]; got.Effort != "high" || got.EffortOptional {
			t.Fatalf("kb.compress Effort=%q Optional=%v, want high/false", got.Effort, got.EffortOptional)
		}

		before = len(devs.saw)
		if _, err := s.models().PurposeModel("assistant.title").Chat(ctx, ai.Request{
			Messages:        []ai.Message{{Role: ai.RoleUser, Content: "name this chat"}},
			DisableThinking: true,
		}); err != nil {
			t.Fatalf("assistant.title: %v", err)
		}
		if got := devs.saw[before]; got.Effort != "low" || !got.EffortOptional {
			t.Fatalf("assistant.title Effort=%q Optional=%v, want low/true", got.Effort, got.EffortOptional)
		}

		curTriage := purposeOf(t, s, "inbox.triage")
		if r := modelRequest(s, http.MethodPatch, "inbox.triage", fmt.Sprintf(`{"revision":%d,"provider":"launcher.agy"}`, curTriage.Revision)); r.Code != http.StatusOK {
			t.Fatalf("PATCH inbox.triage: %d %s", r.Code, r.Body.String())
		}
		before = len(devs.saw)
		if _, err := s.models().PurposeModel("inbox.judge").Complete(ctx, "", "judge", 32); err != nil {
			t.Fatalf("inbox.judge: %v", err)
		}
		if got := devs.saw[before]; got.Effort != "low" || !got.EffortOptional {
			t.Fatalf("inbox.judge Effort=%q Optional=%v, want low/true", got.Effort, got.EffortOptional)
		}
	})
}

type scriptedRunDevs struct {
	viaDevs
	answers []proto.ModelRunAnswer
	calls   int
}

func (d *scriptedRunDevs) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	if method != proto.MethodModelRun || id != "server" {
		return nil, fmt.Errorf("unexpected %s on %s", method, id)
	}
	idx := d.calls
	d.calls++
	if idx >= len(d.answers) {
		return nil, fmt.Errorf("unexpected extra model.run call #%d", idx+1)
	}
	return json.Marshal(d.answers[idx])
}

func TestModelRunPropagatesTruncatedRefusedEmptyAndCLIErrors(t *testing.T) {
	s, _, _ := modelService(t)
	ctx := context.Background()
	cfg := ai.Config{ViaMachine: "server", RunLauncher: "agy"}

	t.Run("truncated retries JSONRequest and succeeds on second attempt", func(t *testing.T) {
		devs := &scriptedRunDevs{
			answers: []proto.ModelRunAnswer{
				{Text: `{"ok":`, Model: "m-run", Truncated: true, Usage: ai.Usage{InputTokens: 10, OutputTokens: 5}},
				{Text: `{"ok":true}`, Model: "m-run", Usage: ai.Usage{InputTokens: 10, OutputTokens: 8}},
			},
		}
		s.devs = devs
		var out struct {
			OK bool `json:"ok"`
		}
		if err := s.models().RunClient(cfg).JSONRequest(ctx, ai.Request{Messages: []ai.Message{{Role: ai.RoleUser, Content: "hi"}}}, &out); err != nil {
			t.Fatalf("JSONRequest failed: %v", err)
		}
		if !out.OK || devs.calls != 2 {
			t.Fatalf("got out=%+v calls=%d, want ok=true calls=2", out, devs.calls)
		}
	})

	t.Run("repeated truncation returns ai.ErrTruncated", func(t *testing.T) {
		devs := &scriptedRunDevs{
			answers: []proto.ModelRunAnswer{
				{Text: `{"half":`, Model: "m-run", Truncated: true},
				{Text: `{"still_half":`, Model: "m-run", Truncated: true},
			},
		}
		s.devs = devs
		var out map[string]any
		err := s.models().RunClient(cfg).JSONRequest(ctx, ai.Request{Messages: []ai.Message{{Role: ai.RoleUser, Content: "hi"}}}, &out)
		if !errors.Is(err, ai.ErrTruncated) || devs.calls != 2 {
			t.Fatalf("got err=%v calls=%d, want ErrTruncated after 2 calls", err, devs.calls)
		}
	})

	t.Run("refused returns ai.RefusalError wrapping ai.ErrRefused without retrying", func(t *testing.T) {
		devs := &scriptedRunDevs{
			answers: []proto.ModelRunAnswer{
				{Text: "", Model: "m-run", Refused: true, Usage: ai.Usage{InputTokens: 9, OutputTokens: 1}},
			},
		}
		s.devs = devs
		var out map[string]any
		err := s.models().RunClient(cfg).JSONRequest(ctx, ai.Request{Messages: []ai.Message{{Role: ai.RoleUser, Content: "hi"}}}, &out)
		var ref *ai.RefusalError
		if !errors.Is(err, ai.ErrRefused) || !errors.As(err, &ref) || ref.StopReason != "refusal" || devs.calls != 1 {
			t.Fatalf("got err=%v calls=%d, want RefusalError(refusal) after 1 call", err, devs.calls)
		}
	})

	t.Run("empty non-truncated answer fails instead of returning ok", func(t *testing.T) {
		devs := &scriptedRunDevs{
			answers: []proto.ModelRunAnswer{
				{Text: "   \n\t ", Model: "m-run"},
			},
		}
		s.devs = devs
		_, err := s.models().RunClient(cfg).Chat(ctx, ai.Request{Messages: []ai.Message{{Role: ai.RoleUser, Content: "hi"}}})
		if err == nil || !strings.Contains(err.Error(), "empty answer") {
			t.Fatalf("got err=%v, want empty answer error", err)
		}
	})

	t.Run("broadened CLI errors fail cleanly", func(t *testing.T) {
		for _, line := range []string{
			"API error: The stream was interrupted",
			"Agent execution terminated due to error",
			"⚠ INTERNAL: Service overloaded\nPlease retry",
			"⚠ RESOURCE_EXHAUSTED: Individual quota reached.\nResets in 12h.",
		} {
			devs := &scriptedRunDevs{
				answers: []proto.ModelRunAnswer{{Text: line, Model: "m-run"}},
			}
			s.devs = devs
			_, err := s.models().RunClient(cfg).Chat(ctx, ai.Request{Messages: []ai.Message{{Role: ai.RoleUser, Content: "hi"}}})
			if err == nil {
				t.Fatalf("expected error for CLI output %q, got nil", line)
			}
		}
	})
}

// End-to-end through modelRun + modelRunErr: consecutive CodeModelRunTimeout RPC errors trip the shared ai.NewRun
// gate, expose the pause via ai.Held, and put off subsequent calls with ai.IsPaused without making another node RPC.
func TestModelRunTimeoutTripsSharedRunGate(t *testing.T) {
	ai.SetBusyPauseForTest(t, time.Hour)
	s, _, _ := modelService(t)
	devs := &runDevs{viaDevs: viaDevs{err: &rpc.Error{Code: proto.CodeModelRunTimeout, Message: "timed out"}}}
	s.devs = devs

	model := fmt.Sprintf("m-gate-timeout-e2e-%d", time.Now().UnixNano())
	if r := modelRequest(s, "PATCH", "kb", fmt.Sprintf(`{"revision":0,"provider":"launcher.claude","model":%q}`, model)); r.Code != 200 {
		t.Fatalf("pick claude: %d %s", r.Code, r.Body.String())
	}
	cfg := ai.Config{ViaMachine: "server", RunLauncher: "claude", Model: model}
	ctx := context.Background()

	// First timeout preserves DeadlineExceeded and leaves the gate open.
	if _, err := s.models().PurposeModel("kb.compress").Complete(ctx, "", "first", 16); !errors.Is(err, context.DeadlineExceeded) || ai.IsPaused(err) {
		t.Fatalf("first timeout = %v; want DeadlineExceeded without pause", err)
	}
	if p := ai.Held(cfg); p != nil {
		t.Fatalf("Held after single timeout = %+v; want nil", p)
	}

	// Second consecutive timeout trips the shared run gate.
	if _, err := s.models().PurposeModel("kb.topics").Complete(ctx, "", "second", 16); !ai.IsPaused(err) {
		t.Fatalf("second timeout = %v; want PausedError", err)
	}
	if p := ai.Held(cfg); p == nil || p.Reason != ai.ReasonBusy {
		t.Fatalf("Held after 2nd timeout = %+v; want ReasonBusy", p)
	}

	// Third call is put off by the gate without making another node RPC.
	if _, err := s.models().PurposeModel("kb.compress").Complete(ctx, "", "third", 16); !ai.IsPaused(err) {
		t.Fatalf("third call while held = %v; want PausedError", err)
	}
	if got := len(devs.saw); got != 2 {
		t.Fatalf("node RPC count = %d; want 2 (third call put off by gate)", got)
	}
}
