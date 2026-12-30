package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
	"github.com/nwverse/persona/server/internal/assistant/settings/savedtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type permissionSettingsHub struct {
	*batchTestHub
	sends atomic.Int64
}

func newPermissionSettingsHub() *permissionSettingsHub {
	return &permissionSettingsHub{batchTestHub: newBatchTestHub("en", false, assistant.Device{ID: "server", Online: true})}
}

func (h *permissionSettingsHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistantwire.DeviceSessionSend || call.Method == assistantwire.DeviceSessionStart {
		h.sends.Add(1)
	}
	return h.batchTestHub.DeviceCall(ctx, call)
}

func newPermissionManager(t *testing.T, hub *permissionSettingsHub, st *platformtest.MemStore, id string) *assistant.Service {
	t.Helper()
	s := assistant.New(assistant.Options{
		ID: id, Hub: hub,
		Store: func() assistant.Store { return st },
		Logf:  safeBatchLogf(t),
	})
	t.Cleanup(s.Close)
	return s
}

type profileFields assistant.Settings // without its codec, which would hide the view's own fields

type permissionSettingsView struct {
	profileFields
	Manager            string `json:"manager"`
	ReadonlyMode       string `json:"readonly_mode"` // as sent, without the default Readonly fills in
	PermissionDefaults struct {
		Version int      `json:"version"`
		Manager string   `json:"manager"`
		Modes   []string `json:"modes"`
	} `json:"permission_defaults"`
}

func permissionSettingsRequest(t *testing.T, s *assistant.Service, method, path, target, role, body string) (*httptest.ResponseRecorder, permissionSettingsView) {
	t.Helper()
	w := assistantHTTPRequest(t, s, method, path, target, role, body)
	var view permissionSettingsView
	if w.Code == http.StatusOK {
		var saved assistant.Settings
		if err := errors.Join(json.Unmarshal(w.Body.Bytes(), &view), json.Unmarshal(w.Body.Bytes(), &saved)); err != nil {
			t.Fatal(err)
		}
		view.Permissions = saved.Permissions
	}
	return w, view
}

func readReadonlyMode(t *testing.T, s *assistant.Service, id string) string {
	t.Helper()
	w, view := permissionSettingsRequest(t, s, http.MethodGet, "/api/v1/assistant", id, "full", "")
	if w.Code != http.StatusOK {
		t.Fatalf("read mode: %d %s", w.Code, w.Body)
	}
	return view.ReadonlyMode
}

func storedPermissionSettings(t *testing.T, st *platformtest.MemStore) assistant.Settings {
	t.Helper()
	var settings assistant.Settings
	if _, err := st.Setting(t.Context(), "assistant", &settings); err != nil {
		t.Fatal(err)
	}
	return settings
}

