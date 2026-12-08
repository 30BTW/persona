//go:build !assistant_shard || assistant_models

package assistant

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// Exercise the actual extension conversation route and the node's launch parameters, not only resolution.
func TestLarkAgentModelOverrideAndReset(t *testing.T) {
	s, f, st := modelService(t)
	ctx := context.Background()
	inherited := ModelBinding{Provider: "launcher.claude", Model: "conversation-default", Effort: "medium"}
	setModel(t, s, "assistant", inherited)
	agentsBinding := ModelBinding{Provider: "launcher.claude", Model: "agents-default", Effort: "high"}
	setModel(t, s, "agent.new", agentsBinding)
	legacy := models.ModelRecord{Revision: 42, Binding: ModelBinding{Provider: "launcher.retired", Model: "retired", Effort: "low"}}
	if err := st.PutSetting(ctx, models.ModelKey(models.PurposeLarkAgent), legacy); err != nil {
		t.Fatal(err)
	}
	putLaunchers(t, s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "lark-custom", Model: "provider-default"}})

	assertState := func(want ModelBinding, revision int64, overridden bool) {
		t.Helper()
		p := purposeOf(t, s, models.PurposeLarkAgent)
		if p.Effective != want || p.Revision != revision || p.CategoryID != "assistant" || p.Parent != "assistant" ||
			!slices.Equal(p.Fields, []string{"provider", "model", "effort", "permission_mode"}) {
			t.Fatalf("purpose: %+v; want binding %+v at revision %d", p, want, revision)
		}
		if overridden {
			if p.Override != want || p.InheritedFrom != "" {
				t.Fatalf("independent binding not exposed: %+v", p)
			}
		} else if p.Override != (ModelBinding{}) || p.InheritedFrom == "" {
			t.Fatalf("inheritance not exposed: %+v", p)
		}
		w := request(s, http.MethodPost, "/api/v1/assistant/conversations", `{"purpose":"lark.agent","prompt":"Model configuration test only"}`)
		if w.Code != http.StatusOK {
			t.Fatalf("conversation: %d %s", w.Code, w.Body.String())
		}
		var out struct {
			Session proto.Session `json:"session"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		if out.Session.Launcher != want.Provider[len("launcher."):] {
			t.Fatalf("session launcher: %s", out.Session.Launcher)
		}
		f.mu.Lock()
		send := f.sends[len(f.sends)-1]
		f.mu.Unlock()
		if send["launcher"] != want.Provider[len("launcher."):] || send["model"] != want.Model || send["effort"] != want.Effort || send["model_fingerprint"] == "" {
			t.Fatalf("node startup: %+v; want %+v", send, want)
		}
		t.Logf("node startup launcher=%s model=%s effort=%s revision=%d", send["launcher"], send["model"], send["effort"], revision)
		var untouched models.ModelRecord
		if _, err := st.Setting(ctx, models.ModelKey(models.PurposeLarkAgent), &untouched); err != nil || !reflect.DeepEqual(untouched, legacy) {
			t.Fatalf("dormant record changed: %+v %v", untouched, err)
		}
		if b, err := s.models().ResolveModel(ctx, "inbox.agent"); err != nil || b != agentsBinding {
			t.Fatalf("the Agents twin no longer follows Agents: %+v %v", b, err)
		}
	}

	t.Run("no override ignores dormant record", func(t *testing.T) { assertState(inherited, 0, false) })
	custom := ModelBinding{Provider: "launcher.lark-custom", Model: "lark-selected", Effort: "high"}
	w := modelRequest(s, http.MethodPut, models.PurposeLarkAgent, `{"revision":0,"provider":"launcher.lark-custom","model":"lark-selected","effort":"high"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	t.Run("explicit override reaches node", func(t *testing.T) { assertState(custom, 1, true) })
	// A sparse update keeps the provider and model; both verbs share optimistic locking.
	w = modelRequest(s, http.MethodPatch, models.PurposeLarkAgent, `{"revision":1,"effort":"xhigh"}`)
	if w.Code != http.StatusOK {
		t.Fatalf("sparse update: %d %s", w.Code, w.Body.String())
	}
	custom.Effort = "xhigh"
	assertState(custom, 2, true)
	for _, method := range []string{http.MethodPut, http.MethodPatch} {
		w = modelRequest(s, method, models.PurposeLarkAgent, `{"revision":0,"model":"stale"}`)
		if w.Code != http.StatusConflict {
			t.Fatalf("%s stale write: %d %s", method, w.Code, w.Body.String())
		}
	}
	w = modelRequest(s, http.MethodPut, models.PurposeLarkAgent, `{"revision":2,"provider":null,"model":null,"effort":null}`)
	if w.Code != http.StatusOK {
		t.Fatalf("reset: %d %s", w.Code, w.Body.String())
	}
	t.Run("reset follows conversation defaults again", func(t *testing.T) { assertState(inherited, 3, false) })
	inherited.Model = "conversation-changed"
	setModel(t, s, "assistant", inherited)
	assertState(inherited, 3, false)
	// The saved override survives a manager restart, without restoring the retired namespace.
	s2 := newServiceOn(t, f, st)
	p := purposeOf(t, s2, models.PurposeLarkAgent)
	if p.Revision != 3 || p.Override != (ModelBinding{}) || p.Effective != inherited {
		t.Fatalf("restart: %+v", p)
	}
}

func TestLarkAgentModelValidationAndProviderUse(t *testing.T) {
	s, _, _ := modelService(t)
	putLaunchers(t, s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "lark-custom"}})
	for _, body := range []string{
		`{"provider":"launcher.lark-custom"}`,
		`{"revision":0,"provider":"launcher.missing"}`,
		`{"revision":0,"effort":"unsupported"}`,
		`{"revision":0,"effort":"off"}`,
		`{"revision":0,"effort":"none"}`,
	} {
		if w := modelRequest(s, http.MethodPut, models.PurposeLarkAgent, body); w.Code != http.StatusBadRequest {
			t.Fatalf("invalid %s: %d %s", body, w.Code, w.Body.String())
		}
	}
	putLaunchers(t, s, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "lark-custom"}}, models.StoredLauncher{ManagedLauncher: proto.ManagedLauncher{Name: "codex-custom"}})
	if w := modelRequest(s, http.MethodPut, models.PurposeLarkAgent, `{"revision":0,"provider":"launcher.codex-custom","model":"selected","effort":"high"}`); w.Code != http.StatusOK {
		t.Fatalf("Codex effort rejected: %d %s", w.Code, w.Body.String())
	}
	if w := modelRequest(s, http.MethodPut, models.PurposeLarkAgent, `{"revision":1,"provider":"launcher.lark-custom","model":"selected"}`); w.Code != http.StatusOK {
		t.Fatalf("save: %d %s", w.Code, w.Body.String())
	}
	uses, err := s.models().ProviderModelUses(context.Background(), "launcher.lark-custom")
	if err != nil || len(uses) != 1 {
		t.Fatalf("override provider not protected: %v %v", uses, err)
	}
	if w := request(s, http.MethodDelete, "/api/v1/launchers/lark-custom", ""); w.Code == http.StatusOK {
		t.Fatalf("provider in use deleted: %s", w.Body.String())
	}
	for _, id := range []string{"inbox.judge", "translate", "schedule"} {
		p := purposeOf(t, s, id)
		w := modelRequest(s, http.MethodPut, id, fmt.Sprintf(`{"revision":%d,"model":"other"}`, p.Revision))
		if w.Code != http.StatusBadRequest {
			t.Fatalf("%s became writable: %d %s", id, w.Code, w.Body.String())
		}
	}
}

