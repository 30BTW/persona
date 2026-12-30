package contribevents_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/rpc"
)

// fakePlugin is an already-running extension program reached over a unix RPC socket.
type fakePlugin struct {
	id       string
	manifest string
	socket   string

	initCount atomic.Int32
	inits     chan map[string][]extension.ExportedContribution
	events    chan map[string][]extension.ExportedContribution

	mu     sync.Mutex
	conns  []net.Conn
	cancel context.CancelFunc
	stop   func()
	wg     sync.WaitGroup
	closed bool
}

func startFakePlugin(t *testing.T, id, manifest string) *fakePlugin {
	t.Helper()
	dir, err := os.MkdirTemp("/tmp", "evt-") // sockets need a short path
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "p.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	p := &fakePlugin{
		id: id, manifest: manifest, socket: socket,
		inits:  make(chan map[string][]extension.ExportedContribution, 8),
		events: make(chan map[string][]extension.ExportedContribution, 32),
		cancel: cancel,
	}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			p.mu.Lock()
			p.conns = append(p.conns, conn)
			p.mu.Unlock()
			p.wg.Add(1)
			go p.serveConn(ctx, conn)
		}
	}()
	p.stop = func() {
		cancel()
		_ = listener.Close()
		p.mu.Lock()
		for _, conn := range p.conns {
			_ = conn.Close()
		}
		p.mu.Unlock()
		done := make(chan struct{})
		go func() { p.wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("fake plugin did not stop")
		}
		_ = os.RemoveAll(dir)
	}
	t.Cleanup(p.stop)
	return p
}

func (p *fakePlugin) serveConn(ctx context.Context, conn net.Conn) {
	defer p.wg.Done()
	defer conn.Close()
	peer := rpc.New(p.id, conn)
	peer.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		switch method {
		case extension.MManifest:
			var m map[string]any
			if err := json.Unmarshal([]byte(p.manifest), &m); err != nil {
				return nil, err
			}
			return m, nil
		case extension.MInitialize:
			var params extension.InitializeParams
			_ = json.Unmarshal(raw, &params)
			p.initCount.Add(1)
			select {
			case p.inits <- params.ContributionsToMe:
			default:
			}
			return extension.InitializeResult{Protocol: extension.Protocol, ID: p.id, Version: "1.0.0"}, nil
		default:
			return map[string]any{}, nil
		}
	}
	peer.OnEvent = func(event string, raw json.RawMessage) {
		if event != "extension.contributions_changed" {
			return
		}
		var params struct {
			Contributions map[string][]extension.ExportedContribution `json:"contributions_to_me"`
		}
		if json.Unmarshal(raw, &params) != nil {
			return
		}
		select {
		case p.events <- params.Contributions:
		default:
		}
	}
	_ = peer.Serve(ctx, conn)
}

// drainInit consumes any initialize snapshot already queued without waiting.
func (p *fakePlugin) drainInit() {
	for {
		select {
		case <-p.inits:
		default:
			return
		}
	}
}

// assertNoInit fails if the plugin receives an initialize within wait: the hub applies a switch synchronously, so a
// restart triggered by the switch would already be on its way before the request returns.
func (p *fakePlugin) assertNoInit(t *testing.T, wait time.Duration) {
	t.Helper()
	select {
	case got := <-p.inits:
		t.Fatalf("%s received an unexpected initialize: %+v", p.id, got)
	case <-time.After(wait):
	}
}

func (p *fakePlugin) waitInit(t *testing.T, want int) map[string][]extension.ExportedContribution {
	t.Helper()
	deadline := time.After(20 * time.Second)
	for {
		select {
		case got := <-p.inits:
			if len(got["sources"]) == want {
				return got
			}
		case <-deadline:
			t.Fatalf("%s: timed out waiting for initialize with %d sources (init count %d)", p.id, want, p.initCount.Load())
		}
	}
}

