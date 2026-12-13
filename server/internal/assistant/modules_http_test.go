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
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistant/kernel"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
)

func switchTestModule(t *testing.T, s *Service, id string, on bool) {
	t.Helper()
	state := assistantwire.ModuleSwitchStateDisabled
	if on {
		state = assistantwire.ModuleSwitchStateEnabled
	}
	body := fmt.Sprintf(`{"module":%q,"state":%q}`, id, state)
	r := httptest.NewRequestWithContext(t.Context(), http.MethodPut, assistantwire.ModulesPath, strings.NewReader(body))
	r.Header.Set(assistantwire.ManagerHeader, s.managerIdentity())
	r.Header.Set(RoleHeader, roleFull)
	w := httptest.NewRecorder()
	s.ServeHTTP(w, r)
	if w.Code != http.StatusOK || slices.Contains(s.moduleFeatures(), "module."+id) != on {
		t.Fatalf("switch %s to %s: %d %s, features %v", id, state, w.Code, w.Body, s.moduleFeatures())
	}
}

func TestModuleSwitchHTTP(t *testing.T) {
	const defaultOn = "default-on-test"
	const manager = "labs-test"
	mods := []modapi.Module{
		testSlotModule{info: moduleTestInfo(defaultOn)},
		testSlotModule{info: modapi.Info{ID: taskWorkspaceID, API: modapi.API, Origin: modapi.OriginBuiltin, Default: modapi.DefaultOff}},
	}
	st := &memStore{}
	newService := func() *Service {
		return New(Options{ID: manager, Hub: newFakeHub(), Store: func() Store { return st }, Logf: testLogf(t),
			Modules: mods, ModulesOff: readModuleSwitchFor(t.Context(), st, mods, t.Logf)})
	}
	s := newService()
	request := func(method, path, selector, role, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.Header.Set(assistantwire.ManagerHeader, selector)
		r.Header.Set(RoleHeader, role)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	view := func(method, body string) assistantwire.ModuleSwitchView {
		t.Helper()
		w := request(method, assistantwire.ModulesPath, manager, roleFull, body)
		var v assistantwire.ModuleSwitchView
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &v) != nil {
			t.Fatalf("%s modules = %d %s", method, w.Code, w.Body)
		}
		return v
	}
	if v := view(http.MethodGet, ""); v.Enabled == nil || v.Disabled == nil || v.RestartRequired ||
		!slices.Contains(v.OptIn, taskWorkspaceID) || !slices.Equal(v.Loaded, []string{defaultOn}) {
		t.Fatalf("clean view = %+v", v)
	}
	const enable = `{"module":"task-workspace","state":"enabled"}`
	for _, tc := range []struct {
		method, path, selector, role, body string
		status                             int
	}{
		{http.MethodGet, assistantwire.ModulesPath, manager, roleExtension, "", http.StatusForbidden},
		{http.MethodPut, assistantwire.ModulesPath, manager, roleExtension, enable, http.StatusForbidden},
		{http.MethodPut, assistantwire.ModulesPath, "", roleFull, enable, http.StatusBadRequest},
		{http.MethodPut, assistantwire.ModulesPath, "elsewhere", roleFull, enable, http.StatusForbidden},
		{http.MethodPut, assistantwire.ModulesPath + "?manager=elsewhere", manager, roleFull, enable, http.StatusBadRequest},
		{http.MethodPut, assistantwire.ModulesPath, manager, roleFull, `{"module":"task-workspace"}`, http.StatusBadRequest},
		{http.MethodPut, assistantwire.ModulesPath, manager, roleFull, `{"module":"task-workspace","state":"unknown"}`, http.StatusBadRequest},
		{http.MethodPut, assistantwire.ModulesPath, manager, roleFull, `{"module":"task-workspace","state":true}`, http.StatusBadRequest},
		{http.MethodPut, assistantwire.ModulesPath, manager, roleFull, `{"module":"task-workspace","enabled":true}`, http.StatusBadRequest},
		{http.MethodPut, assistantwire.ModulesPath, manager, roleFull, `{"module":"unknown","state":"enabled"}`, http.StatusBadRequest},
	} {
		if w := request(tc.method, tc.path, tc.selector, tc.role, tc.body); w.Code != tc.status {
			t.Errorf("%s %s (%q, %q, %q) = %d %s, want %d",
				tc.method, tc.path, tc.selector, tc.role, tc.body, w.Code, w.Body, tc.status)
		}
	}
	if saved, err := s.moduleChanges.JSON(t.Context(), st); err != nil || saved != `{"disabled":[]}` {
		t.Fatalf("refused requests changed the settings tool's view: %s, %v", saved, err)
	}
	change, err := s.setModuleSwitch(t.Context(), json.RawMessage(`{"disabled":["default-on-test"]}`))
	mustDo(t, err)
	if v := view(http.MethodPut, enable); !slices.Equal(v.Enabled, []string{taskWorkspaceID}) || !v.RestartRequired || slices.Contains(v.Loaded, taskWorkspaceID) {
		t.Fatalf("saving the module while the Task Kernel defaults on = %+v", v)
	}
	if _, err := change.apply(t.Context()); !errors.Is(err, approvalops.ErrStale) {
		t.Fatalf("applying an earlier replacement after PUT returned %v, want stale approval", err)
	}
	s = newService()
	if v := view(http.MethodGet, ""); v.RestartRequired || !slices.Contains(v.Loaded, taskWorkspaceID) {
		t.Fatalf("loaded after restart = %+v", v)
	}
	mustDo(t, st.PutSetting(t.Context(), settingsKey, map[string]bool{"tasks_kernel": false}))
	if v := view(http.MethodGet, ""); v.RestartRequired || !slices.Contains(v.Loaded, taskWorkspaceID) {
		t.Fatalf("loaded module with a saved Tasks Kernel opt-out = %+v", v)
	}
	const disableDefault = `{"module":"default-on-test","state":"disabled"}`
	for range 2 {
		if v := view(http.MethodPut, disableDefault); !v.RestartRequired || !slices.Equal(v.Disabled, []string{defaultOn}) ||
			!slices.Equal(v.Enabled, []string{taskWorkspaceID}) {
			t.Fatalf("pending disabled default-on module = %+v", v)
		}
	}
	if v := view(http.MethodPut, `{"module":"default-on-test","state":"enabled"}`); v.RestartRequired || len(v.Disabled) != 0 ||
		!slices.Equal(v.Enabled, []string{taskWorkspaceID}) {
		t.Fatalf("re-enabled default-on module = %+v", v)
	}
	if v := view(http.MethodPut, `{"module":"task-workspace","state":"disabled"}`); !v.RestartRequired || len(v.Enabled) != 0 ||
		!slices.Equal(v.Disabled, []string{taskWorkspaceID}) {
		t.Fatalf("pending disabled opt-in module = %+v", v)
	}
	if v := view(http.MethodPut, enable); v.RestartRequired || len(v.Disabled) != 0 ||
		!slices.Equal(v.Enabled, []string{taskWorkspaceID}) {
		t.Fatalf("re-enabled opt-in module = %+v", v)
	}
}