func TestLarkAgentModelConfigCompatibilityAndInheritance(t *testing.T) {
	s, f, _ := modelService(t)
	ctx := context.Background()
	l := s.models().RequestCtxLang(ctx)
	f.mu.Lock()
	f.hello.Models.AI.API = "messages"
	f.hello.Models.AI.BaseURL = "https://api.example.invalid"
	f.hello.Models.AI.Model = "legacy-model"
	f.zshrc = map[string][]proto.Launcher{
		"server": {
			{Name: "claude", Source: "zshrc", Agent: "claude"},
			{Name: "codex", Source: "zshrc", Agent: "codex"},
			{Name: "traex", Source: "zshrc", Agent: "traex"},
			{Name: "pi", Source: "zshrc", Agent: "pi"},
			{Name: "cursor", Source: "zshrc", Agent: "cursor"},
			{Name: "omp", Source: "zshrc", Agent: "omp"},
			{Name: "codex-app", Source: proto.SourceCodexApp, Agent: "codex"},
			{Name: "claude-desktop", Source: proto.SourceClaudeDesktop, Agent: "claude"},
			{Name: "agy-shell", Source: "zshrc", Agent: "agy", DisplayName: "Plain AGY"},
			{Name: "agy", Source: "agy", Agent: "agy", DisplayName: "Antigravity", Assistant: true},
		},
	}
	f.mu.Unlock()
	putLaunchers(t, s, apiProvider(t, s, "msgs", "messages"), apiProvider(t, s, "resp", "responses"))

	p := purposeOf(t, s, models.PurposeLarkAgent)
	for _, want := range []string{"launcher.claude", "launcher.codex", "launcher.msgs", "launcher.agy"} {
		if !slices.Contains(p.ProviderIDs, want) {
			t.Fatalf("lark.agent missing compatible provider %s: %v", want, p.ProviderIDs)
		}
	}
	for _, forbid := range []string{"launcher.traex", "launcher.pi", "launcher.cursor", "launcher.omp", "launcher.codex-app", "launcher.claude-desktop", "launcher.agy-shell", "launcher.resp", "legacy.ai"} {
		if slices.Contains(p.ProviderIDs, forbid) {
			t.Fatalf("lark.agent offered incompatible provider %s: %v", forbid, p.ProviderIDs)
		}
	}

	wantErr := i18n.T(l, "assistant-models.err_lark_agent_launcher")
	// Direct saves without a model must reject traex, pi, cursor, plain agy, omp, and non-Messages APIs.
	for _, bad := range []string{"launcher.traex", "launcher.pi", "launcher.cursor", "launcher.omp", "launcher.agy-shell", "launcher.resp", "legacy.ai"} {
		w := modelRequest(s, http.MethodPatch, models.PurposeLarkAgent, fmt.Sprintf(`{"revision":0,"provider":%q}`, bad))
		if w.Code != http.StatusBadRequest || errorOf(t, w.Body.Bytes()) != wantErr {
			t.Fatalf("save %s on lark.agent = %d %s; want 400 %q", bad, w.Code, w.Body.String(), wantErr)
		}
	}

	// Online modelCheck must also reject a wrapper whose probed agent is traex.
	f.mu.Lock()
	f.zshrc["server"] = append(f.zshrc["server"], proto.Launcher{Name: "mystery-wrap", Source: "zshrc"})
	f.mu.Unlock()
	s.models().InvalidateLauncherListCache("server")
	s.models().ZshrcLaunchers(ctx, true)
	f.answerNode(assistantwire.DeviceLaunchersModelCheck, func(string, json.RawMessage) (any, error) {
		return map[string]any{"agent": "traex"}, nil
	})
	if w := modelRequest(s, http.MethodPatch, models.PurposeLarkAgent, `{"revision":0,"provider":"launcher.mystery-wrap","model":"m1"}`); w.Code != http.StatusBadRequest || errorOf(t, w.Body.Bytes()) != wantErr {
		t.Fatalf("modelCheck traex on lark.agent = %d %s; want 400 %q", w.Code, w.Body.String(), wantErr)
	}
	f.answerNode(assistantwire.DeviceLaunchersModelCheck, nil)

	// Inheriting traex or pi from the conversation defaults surfaces clear incompatibility status (never "未验证").
	for _, tc := range []struct {
		provider string
		label    string
	}{
		{"launcher.traex", "traex"},
		{"launcher.pi", "pi"},
	} {
		setModel(t, s, "assistant", ModelBinding{Provider: tc.provider})
		got := purposeOf(t, s, models.PurposeLarkAgent)
		wantStatus := models.Mc(l, "status_lark_agent_incompatible", i18n.Args{"launcher": tc.label})
		if got.Effective.Provider != tc.provider || got.Status != wantStatus || got.Status == models.ModelUnverified || !got.ProviderIncompatible {
			t.Fatalf("inherited %s on lark.agent: effective=%+v status=%q incompatible=%v, want %q / true", tc.provider, got.Effective, got.Status, got.ProviderIncompatible, wantStatus)
		}
	}
	// Companion agy (Assistant=true) is compatible with lark.agent and clears the status.
	setModel(t, s, "assistant", ModelBinding{Provider: "launcher.agy"})
	if got := purposeOf(t, s, models.PurposeLarkAgent); got.Status != models.ModelUnverified || got.ProviderIncompatible {
		t.Fatalf("lark.agent inheriting companion agy status = %q incompatible=%v, want %q / false", got.Status, got.ProviderIncompatible, models.ModelUnverified)
	}
}