func (p *fakePlugin) waitEvent(t *testing.T, want int) map[string][]extension.ExportedContribution {
	t.Helper()
	deadline := time.After(20 * time.Second)
	for {
		select {
		case got := <-p.events:
			if len(got["sources"]) == want {
				return got
			}
		case <-deadline:
			t.Fatalf("%s: timed out waiting for contribution event with %d sources", p.id, want)
		}
	}
}

type memoryStore struct {
	mu         sync.Mutex
	rows       map[string]json.RawMessage
	extensions map[string]extension.Record
}

func (s *memoryStore) Extensions(context.Context) ([]extension.Record, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]extension.Record, 0, len(s.extensions))
	for _, r := range s.extensions {
		out = append(out, r)
	}
	return out, nil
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

type realHub struct {
	t *testing.T
	m *extmgr.Manager
}

func startRealHub(t *testing.T) *realHub {
	t.Helper()
	dir, err := os.MkdirTemp("", "hub-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	m := extmgr.New(extmgr.Options{
		Dir:     dir,
		Store:   &memoryStore{rows: map[string]json.RawMessage{}, extensions: map[string]extension.Record{}},
		Config:  &extmgr.Config{Listen: ":18660", Token: "test"},
		Modules: moduleswitch.Set{},
		Lang:    func() i18n.Lang { return i18n.En },
		Logf:    func(string, ...any) {},
	})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- m.Run(ctx) }()
	t.Cleanup(func() { cancel(); <-done })
	select {
	case <-m.Started():
	case <-time.After(30 * time.Second):
		t.Fatal("manager did not start")
	}
	return &realHub{t: t, m: m}
}