func TestSecondOpinionHotSwitchKeepsInFlightReview(t *testing.T) {
	const id, manager = "second-opinion", "review-manager"
	builtins := kernel.Builtin()
	i := slices.IndexFunc(builtins, func(m modapi.Module) bool { return m.Info().ID == id })
	if i < 0 {
		t.Skip("second opinion is outside this build")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	started, finish := make(chan struct{}), make(chan struct{})
	allowReply := sync.OnceFunc(func() { close(finish) })
	model := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case started <- struct{}{}:
		case <-r.Context().Done():
			return
		}
		<-finish
		w.Header().Set("Content-Type", "application/json")
		const reply = `{"outcome":"no_blocking_found","summary":"Clean","findings":[],"uncovered_scope":["runtime"]}`
		_, _ = fmt.Fprintf(w, `{"model":"reviewer","stop_reason":"end_turn","content":[{"type":"text","text":%q}]}`, reply)
	}))
	defer model.Close()
	defer allowReply()

	f := newFakeHub().withMachine()
	f.hello.Locale = "en"
	f.hello.Models.AI = ai.Config{API: "messages", APIKey: "fixture", BaseURL: model.URL, Model: "reviewer"}
	st := &planMemStore{memStore: &memStore{}, plans: make(map[string]db.TaskPlanRow)}
	mustDo(t, st.PutSetting(ctx, settingsKey, Settings{MachineID: "server"}))
	mustDo(t, st.PutSetting(ctx, models.ModelKey(models.PurposeReviewPlan), models.ModelRecord{
		Binding: assistantwire.ModelBinding{Provider: "legacy.ai", Model: "reviewer"},
	}))
	s := New(Options{ID: manager, Hub: f, Store: func() Store { return st }, Logf: testLogf(t),
		Modules: []modapi.Module{builtins[i]}})
	mustDo(t, s.savePlan(ctx, &TaskPlan{ID: "plan-hot", Tasks: []PlanTask{{Title: "Review the rollout", Prompt: "Read the rollout plan"}}}))

	request := func(method, path, role, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(ctx, method, path, strings.NewReader(body))
		r.Header.Set(assistantwire.ManagerHeader, manager)
		r.Header.Set(RoleHeader, role)
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		return w
	}
	checkView := func(method, body string, on bool) {
		t.Helper()
		w := request(method, assistantwire.ModulesPath, roleFull, body)
		var v assistantwire.ModuleSwitchView
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &v) != nil ||
			v.RestartRequired || slices.Contains(v.Loaded, id) != on ||
			slices.Contains(s.moduleFeatures(), "module."+id) != on {
			t.Fatalf("%s switch view = %d %s, features = %v", method, w.Code, w.Body, s.moduleFeatures())
		}
	}
	discover := func(since string) map[string]any {
		return s.sessionMCPToolsSince(ctx, "server", "main", true, false, since)
	}
	checkTools := func(out map[string]any, on bool) string {
		t.Helper()
		tools, revision := discoveryTools(t, out)
		if slices.ContainsFunc(tools, func(t proto.Tool) bool { return t.Name == modapi.SecondOpinionToolName }) != on {
			t.Fatalf("second opinion listed, want %v", on)
		}
		return revision
	}
	const policy = assistantwire.SecondOpinionPath + "/policy"
	const review = assistantwire.SecondOpinionPath + "/review"
	const status = assistantwire.SecondOpinionPath + "/status"
	const args = `{"kind":"plan","plan_id":"plan-hot"}`
	if w := request("DELETE", status, roleFull, ""); w.Code != http.StatusMethodNotAllowed || w.Header().Get("Allow") != "GET, HEAD" {
		t.Fatalf("DELETE status = %d, Allow %q", w.Code, w.Header().Get("Allow"))
	}
	if w := request("POST", review, roleExtension, args); w.Code != http.StatusForbidden {
		t.Fatalf("extension review = %d %s", w.Code, w.Body)
	}
	if w := request("PUT", policy, roleFull, `{"daily_limit":1}`); w.Code != http.StatusOK {
		t.Fatalf("policy = %d %s", w.Code, w.Body)
	}
	initialRevision := checkTools(discover(""), true)

	original := make(chan *httptest.ResponseRecorder, 1)
	go func() { original <- request("POST", review, roleFull, args) }()
	select {
	case <-started:
	case w := <-original:
		t.Fatalf("review exited before reaching model: %d %s", w.Code, w.Body)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	events := make(chan string, 2)
	previousEvent := mcpToolsWatchEvent
	mcpToolsWatchEvent = func(event string) { events <- event }
	watch, watched := make(chan map[string]any, 1), make(chan struct{})
	go func() {
		defer close(watched)
		watch <- discover(initialRevision)
	}()
	defer func() { cancel(); <-watched; mcpToolsWatchEvent = previousEvent }()
	requireWatchEvent(t, events, "wait")
	checkView("PUT", `{"module":"second-opinion","state":"disabled"}`, false)
	checkView("GET", "", false)
	disabledRevision := checkTools(<-watch, false)
	if w := request("POST", review, roleFull, args); w.Code != http.StatusNotFound {
		t.Fatalf("disabled review = %d %s", w.Code, w.Body)
	}
	call := func() proto.ToolResult {
		return s.mcpCall(ctx, "server", "main", modapi.SecondOpinionToolName, json.RawMessage(args), true)
	}
	if result := call(); !result.IsError || !strings.Contains(result.Content[0].Text, "unknown tool") {
		t.Fatalf("disabled MCP call = %+v", result)
	}
	checkView("PUT", `{"module":"second-opinion","state":"enabled"}`, true)
	checkTools(discover(disabledRevision), true)
	if w := request("POST", review, roleFull, args); w.Code != http.StatusTooManyRequests {
		t.Fatalf("re-enabled review lost the in-flight reservation: %d %s", w.Code, w.Body)
	}
	allowReply()
	if w := <-original; w.Code != http.StatusOK {
		t.Fatalf("original review = %d %s", w.Code, w.Body)
	}
	if result := call(); result.IsError || !strings.Contains(result.Content[0].Text, `"cached":true`) {
		t.Fatalf("re-enabled MCP call = %+v", result)
	}
	change, err := s.setModuleSwitch(ctx, json.RawMessage(`{"disabled":["second-opinion"]}`))
	mustDo(t, err)
	receipt, err := change.apply(ctx)
	mustDo(t, err)
	if strings.Contains(receipt, "next manager start") {
		t.Fatalf("approved hot change reported a restart: %s", receipt)
	}
	checkView("GET", "", false)
}
