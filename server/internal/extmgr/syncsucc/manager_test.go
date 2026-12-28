package syncsucc_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	_ "github.com/nwverse/persona/server/internal/modules/all"
)

// managed is a running extension manager with one installed extension that has a connector, switched off.
type managed struct {
	t       *testing.T
	manager *extmgr.Manager
	mu      sync.Mutex
	log     []string
}

func openStore(t *testing.T) *db.DB {
	t.Helper()
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx := t.Context()
	url, drop, err := dbtest.Own(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	store, err := db.Open(ctx, url, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)
	lease, err := store.AcquireManagerWriterLease(ctx, "syncsucc-test", 5*time.Minute)
	if err != nil || lease == nil {
		t.Fatalf("writer lease: %v", err)
	}
	store.SetWriterLease(lease)
	return store
}

func newManaged(t *testing.T, contributes string) *managed {
	t.Helper()
	store, ctx := openStore(t), t.Context()
	// The program is this test binary, outside its package.
	if err := store.PutSetting(ctx, "extension_sandbox", json.RawMessage(`{"seeded":true,"on":{"example":false}}`)); err != nil {
		t.Fatal(err)
	}
	dir, err := os.MkdirTemp("", "ss-") // short: sockets live under it
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	m := &managed{t: t}
	m.manager = extmgr.New(extmgr.Options{Dir: filepath.Join(dir, "home"), Store: store, Lang: func() i18n.Lang { return i18n.En },
		Config: &extmgr.Config{Listen: ":18660", Token: "synthetic", PublicURL: "http://hub.example:18660"},
		Logf: func(format string, args ...any) {
			m.mu.Lock()
			defer m.mu.Unlock()
			m.log = append(m.log, fmt.Sprintf(format, args...))
		}})
	run, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- m.manager.Run(run) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case <-m.manager.Started():
	case <-time.After(30 * time.Second):
		t.Fatal("the manager did not start")
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	pkg := filepath.Join(dir, "pkg")
	manifest := fmt.Sprintf(`{"manifest_version": 1, "id": "example", "name": "Example", "version": "1.0.0", "engines": {"extension_protocol": 1},
		"runtime": {"command": {%q: "bin/run"}, "rpc": "stdio"}, "contributes": {%s}}`, runtime.GOOS+"-"+runtime.GOARCH, contributes)
	for name, body := range map[string]string{"bin/run": "#!/bin/sh\nSYNCSUCC_TEST_PLUGIN=1 exec " + self + "\n", extension.ManifestFile: manifest} {
		path := filepath.Join(pkg, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	preview := m.do("POST", "/api/v1/extensions/-/preview", map[string]any{"source": "dir:" + pkg}, http.StatusOK)
	m.do("POST", "/api/v1/extensions/-/install", map[string]any{"preview_id": preview["preview_id"], "permissions_digest": preview["permissions_digest"]}, http.StatusOK)
	m.do("PUT", "/api/v1/connectors/examplesync/settings", map[string]any{"enabled": false}, http.StatusOK)
	if got := m.status(); got != "stopped" {
		t.Fatalf("with its connector off it is %q", got)
	}
	return m
}

func (m *managed) do(method, path string, body any, want int) map[string]any {
	m.t.Helper()
	raw, _ := json.Marshal(body)
	r := httptest.NewRequestWithContext(m.t.Context(), method, path, strings.NewReader(string(raw)))
	r.Header.Set(extwire.HeaderRole, "full")
	r.Header.Set(extwire.HeaderOwner, "1") // the master token on this machine, which may install a directory
	w := httptest.NewRecorder()
	m.manager.ServeHTTP(w, r)
	if w.Code != want {
		m.t.Fatalf("%s %s: %d %s", method, path, w.Code, w.Body)
	}
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return out
}

func (m *managed) status() string {
	m.t.Helper()
	return fmt.Sprint(m.do("GET", "/api/v1/extensions/example/-/", nil, http.StatusOK)["status"])
}

func (m *managed) logged(text string) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return strings.Contains(strings.Join(m.log, "\n"), text)
}

const exampleConnector = `"connectors": [{"id": "examplesync", "name": "Example sync", "capabilities": ["status"]}],
	"ui": [{"id": "page", "title": "Example", "placement": "extension_page"}]`

// A connector's switch is what runs its program: off, a call does not.
func TestACallDoesNotStartAConnectorWithoutTokens(t *testing.T) {
	m := newManaged(t, exampleConnector)
	m.do("POST", "/api/v1/extensions/example/-/ui/page", map[string]any{"method": "ui.render"}, http.StatusBadGateway)
	if got := m.status(); got != "stopped" {
		t.Fatalf("a call made it %q", got)
	}
}

// The app's tokens come from the program also while its connector is off, and from nothing once it is switched off.
func TestACallStartsATokenProviderUntilItIsSwitchedOff(t *testing.T) {
	if !botport.InBuild() {
		t.Skip("this build has no bot to ask for a token")
	}
	m := newManaged(t, exampleConnector+`, "lark_token_providers": [{"id": "app", "name": "Example", "kinds": ["feishu", "lark"]}]`)
	platform := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"msg":"ok","bot":{"open_id":"ou_bot","app_name":"Example","activate_status":2}}`))
	}))
	defer platform.Close()
	m.do("POST", "/api/v1/bots/feishu/token-source", map[string]any{"provider": "example/app", "app_id": "cli_example", "domain": platform.URL}, http.StatusOK)
	if got := m.status(); got != "running" {
		t.Fatalf("a token call left it %q", got)
	}
	m.do("PUT", "/api/v1/extensions/example/-/enabled", map[string]any{"enabled": false}, http.StatusOK)
	m.do("POST", "/api/v1/bots/feishu/token-source/test", nil, http.StatusBadGateway)
	if !m.logged("lark_tokens.tenant for app cli_example: no_provider") {
		t.Fatal("the refusal does not say that no provider is on")
	}
}