func TestDefaultPermissionSettingsScopeAndReload(t *testing.T) {
	st := &platformtest.MemStore{}
	f := newPermissionSettingsHub()
	if err := st.PutSetting(t.Context(), "assistant", assistant.Settings{
		Main: "existing-main", Launcher: "claude", Former: []assistant.FormerMain{{MachineID: "server", SessionID: "old-main"}},
	}); err != nil {
		t.Fatal(err)
	}
	s := newPermissionManager(t, f, st, "assistant")
	w, view := permissionSettingsRequest(t, s, "GET", "/api/v1/assistant", "assistant", "full", "")
	if w.Code != 200 || view.Manager != "assistant" || view.Permissions.DefaultMode() != "" || view.PermissionDefaults.Version != 1 ||
		view.PermissionDefaults.Manager != view.Manager || !reflect.DeepEqual(view.PermissionDefaults.Modes, proto.PermissionModes) {
		t.Fatalf("legacy defaults: %d %+v", w.Code, view)
	}
	before := storedPermissionSettings(t, st)
	w, _ = permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant?manager=m-other", "assistant", "full", `{"default_permission_mode":"bypassPermissions","main":"-"}`)
	if got := storedPermissionSettings(t, st); w.Code != 400 || !reflect.DeepEqual(got, before) {
		t.Fatalf("conflicting targets changed settings: %d %+v", w.Code, got)
	}
	for _, tc := range []struct {
		target, role, body string
		code               int
	}{
		{"", "full", `{"default_permission_mode":"bypassPermissions","main":"-"}`, 400},
		{"m-other", "full", `{"default_permission_mode":"bypassPermissions","main":"-"}`, 403},
		{"assistant", "answer", `{"default_permission_mode":"bypassPermissions"}`, 403},
		{"assistant", "extension", `{"default_permission_mode":"bypassPermissions"}`, 403},
		{"assistant", "full", `{"default_permission_mode":"","main":"-"}`, 400},
		{"assistant", "full", `{"default_permission_mode":null,"main":"-"}`, 400},
		{"assistant", "full", `{"default_permission_mode":false,"main":"-"}`, 400},
		{"assistant", "full", `{"default_permission_mode":"unsafe","launcher":"codex-l","main":"-"}`, 400},
	} {
		puts := st.Puts()
		w, _ := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", tc.target, tc.role, tc.body)
		got := storedPermissionSettings(t, st)
		if w.Code != tc.code || !reflect.DeepEqual(got, before) || st.Puts() != puts || f.sends.Load() != 0 {
			t.Fatalf("non-atomic refusal: %+v -> %d %s; %+v", tc, w.Code, w.Body, got)
		}
	}
	for _, mode := range proto.PermissionModes {
		w, view := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant?manager=assistant", "", "full", `{"default_permission_mode":"`+mode+`"}`)
		if w.Code != 200 || view.Permissions.DefaultMode() != mode || view.Main != before.Main || view.Launcher != before.Launcher || !reflect.DeepEqual(view.Former, before.Former) {
			t.Fatalf("save %s: %d %+v", mode, w.Code, view)
		}
	}
	// Reconstruct the service with only its serialized store; no preferences cache survives.
	reloaded := newPermissionManager(t, f, st, "assistant")
	w, view = permissionSettingsRequest(t, reloaded, "GET", "/api/v1/assistant", "assistant", "full", "")
	if w.Code != 200 || view.Permissions.DefaultMode() != proto.ModeBypass || view.Main != before.Main {
		t.Fatalf("reload: %d %+v", w.Code, view)
	}
	w, view = permissionSettingsRequest(t, reloaded, "PUT", "/api/v1/assistant", "", "full", `{"main_tasks_quiet":false}`)
	if w.Code != 200 || view.Permissions.DefaultMode() != proto.ModeBypass {
		t.Fatalf("sparse legacy save reset permission: %d %+v", w.Code, view)
	}
	w, view = permissionSettingsRequest(t, reloaded, "PUT", "/api/v1/assistant", "assistant", "full", `{"default_permission_mode":"default"}`)
	if w.Code != 200 || view.Permissions.DefaultMode() != "default" {
		t.Fatalf("explicit default: %d %+v", w.Code, view)
	}
}

// A member sent twice counts as encoding/json reads it: each one in turn, whatever its case, a null as not sent.
func TestReversibleApprovalSentTwice(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		status     int
		want       bool
	}{
		{"the last one counts", `{"auto_approve_reversible_settings":true,"AUTO_APPROVE_REVERSIBLE_SETTINGS":false}`, http.StatusOK, false},
		{"each one is checked", `{"auto_approve_reversible_settings":1,"auto_approve_reversible_settings":false}`, http.StatusBadRequest, true},
		{"a null last is not sent", `{"auto_approve_reversible_settings":false,"AUTO_APPROVE_REVERSIBLE_SETTINGS":null}`, http.StatusOK, true},
	} {
		for _, method := range []string{http.MethodPut, http.MethodPatch} {
			t.Run(method+" "+tc.name, func(t *testing.T) {
				st := &platformtest.MemStore{}
				if err := st.PutSetting(t.Context(), "assistant", map[string]any{"auto_approve_reversible_settings": true}); err != nil {
					t.Fatal(err)
				}
				s := newPermissionManager(t, newPermissionSettingsHub(), st, "assistant")
				w := assistantHTTPRequest(t, s, method, "/api/v1/assistant", "assistant", "full", tc.body)
				var saved struct {
					On *bool `json:"auto_approve_reversible_settings"`
				}
				if _, err := st.Setting(t.Context(), "assistant", &saved); err != nil || w.Code != tc.status || saved.On == nil || *saved.On != tc.want {
					t.Fatalf("status %d, saved %v, err %v: %s", w.Code, saved.On, err, w.Body)
				}
			})
		}
	}
}

func TestDefaultPermissionManagersKeepIndependentStores(t *testing.T) {
	stores := []*platformtest.MemStore{{}, {}}
	ids := []string{"assistant", "m-example"}
	modes := []string{proto.ModeBypass, "plan"}
	f := newPermissionSettingsHub()
	for pass := 0; pass < 2; pass++ {
		for i, id := range ids {
			st := stores[i]
			s := newPermissionManager(t, f, st, id)
			if pass == 0 {
				w, _ := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", id, "full", `{"default_permission_mode":"`+modes[i]+`"}`)
				if w.Code != 200 {
					t.Fatalf("save %s: %d %s", id, w.Code, w.Body)
				}
			}
			w, view := permissionSettingsRequest(t, s, "GET", "/api/v1/assistant", id, "full", "")
			if w.Code != 200 || view.Manager != id || view.Permissions.DefaultMode() != modes[i] || view.PermissionDefaults.Manager != id || view.PermissionDefaults.Version != 1 {
				t.Fatalf("pass %d %s: %d %+v", pass, id, w.Code, view)
			}
		}
	}
}

