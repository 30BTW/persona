package moduleslot_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
)

// memoryStore is the part of the host's store that installing a package needs.
type memoryStore struct {
	mu         sync.Mutex
	rows       map[string]json.RawMessage
	extensions map[string]extension.Record
}

func (s *memoryStore) Extensions(context.Context) (list []extension.Record, _ error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.extensions {
		list = append(list, r)
	}
	return list, nil
}

func (s *memoryStore) PutExtension(_ context.Context, r extension.Record) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.extensions[r.ID] = r
	return nil
}

func (s *memoryStore) DeleteExtension(_ context.Context, id string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.extensions, id)
	return nil
}

func (*memoryStore) ExtensionSecrets(context.Context, string) (map[string]string, error) {
	return nil, nil
}
func (*memoryStore) PutExtensionSecret(context.Context, string, string, string) error { return nil }
func (*memoryStore) DeleteExtensionSecret(context.Context, string, string) error      { return nil }
func (*memoryStore) AddExtensionAudit(context.Context, string, string, string, json.RawMessage) error {
	return nil
}

func (s *memoryStore) Setting(_ context.Context, key string, out any) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	raw, ok := s.rows[key]
	if !ok {
		return false, nil
	}
	return true, json.Unmarshal(raw, out)
}

func (s *memoryStore) PutSetting(_ context.Context, key string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rows[key] = raw
	return nil
}

// A feature the owner switched off stays off when its package is installed: the program never starts, rather than
// starting and being stopped. The second program is always on, and shows when the manager has acted on both installs.
func TestInstallKeepsAFeatureSwitchedOff(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script program")
	}
	const other = "always-on"
	for _, tc := range []struct {
		name, alias string
		off         []string
		want        bool
	}{
		{"switched off", "alias-example", []string{"alias-example"}, false},
		{"switched off through its parent", "knowledge-history", []string{"knowledge-ui"}, false},
		{"never switched off", "alias-example", nil, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir, err := os.MkdirTemp("", "alias-") // sockets need a short path
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.RemoveAll(dir) })
			store := &memoryStore{rows: map[string]json.RawMessage{}, extensions: map[string]extension.Record{}}
			if err := store.PutSetting(t.Context(), db.ModulesSettingKey, db.ModuleSwitch{Disabled: tc.off}); err != nil {
				t.Fatal(err)
			}
			// Test programs live outside their packages.
			if err := store.PutSetting(t.Context(), "extension_sandbox", json.RawMessage(fmt.Sprintf(`{"seeded":true,"on":{%q:false,%q:false}}`, tc.alias, other))); err != nil {
				t.Fatal(err)
			}
			manager := extmgr.New(extmgr.Options{Dir: dir, Store: store, Config: &extmgr.Config{Listen: ":18660", Token: "test"},
				Modules: moduleswitch.Set{}, BuiltinModuleAliases: []string{tc.alias}, Lang: func() i18n.Lang { return i18n.En }, Logf: func(string, ...any) {}})
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() { done <- manager.Run(ctx) }()
			t.Cleanup(func() { cancel(); <-done })
			select {
			case <-manager.Started():
			case <-time.After(30 * time.Second):
				t.Fatal("the manager did not start")
			}
			call := func(path string, in any) map[string]any {
				t.Helper()
				body, _ := json.Marshal(in)
				r := httptest.NewRequest(http.MethodPost, "/api/v1/extensions/-/"+path, strings.NewReader(string(body)))
				r.Header.Set(extwire.HeaderRole, "full")
				r.Header.Set(extwire.HeaderOwner, "1")
				w := httptest.NewRecorder()
				manager.ServeHTTP(w, r)
				raw, _ := io.ReadAll(w.Body)
				var out map[string]any
				if err := json.Unmarshal(raw, &out); w.Code != http.StatusOK || err != nil {
					t.Fatalf("%s: %d %s", path, w.Code, raw)
				}
				return out
			}
			starts := t.TempDir()
			install := func(id string) {
				t.Helper()
				pkg := t.TempDir()
				for name, text := range map[string]string{
					"run": fmt.Sprintf("#!/bin/sh\ntouch '%s'\nexec cat >/dev/null\n", filepath.Join(starts, id)),
					extension.ManifestFile: fmt.Sprintf(`{"manifest_version":1,"id":%q,"name":%q,"version":"1.0.0","engines":{"plugin_protocol":1},
						"runtime":{"command":{%q:"run"}},"activation_events":["on_startup"],
						"contributes":{"ui":[{"id":"panel","title":"Panel","placement":"extension_page"}]}}`, id, id, runtime.GOOS+"-"+runtime.GOARCH),
				} {
					if err := os.WriteFile(filepath.Join(pkg, name), []byte(text), 0o700); err != nil {
						t.Fatal(err)
					}
				}
				pv := call("preview", map[string]string{"source": "dir:" + pkg})
				call("install", map[string]any{"preview_id": pv["preview_id"], "permissions_digest": pv["permissions_digest"]})
			}
			started := func(id string) bool {
				_, err := os.Stat(filepath.Join(starts, id))
				return err == nil
			}
			install(tc.alias)
			install(other)
			tick := time.NewTicker(20 * time.Millisecond)
			defer tick.Stop()
			for deadline := time.After(30 * time.Second); !started(other) || tc.want && !started(tc.alias); {
				select {
				case <-tick.C:
				case <-deadline:
					t.Fatalf("programs did not start: %s=%v %s=%v", other, started(other), tc.alias, started(tc.alias))
				}
			}
			if started(tc.alias) != tc.want {
				t.Fatalf("%s started = %v, want %v", tc.alias, started(tc.alias), tc.want)
			}
		})
	}
}
