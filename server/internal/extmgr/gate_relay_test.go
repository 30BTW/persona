package extmgr

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/commandgate"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// A relayed call (#12904) reaches the extension's socket with the token put on it as the gate says, the path, query,
// passed headers and body as the node sent them; the caller's own Authorization never; and the answer comes back whole.
func TestRelayToSocket(t *testing.T) {
	dir, err := os.MkdirTemp("", "gr")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "x.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	type seen struct{ method, path, query, auth, accept, body string }
	got := make(chan seen, 1)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- seen{r.Method, r.URL.Path, r.URL.RawQuery, r.Header.Get("Authorization"), r.Header.Get("Accept"), string(b)}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Set-Cookie", "no=1")
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte(`{"ok":true}`))
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	auth := &proto.GateAuth{Header: "Authorization", Value: "Bearer ${T}"}
	ans, err := relayToSocket(context.Background(), sock, "quota-x", auth, map[string]string{"T": "tok"}, proto.GateRelayParams{
		Command: "quota-x", Method: "POST", Path: "/accounts", Query: "fresh=1", Body: []byte(`{"a":1}`),
		Header: map[string][]string{"Accept": {"application/json"}, "Authorization": {"Bearer theirs"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	s := <-got
	if s != (seen{"POST", "/accounts", "fresh=1", "Bearer tok", "application/json", `{"a":1}`}) {
		t.Errorf("the extension saw %+v", s)
	}
	if ans.Status != http.StatusTeapot || string(ans.Body) != `{"ok":true}` || ans.Header["Content-Type"][0] != "application/json" {
		t.Errorf("answer %+v", ans)
	}
	if _, ok := ans.Header["Set-Cookie"]; ok {
		t.Error("a header outside the few passed back came back")
	}

	if _, err := relayToSocket(context.Background(), filepath.Join(dir, "gone.sock"), "quota-x", auth, nil,
		proto.GateRelayParams{Method: "GET", Path: "/accounts"}); err == nil {
		t.Error("no socket: no error")
	}
}

func TestRelayToSocketRejectsInvalidPathsAndPreservesSafeEncoding(t *testing.T) {
	dir, err := os.MkdirTemp("", "gr-path")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	sock := filepath.Join(dir, "x.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	type seen struct{ path, escaped, query string }
	got := make(chan seen, 32)
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- seen{r.URL.Path, r.URL.EscapedPath(), r.URL.RawQuery}
		w.WriteHeader(http.StatusOK)
	})}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	auth := &proto.GateAuth{Header: "Authorization", Value: "Bearer ${T}"}
	badPaths := []string{
		"",
		"relative",
		"//accounts",
		"/accounts//list",
		"/./accounts",
		"/public/../admin",
		"/accounts?injected=1",
		"/accounts#/safe",
		`/accounts\admin`,
		"/accounts\x00",
		"/public/%2e%2e/admin",
		"/accounts%2fadmin",
		"/accounts%3finjected=1",
		"/accounts%23/safe",
		"/accounts%5cadmin",
		"/accounts/100%",
		"/accounts/%zz",
	}
	for _, bp := range badPaths {
		if _, err := relayToSocket(context.Background(), sock, "quota-x", auth, map[string]string{"T": "tok"},
			proto.GateRelayParams{Command: "quota-x", Method: "GET", Path: bp}); err == nil {
			t.Errorf("relayToSocket accepted invalid path %q", bp)
		}
	}
	select {
	case s := <-got:
		t.Fatalf("invalid path reached extension socket: %+v", s)
	default:
	}

	// Valid unescaped and already-percent-encoded paths (e.g. gateContextRead's url.PathEscape IDs)
	// must arrive cleanly without double-encoding or splitting.
	goodPaths := []struct {
		in          string
		query       string
		wantPath    string
		wantEscaped string
	}{
		{"/items/a b", "fresh=1", "/items/a b", "/items/a%20b"},
		{"/conversations/chat%5B1%5D", "", "/conversations/chat[1]", "/conversations/chat%5B1%5D"},
		{"/messages/msg%7B1%7D%7C2", "", "/messages/msg{1}|2", "/messages/msg%7B1%7D%7C2"},
		{"/items/a%20b", "k=v", "/items/a b", "/items/a%20b"},
		{"/items/a%2Bb", "", "/items/a+b", "/items/a%2Bb"},
	}
	for _, tc := range goodPaths {
		ans, err := relayToSocket(context.Background(), sock, "quota-x", auth, map[string]string{"T": "tok"},
			proto.GateRelayParams{Command: "quota-x", Method: "GET", Path: tc.in, Query: tc.query})
		if err != nil || ans.Status != http.StatusOK {
			t.Fatalf("valid path %q failed: status=%d err=%v", tc.in, ans.Status, err)
		}
		s := <-got
		want := seen{path: tc.wantPath, escaped: tc.wantEscaped, query: tc.query}
		if s != want {
			t.Fatalf("path %q: extension saw %+v, want %+v", tc.in, s, want)
		}
	}
}

func TestSearchAsCodeGateRelay(t *testing.T) {
	pkg := buildSearchAsCodeGatePackage(t)
	t.Setenv("HOME", t.TempDir())
	hub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/machines" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"machines":[]}`)
	}))
	t.Cleanup(hub.Close)

	const machine = "remote"
	h := newTestManager(t)
	h.cfg.Listen = strings.TrimPrefix(hub.URL, "http://")
	h.build.Number = 202612060812 // The first stable release with command gate relay.
	h.byID[machine] = newMachine(h, MachineConfig{ID: machine})
	h.store = newExtensionStore()
	startTestExtensions(t, h)
	installForTest(t, h, pkg)
	hp := h.extensions.get("search-as-code")
	if hp == nil || hp.proc == nil {
		t.Fatal("the search-as-code runtime was not started")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	cfg, err := h.assistantLark(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(cfg.Gates) != 1 {
		t.Fatalf("got %d assistant gates, want one", len(cfg.Gates))
	}
	g := cfg.Gates[0]
	if g.Command != "sac" || !g.Relay || g.BaseEnv != "SAC_BASE" || g.SocketEnv != "SAC_SOCKET" ||
		len(g.Secret) != 1 || g.Secret[0] != "SAC_TOKEN" || g.Auth != nil {
		t.Fatal("search-as-code did not publish the expected relayed gate")
	}
	if base, ok := g.Env[g.BaseEnv]; !ok || base != "" || g.Env[g.SocketEnv] != hp.socket || g.Env[g.Secret[0]] == "" {
		t.Fatal("credentials did not name the manager-started socket and token with an empty base")
	}
	_, _, gateFile := h.extensions.relayGate(g.Command)
	if gateFile == nil {
		t.Fatal("the manager could not resolve the relayed gate")
	}
	wantAuth := proto.GateAuth{Header: "Authorization", Value: "Bearer ${SAC_TOKEN}"}
	if auth := gateFile.RelayAuth(); auth == nil || *auth != wantAuth {
		t.Fatalf("unexpected relay auth template: %+v", auth)
	}
	remote := commandgate.ForOtherMachine(cfg)
	if len(remote.Gates) != 1 || remote.Gates[0].Env != nil || remote.Gates[0].Auth != nil {
		t.Fatal("a non-primary assistant must get the relay metadata without credentials")
	}
	larkgate.RelayGates(&remote)

	nodeConn, managerConn := net.Pipe()
	t.Cleanup(func() {
		_ = nodeConn.Close()
		_ = managerConn.Close()
	})
	nodePeer, managerPeer := rpc.New("node", nodeConn), rpc.New("manager", managerConn)
	var relayed atomic.Int32
	managerPeer.OnRequest = func(ctx context.Context, method string, raw json.RawMessage) (any, error) {
		if method != proto.MethodGateRelay {
			return nil, &rpc.Error{Code: "unknown_method", Message: method}
		}
		relayed.Add(1)
		return h.RelayGate(ctx, machine, raw)
	}
	go func() { _ = nodePeer.Serve(ctx, nodeConn) }()
	go func() { _ = managerPeer.Serve(ctx, managerConn) }()
	endpoint := &searchAsCodeGateEndpoint{peer: nodePeer}
	snapshot, _, _ := endpoint.policy.Publish(endpoint.policy.Snapshot(), remote, time.Now())
	proxy := (&larkgate.Gates{}).Use()
	t.Cleanup(proxy.Close)
	proxy.Serve(endpoint)
	const session = "assistant-session"
	base, release, err := proxy.OpenIn("sac", session, false, false)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	client := &http.Client{Timeout: 5 * time.Second}
	t.Cleanup(client.CloseIdleConnections)
	check := func(method, path string, wantStatus int, wantBody string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, base+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != wantStatus || !json.Valid(body) || !strings.Contains(string(body), wantBody) {
			t.Fatalf("%s %s: got %d %s, want %d with %q", method, path, resp.StatusCode, body, wantStatus, wantBody)
		}
	}
	approve := func(method, path, query string) {
		t.Helper()
		proxy.Issue(snapshot, session, []larkgate.LarkCall{{Gate: 0, Method: method, Path: path, Query: query}},
			proto.LarkLetThrough{Kind: proto.LarkThroughCard}, time.Now())
	}
	const (
		search  = "/search/hub/all/conversation"
		query   = "recipe=missing%2Btwo%20words"
		restore = "/restore/hub/fixture-entry"
	)
	check(http.MethodGet, "/machines", http.StatusOK, `"key":"hub"`)
	check(http.MethodGet, search+"?"+query, http.StatusForbidden, `"from":"persona gate"`)
	approve(http.MethodGet, search, query)
	check(http.MethodGet, search+"?recipe=changed", http.StatusForbidden, `"from":"persona gate"`)
	check(http.MethodGet, search+"?"+query, http.StatusBadRequest, "missing+two words")
	check(http.MethodGet, search+"?"+query, http.StatusForbidden, `"from":"persona gate"`)
	check(http.MethodPost, restore, http.StatusForbidden, `"from":"persona gate"`)
	approve(http.MethodPost, restore, "")
	check(http.MethodPost, restore, http.StatusConflict, `"code":"restore_failed"`)
	if got := relayed.Load(); got != 3 {
		t.Fatalf("manager got %d relay calls, want three accepted requests", got)
	}
}

func buildSearchAsCodeGatePackage(t *testing.T) string {
	t.Helper()
	source := filepath.Join("..", "..", "..", "extensions", "search-as-code")
	pkg := t.TempDir()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	binary := filepath.Join(pkg, "bin", "search-as-code-"+extension.Platform())
	build := exec.CommandContext(ctx, "go", "build", "-buildvcs=false", "-o", binary, ".")
	build.Dir = source
	build.Env = append(os.Environ(), "GOWORK=off")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("build search-as-code: %v\n%s", err, out)
	}
	raw, err := os.ReadFile(filepath.Join(source, extension.ManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]json.RawMessage
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	// This fixture runs the hub program only. The packaged node binaries for
	// other platforms are unnecessary for the assistant-to-manager relay.
	delete(manifest, "node")
	raw, err = json.Marshal(manifest)
	if err != nil {
		t.Fatal(err)
	}
	packaged, err := extension.PackagedManifest(raw, false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(pkg, extension.ManifestFile), packaged, 0o644); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{"assistant", "skills"} {
		if err := os.CopyFS(filepath.Join(pkg, dir), os.DirFS(filepath.Join(source, dir))); err != nil {
			t.Fatal(err)
		}
	}
	return pkg
}

type searchAsCodeGateEndpoint struct {
	policy execpolicy.PolicyStore
	peer   *rpc.Peer
}

func (e *searchAsCodeGateEndpoint) GatePolicy(context.Context, string) execpolicy.Snapshot {
	return e.policy.Snapshot()
}

func (e *searchAsCodeGateEndpoint) Policy() *execpolicy.PolicyStore { return &e.policy }
func (e *searchAsCodeGateEndpoint) Peer() *rpc.Peer                 { return e.peer }
func (*searchAsCodeGateEndpoint) ObserveTransport()                 {}
func (*searchAsCodeGateEndpoint) RemoteSession(string) bool         { return false }
func (*searchAsCodeGateEndpoint) TaintConfirms(string) bool         { return false }
func (*searchAsCodeGateEndpoint) Logf(string, ...any)               {}
func (*searchAsCodeGateEndpoint) ApproveLarkCLI(w http.ResponseWriter, r *http.Request, _ string, _, _ bool) {
	http.NotFound(w, r)
}

func (*searchAsCodeGateEndpoint) SpendBatch(context.Context, uint64, string, proto.CommandGate, larkgate.LarkCall) (proto.LarkLetThrough, bool) {
	return proto.LarkLetThrough{}, false
}