func TestReadonlyModeSettingsHTTP(t *testing.T) {
	st := &platformtest.MemStore{}
	f := newPermissionSettingsHub()
	s := newPermissionManager(t, f, st, "assistant")
	w, view := permissionSettingsRequest(t, s, "GET", "/api/v1/assistant", "assistant", "full", "")
	if w.Code != http.StatusOK || view.ReadonlyMode != "sandbox" {
		t.Fatalf("default: %d %+v", w.Code, view)
	}
	before := storedPermissionSettings(t, st)
	for _, bad := range []string{`""`, `null`, `true`, `17`, `{}`, `"unknown"`, `"PROMPT"`} {
		w, _ := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", "assistant", "full",
			`{"readonly_mode":`+bad+`,"notes":"must not be saved"}`)
		if got := storedPermissionSettings(t, st); w.Code != http.StatusBadRequest || !reflect.DeepEqual(got, before) {
			t.Fatalf("invalid %s: %d %+v", bad, w.Code, got)
		}
	}
	for _, tc := range []struct {
		path, target, role string
		status             int
	}{
		{"/api/v1/assistant", "", "full", http.StatusBadRequest},
		{"/api/v1/assistant", "m-other", "full", http.StatusForbidden},
		{"/api/v1/assistant?manager=m-other", "assistant", "full", http.StatusBadRequest},
		{"/api/v1/assistant", "assistant", "answer", http.StatusForbidden},
		{"/api/v1/assistant", "assistant", "extension", http.StatusForbidden},
	} {
		w, _ := permissionSettingsRequest(t, s, "PUT", tc.path, tc.target, tc.role, `{"readonly_mode":"prompt"}`)
		if got := storedPermissionSettings(t, st); w.Code != tc.status || !reflect.DeepEqual(got, before) {
			t.Fatalf("scope %+v: %d %+v", tc, w.Code, got)
		}
	}
	for _, mode := range []string{"prompt", "sandbox"} {
		w, view := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", "assistant", "full",
			`{"readonly_mode":"`+mode+`"}`)
		if w.Code != http.StatusOK || view.ReadonlyMode != mode {
			t.Fatalf("save %s: %d %+v", mode, w.Code, view)
		}
		s = newPermissionManager(t, f, st, "assistant")
		if got := readReadonlyMode(t, s, "assistant"); got != mode {
			t.Fatalf("reload = %q, want %q", got, mode)
		}
	}
	if err := st.PutSetting(t.Context(), "assistant", assistant.Settings{Permissions: savedtest.With(permissions.Settings{}, "readonly_mode", "unknown")}); err != nil {
		t.Fatal(err)
	}
	s = newPermissionManager(t, f, st, "assistant")
	if got := readReadonlyMode(t, s, "assistant"); got != "sandbox" {
		t.Fatalf("unknown saved mode did not fail safe: %q", got)
	}
}

func TestReadonlyModeToolConfirmation(t *testing.T) {
	yes, no := true, false
	for _, tc := range []struct {
		name   string
		answer proto.Resolution
		want   string
	}{
		{"allow", proto.Resolution{Allow: &yes}, permissions.ReadonlyPrompt},
		{"deny", proto.Resolution{Allow: &no}, permissions.ReadonlySandbox},
		{"assistant cannot approve", proto.Resolution{Allow: &yes, AnsweredBy: proto.AnsweredByAssistant}, permissions.ReadonlySandbox},
		{"dismiss", proto.Resolution{Dismiss: true}, permissions.ReadonlySandbox},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, st, f := t.Context(), &platformtest.MemStore{}, newPermissionSettingsHub()
			s := newPermissionManager(t, f, st, "assistant")
			tool := func(args string) proto.ToolResult { return callSettingsTool(ctx, s, "c1", json.RawMessage(args)) }
			for _, action := range []string{`{"action":"list","query":"assistant.readonly_mode"}`, `{"action":"get","key":"assistant.readonly_mode"}`} {
				if r := tool(action); r.IsError || !strings.Contains(r.Content[0].Text, permissions.ReadonlySandbox) {
					t.Fatalf("%s: %+v", action, r)
				}
			}
			for _, value := range []string{`null`, `""`, `true`, `"bad"`} {
				if r := tool(`{"action":"set","key":"assistant.readonly_mode","value":` + value + `}`); !r.IsError || len(f.cards) != 0 {
					t.Fatalf("invalid value %s: %+v", value, r)
				}
			}
			done := make(chan proto.ToolResult, 1)
			go func() { done <- tool(`{"action":"set","key":"assistant.readonly_mode","value":"prompt"}`) }()
			card := awaitBatchCard(t, f.batchTestHub)
			if readReadonlyMode(t, s, "assistant") != permissions.ReadonlySandbox || !strings.Contains(card.Summary, permissions.ReadonlyPrompt) ||
				!strings.Contains(card.Summary, permissions.ReadonlySandbox) || card.ToolName != "persona_settings" {
				t.Fatalf("changed before approval, or missing warning: %+v", card)
			}
			raw, _ := json.Marshal(tc.answer)
			if _, err := s.Action(ctx, assistant.Action{Op: "answer", InteractionID: card.ID, Answer: raw}); err != nil {
				t.Fatal(err)
			}
			select {
			case r := <-done:
				if r.IsError {
					t.Fatalf("set: %+v", r)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("settings tool did not return")
			}
			if r := tool(`{"action":"get","key":"assistant.readonly_mode"}`); r.IsError || r.Content[0].Text != tc.want {
				t.Fatalf("confirmed setting = %+v, want %q", r, tc.want)
			}
		})
	}
}

