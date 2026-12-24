package integration_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/healthhost"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/recordinghost"
)

func TestOptInUpgradePreservesRecordingAndHealthLifecycle(t *testing.T) {
	if !recordinghost.InBuild(moduleswitch.Set{}) || !healthhost.InBuild(moduleswitch.Set{}) {
		t.Skip("recording and health modules must both be compiled in")
	}
	ctx := t.Context()

	boot := func(st *platformtest.MemStore) *assistant.Service {
		off := assistant.ReadModuleSwitch(ctx, st, t.Logf)
		return assistant.New(assistant.Options{
			ID:         assistantwire.AssistantID,
			Hub:        &pluginTestHub{},
			Store:      func() assistant.Store { return st },
			Logf:       t.Logf,
			ModulesOff: off,
		})
	}
	modulesReq := func(s *assistant.Service, method, body string) assistantwire.ModuleSwitchView {
		t.Helper()
		r := httptest.NewRequest(method, assistantwire.ModulesPath, strings.NewReader(body))
		r.Header.Set(assistantwire.ManagerHeader, assistantwire.AssistantID)
		r.Header.Set(assistantwire.RoleHeader, "full")
		w := httptest.NewRecorder()
		s.ServeHTTP(w, r)
		var v assistantwire.ModuleSwitchView
		if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &v) != nil {
			t.Fatalf("%s %s = %d %s", method, assistantwire.ModulesPath, w.Code, w.Body)
		}
		return v
	}

	t.Run("fresh install keeps recording and health off across restarts", func(t *testing.T) {
		st := &platformtest.MemStore{}
		svc := boot(st)
		view := modulesReq(svc, http.MethodGet, "")
		if slices.Contains(view.Loaded, "recording") || slices.Contains(view.Loaded, "health") {
			t.Fatalf("fresh install loaded opt-in modules: %+v", view)
		}
		if found, err := st.Setting(ctx, db.ModulesSettingKey, &assistant.ModuleSwitch{}); err != nil || found {
			t.Fatalf("fresh install wrote modules row: found=%v err=%v", found, err)
		}

		// Simulate post-boot prior-manager freeze + sandbox seeding and restart: fresh install must stay off.
		if err := st.PutSetting(ctx, db.BuiltinPriorManagerKey, false); err != nil {
			t.Fatal(err)
		}
		if err := st.PutSetting(ctx, "extension_sandbox", map[string]any{"seeded": true}); err != nil {
			t.Fatal(err)
		}
		restarted := boot(st)
		view2 := modulesReq(restarted, http.MethodGet, "")
		if slices.Contains(view2.Loaded, "recording") || slices.Contains(view2.Loaded, "health") {
			t.Fatalf("fresh install enabled opt-in modules after restart: %+v", view2)
		}
	})

	t.Run("post-opt-in fresh Full and Core-only installs stay off after upgrade", func(t *testing.T) {
		for _, tc := range []struct {
			name    string
			sandbox map[string]any
		}{
			{name: "full fresh install on parent release", sandbox: map[string]any{"seeded": true}},
			{name: "core-only fresh install switched to full", sandbox: map[string]any{"seeded": true, "on": map[string]bool{}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				st := &platformtest.MemStore{}
				// State left by a fresh start on parent commit 327b6cc5b5 (post-#38778):
				// tasks_kernel_seeded=true, frozen builtin_prior_manager=false, seeded extension_sandbox,
				// and no modules.opt_in_migrations key.
				if err := st.PutSetting(ctx, "modules.tasks_kernel_seeded", true); err != nil {
					t.Fatal(err)
				}
				if err := st.PutSetting(ctx, db.BuiltinPriorManagerKey, false); err != nil {
					t.Fatal(err)
				}
				if err := st.PutSetting(ctx, "extension_sandbox", tc.sandbox); err != nil {
					t.Fatal(err)
				}

				svc := boot(st)
				view := modulesReq(svc, http.MethodGet, "")
				if slices.Contains(view.Loaded, "recording") || slices.Contains(view.Loaded, "health") {
					t.Fatalf("%s wrongly enabled opt-in modules on upgrade: %+v", tc.name, view)
				}
				if found, err := st.Setting(ctx, db.ModulesSettingKey, &assistant.ModuleSwitch{}); err != nil || found {
					t.Fatalf("%s wrote modules row: found=%v err=%v", tc.name, found, err)
				}
			})
		}
	})

	t.Run("existing deployment upgrade preserves recording and health and stays idempotent", func(t *testing.T) {
		st := &platformtest.MemStore{}
		if err := st.PutSetting(ctx, "extension_sandbox", map[string]any{"seeded": true}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutSetting(ctx, "modules.tasks_kernel_seeded", true); err != nil {
			t.Fatal(err)
		}
		if err := st.PutSetting(ctx, db.BuiltinPriorManagerKey, true); err != nil {
			t.Fatal(err)
		}
		if err := st.PutSetting(ctx, db.ModulesSettingKey, assistant.ModuleSwitch{Disabled: []string{"lark"}}); err != nil {
			t.Fatal(err)
		}

		svc := boot(st)
		view := modulesReq(svc, http.MethodGet, "")
		if !slices.Contains(view.Loaded, "recording") || !slices.Contains(view.Loaded, "health") {
			t.Fatalf("upgraded deployment did not keep recording and health loaded: %+v", view)
		}
		if !slices.Contains(view.Enabled, "recording") || !slices.Contains(view.Enabled, "health") {
			t.Fatalf("upgraded deployment did not persist recording and health enabled: %+v", view)
		}
		if !slices.Contains(view.Disabled, "lark") || view.RestartRequired {
			t.Fatalf("upgraded deployment view = %+v", view)
		}

		// Owner disables health; subsequent restarts must not re-enable it.
		_ = modulesReq(svc, http.MethodPut, `{"module":"health","state":"disabled"}`)
		afterDisable := boot(st)
		viewAfter := modulesReq(afterDisable, http.MethodGet, "")
		if slices.Contains(viewAfter.Loaded, "health") || slices.Contains(viewAfter.Enabled, "health") {
			t.Fatalf("owner-disabled health was re-enabled on restart: %+v", viewAfter)
		}
		if !slices.Contains(viewAfter.Loaded, "recording") {
			t.Fatalf("recording should stay loaded after disabling health: %+v", viewAfter)
		}
	})

	t.Run("existing deployment explicit disable is never overwritten on upgrade", func(t *testing.T) {
		st := &platformtest.MemStore{}
		if err := st.PutSetting(ctx, db.BuiltinPriorManagerKey, true); err != nil {
			t.Fatal(err)
		}
		if err := st.PutSetting(ctx, "extension_sandbox", map[string]any{"seeded": true}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutSetting(ctx, db.ModulesSettingKey, assistant.ModuleSwitch{Disabled: []string{"recording"}}); err != nil {
			t.Fatal(err)
		}

		svc := boot(st)
		view := modulesReq(svc, http.MethodGet, "")
		if slices.Contains(view.Loaded, "recording") || slices.Contains(view.Enabled, "recording") || !slices.Contains(view.Disabled, "recording") {
			t.Fatalf("explicitly disabled recording was overwritten: %+v", view)
		}
		if !slices.Contains(view.Loaded, "health") || !slices.Contains(view.Enabled, "health") {
			t.Fatalf("unselected health was not preserved on upgrade: %+v", view)
		}
	})

	t.Run("historical health data without prior-manager markers stays off without deleting data", func(t *testing.T) {
		st := newPluginLifecycleStore()
		if _, _, err := st.InsertHealthTell(ctx, db.HealthTell{
			ID: "tell_nomarker_001", ClientID: "nomarker-1", Text: "walked 5km", Source: "shortcut",
		}); err != nil {
			t.Fatal(err)
		}
		if err := st.PutSetting(ctx, db.ModulesSettingKey, assistant.ModuleSwitch{Disabled: []string{"lark"}}); err != nil {
			t.Fatal(err)
		}
		off := assistant.ReadModuleSwitch(ctx, st, t.Logf)
		svc := assistant.New(assistant.Options{
			ID:         assistantwire.AssistantID,
			Hub:        &pluginTestHub{},
			Store:      func() assistant.Store { return st },
			Logf:       t.Logf,
			ModulesOff: off,
		})
		view := modulesReq(svc, http.MethodGet, "")
		if slices.Contains(view.Loaded, "recording") || slices.Contains(view.Loaded, "health") {
			t.Fatalf("store without prior-manager markers enabled opt-in modules: %+v", view)
		}
		if pending, err := st.HealthTellsPending(ctx, 10); err != nil || len(pending) != 1 {
			t.Fatalf("retained health tells mutated: err=%v rows=%+v", err, pending)
		}
	})
}
