package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func TestOptInUpgradePreservesRecordingAndHealthLifecycle(t *testing.T) {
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
		requireBuiltinModules(t, "health", "recording")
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
		requireBuiltinModules(t, "health", "recording")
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
		retained := map[string]string{"unit": "ml"}
		if err := st.PutSetting(ctx, "health.intake", retained); err != nil {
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
		var kept map[string]string
		if ok, err := st.Setting(ctx, "health.intake", &kept); err != nil || !ok || !maps.Equal(kept, retained) {
			t.Fatalf("retained health data changed: ok=%v err=%v kept=%v", ok, err, kept)
		}
	})
}

// healthRecordStore is a settings store whose database holds Health records, or fails to say.
type healthRecordStore struct {
	*platformtest.MemStore
	has bool
	err error
}

func (s healthRecordStore) HasHealthRecords(context.Context) (bool, error) { return s.has, s.err }

// A hub first installed on v0.26.0 keeps Recording and Health when it was used, each on its own evidence: the
// knowledge base's directory, which this start has not opened, and the database.
func TestOptInUpgradeKeepsModulesTheOwnerUsed(t *testing.T) {
	for _, tc := range []struct {
		name                string
		recordings          bool
		health              healthRecordStore
		recording, healthOn bool
	}{
		{name: "both used", recordings: true, health: healthRecordStore{has: true}, recording: true, healthOn: true},
		{name: "recording used", recordings: true, recording: true},
		{name: "health used", health: healthRecordStore{has: true}, healthOn: true},
		{name: "neither used"},
		{name: "health unreadable", health: healthRecordStore{err: errors.New("read failed")}, healthOn: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st, kbDir := tc.health, filepath.Join(t.TempDir(), "data")
			st.MemStore = &platformtest.MemStore{}
			for key, value := range map[string]any{
				"modules.tasks_kernel_seeded": true, db.BuiltinPriorManagerKey: false, "extension_sandbox": map[string]any{"seeded": true},
			} {
				if err := st.PutSetting(ctx, key, value); err != nil {
					t.Fatal(err)
				}
			}
			if tc.recordings {
				if err := os.MkdirAll(filepath.Join(kbDir, "recordings", "11111111-2222-4333-8444-555555555555"), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			off := assistant.ReadStartupModules(ctx, st, kbDir, t.Logf)
			if slices.Contains(off, "recording") == tc.recording || slices.Contains(off, "health") == tc.healthOn {
				t.Fatalf("modules off = %v, want recording on %v, health on %v", off, tc.recording, tc.healthOn)
			}
			if _, err := os.Stat(kbDir); tc.recordings != (err == nil) {
				t.Fatalf("the check changed the knowledge base directory: %v", err)
			}
			if found, err := st.Setting(ctx, "modules.opt_in_migrations", &[]string{}); err != nil || found != (tc.health.err == nil) {
				t.Fatalf("settled = %v (error %v), want %v", found, err, tc.health.err == nil)
			}
		})
	}
}