// startsHub starts every conversation it is asked to and keeps what it was asked.
type startsHub struct {
	*permissionSettingsHub
	asked chan map[string]any
}

func (h startsHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method != assistantwire.DeviceAssistantSend {
		return h.permissionSettingsHub.DeviceCall(ctx, call)
	}
	var params map[string]any
	if err := json.Unmarshal(call.Params, &params); err != nil {
		return nil, err
	}
	h.asked <- params
	return json.RawMessage(`{"machine_id":"server","session_id":"started"}`), nil
}

func TestDefaultPermissionSavedForBothLaunchers(t *testing.T) {
	for _, launcher := range []string{"claude", "codex-l"} {
		for _, mode := range proto.PermissionModes {
			t.Run(launcher+"/"+mode, func(t *testing.T) {
				st, f := &platformtest.MemStore{}, startsHub{newPermissionSettingsHub(), make(chan map[string]any, 1)}
				open := func() *assistant.Service {
					s := assistant.New(assistant.Options{ID: "assistant", Hub: f, Store: func() assistant.Store { return st }, Logf: safeBatchLogf(t)})
					t.Cleanup(s.Close)
					return s
				}
				if err := st.PutSetting(t.Context(), "assistant", assistant.Settings{Launcher: launcher, Main: "existing-main", MachineID: "server"}); err != nil {
					t.Fatal(err)
				}
				if w, _ := permissionSettingsRequest(t, open(), "PUT", "/api/v1/assistant", "assistant", "full", `{"default_permission_mode":"`+mode+`"}`); w.Code != http.StatusOK {
					t.Fatalf("save: %d %s", w.Code, w.Body)
				}
				s := open()
				w, view := permissionSettingsRequest(t, s, "GET", "/api/v1/assistant", "assistant", "full", "")
				if w.Code != http.StatusOK || view.Permissions.DefaultMode() != mode || view.Main != "existing-main" {
					t.Fatalf("reload: %d %+v", w.Code, view)
				}
				session, err := s.Start(t.Context(), assistant.StartParams{Untitled: true})
				if err != nil {
					t.Fatal(err)
				}
				if sent := <-f.asked; sent["launcher"] != launcher || sent["permission_mode"] != mode || session.PermissionMode != mode {
					t.Fatalf("new %s session: %v %+v", launcher, sent, session)
				}
			})
		}
	}
}

func TestReadonlyModeManagersKeepIndependentSettings(t *testing.T) {
	f := newPermissionSettingsHub()
	stores := []*platformtest.MemStore{{}, {}}
	ids := []string{"assistant", "m-example"}
	for pass := 0; pass < 2; pass++ {
		for i, id := range ids {
			store := stores[i]
			s := newPermissionManager(t, f, store, id)
			if pass == 0 && i == 0 {
				w, _ := permissionSettingsRequest(t, s, "PUT", "/api/v1/assistant", id, "full", `{"readonly_mode":"prompt"}`)
				if w.Code != http.StatusOK {
					t.Fatalf("save: %d %s", w.Code, w.Body)
				}
			}
			want := "sandbox"
			if i == 0 {
				want = "prompt"
			}
			if got := readReadonlyMode(t, s, id); got != want {
				t.Fatalf("pass %d manager %s: %q, want %q", pass, id, got, want)
			}
		}
	}
}