func (h *realHub) call(method, path, body string) (int, map[string]any) {
	h.t.Helper()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set(extwire.HeaderRole, "full")
	req.Header.Set(extwire.HeaderOwner, "1")
	w := httptest.NewRecorder()
	h.m.ServeHTTP(w, req)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func (h *realHub) installRemote(socket string) {
	h.t.Helper()
	code, pv := h.call(http.MethodPost, "/api/v1/extensions/-/preview",
		fmt.Sprintf(`{"source":"remote:rpc=%s"}`, socket))
	if code != http.StatusOK {
		h.t.Fatalf("preview: %d %v", code, pv)
	}
	code, out := h.call(http.MethodPost, "/api/v1/extensions/-/install", fmt.Sprintf(
		`{"preview_id":%q,"permissions_digest":%q}`, pv["preview_id"], pv["permissions_digest"]))
	if code != http.StatusOK {
		h.t.Fatalf("install: %d %v", code, out)
	}
}

func (h *realHub) setEnabled(id string, enabled bool) (int, map[string]any) {
	return h.call(http.MethodPut, fmt.Sprintf("/api/v1/extensions/%s/-/enabled", id),
		fmt.Sprintf(`{"enabled":%t}`, enabled))
}

// waitStatus polls the detail endpoint until the extension's process reports want. initialize returns before the hub
// attaches the running session, and a notification in that window is dropped with ErrNotRunning, so events must wait
// for the running status rather than for the initialize response.
func (h *realHub) waitStatus(t *testing.T, id, want string) {
	t.Helper()
	deadline := time.After(20 * time.Second)
	for {
		code, detail := h.call(http.MethodGet, fmt.Sprintf("/api/v1/extensions/%s/-/", id), "")
		if code == http.StatusOK && detail["status"] == want {
			return
		}
		select {
		case <-deadline:
			t.Fatalf("%s status did not become %q (last code=%d detail=%v)", id, want, code, detail)
		case <-time.After(20 * time.Millisecond):
		}
	}
}

func senderManifest(id, owner string) string {
	return fmt.Sprintf(`{"manifest_version":1,"id":%q,"name":%q,"version":"1.0.0",
		"engines":{"extension_protocol":1},
		"runtime":{"command":{%q:"bin/mock"}},
		"activation_events":["on_startup"],
		"contributes":{%q:[{"id":"notes","title":"Notes"}]}}`,
		id, id, runtime.GOOS+"-"+runtime.GOARCH, owner+".sources")
}

func exporterManifest(id string) string {
	return fmt.Sprintf(`{"manifest_version":1,"id":%q,"name":%q,"version":"1.0.0",
		"engines":{"extension_protocol":1},
		"runtime":{"command":{%q:"bin/mock"}},
		"activation_events":["on_startup"],
		"exports":{"extension_points":[{"id":"sources","version":1}]},
		"contributes":{"providers":[{"id":%q,"name":"Example","base_url":"https://provider.example.com"}]}}`,
		id, id, runtime.GOOS+"-"+runtime.GOARCH, id+"-provider")
}

// TestOptionalContributionEvents covers the extmgr lifecycle without a depends edge: the contributor starts first, the
// exporter installed later receives the registration in initialize, toggling the contributor sends change events, and
// switching the exporter off neither reports has_dependents nor restarts the contributor.
func TestOptionalContributionEvents(t *testing.T) {
	h := startRealHub(t)
	const owner = "event-search"

	sender := startFakePlugin(t, "event-sender", senderManifest("event-sender", owner))
	h.installRemote(sender.socket)
	sender.waitInit(t, 0)

	exporter := startFakePlugin(t, owner, exporterManifest(owner))
	h.installRemote(exporter.socket)
	got := exporter.waitInit(t, 1)
	if len(got["sources"][0].Item) == 0 {
		t.Fatal("exporter received an empty contribution")
	}
	// initialize returns before the session is registered for Notify; wait for the running status before toggling
	// the contributor, whose change event is delivered to this exporter.
	h.waitStatus(t, owner, "running")

	// Disabling the contributor withdraws the registration and notifies the running exporter.
	code, out := h.setEnabled("event-sender", false)
	if code != http.StatusOK {
		t.Fatalf("disable sender: %d %v", code, out)
	}
	exporter.waitEvent(t, 0)

	// Enabling it again delivers the registration again.
	code, out = h.setEnabled("event-sender", true)
	if code != http.StatusOK {
		t.Fatalf("enable sender: %d %v", code, out)
	}
	exporter.waitEvent(t, 1)
	sender.waitInit(t, 0)
	sender.drainInit()

	// Switching the exporter off is not a dependent operation and must not restart the contributor.
	code, out = h.setEnabled(owner, false)
	if code != http.StatusOK {
		t.Fatalf("disable exporter: %d %v (code=%v)", code, out, out["code"])
	}
	if code, _ = h.call(http.MethodGet, "/api/v1/extensions/event-sender/-/", ""); code != http.StatusOK {
		t.Fatalf("sender detail after exporter off: %d", code)
	}
	sender.assertNoInit(t, 500*time.Millisecond)

	// Re-enabling the exporter initializes it with the still-registered contribution.
	code, out = h.setEnabled(owner, true)
	if code != http.StatusOK {
		t.Fatalf("enable exporter: %d %v", code, out)
	}
	exporter.waitInit(t, 1)
	h.waitStatus(t, owner, "running")

	// Uninstalling the contributor withdraws the registration and notifies the exporter, with no dependent block.
	code, out = h.call(http.MethodDelete, "/api/v1/extensions/event-sender/-/", "")
	if code != http.StatusOK {
		t.Fatalf("uninstall sender: %d %v", code, out)
	}
	exporter.waitEvent(t, 0)
}

// TestCallScopeInstallsWithoutTarget proves the extensions.call:<id> permission does not require the target extension
// to be installed: the extension installs and its process starts.
func TestCallScopeInstallsWithoutTarget(t *testing.T) {
	h := startRealHub(t)
	manifest := fmt.Sprintf(`{"manifest_version":1,"id":"event-caller","name":"Caller","version":"1.0.0",
		"engines":{"extension_protocol":1},
		"runtime":{"command":{%q:"bin/mock"}},
		"activation_events":["on_startup"],
		"permissions":{"hub":["extensions.call:event-missing"]},
		"contributes":{"providers":[{"id":"caller-provider","name":"Example","base_url":"https://provider.example.com"}]}}`,
		runtime.GOOS+"-"+runtime.GOARCH)
	caller := startFakePlugin(t, "event-caller", manifest)
	h.installRemote(caller.socket)
	caller.waitInit(t, 0)
}
