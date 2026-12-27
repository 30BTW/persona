package main

import (
	"bufio"
	"context"
	"encoding/base64"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/extensions/persona-adb/internal/adbwire"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type fakeHubHarness struct {
	app    *hubApp
	calls  []adbwire.Call
	mu     sync.Mutex
	onCall func(ctx context.Context, call adbwire.Call) any
	close  func()
}

func newFakeHubHarness(t *testing.T, cfg hubConfig, onCall func(ctx context.Context, call adbwire.Call) any) *fakeHubHarness {
	t.Helper()
	h2pR, h2pW := io.Pipe()
	p2hR, p2hW := io.Pipe()

	ctx, cancel := context.WithCancel(context.Background())
	dataDir := t.TempDir()
	app := &hubApp{
		leases: newLeaseTable(),
		ledger: newWriteLedger(maxCompletedWriteIDs),
	}
	prog := ext.Program{
		ID:      about.ID,
		Version: about.Version,
		Init: func(ctx context.Context, in *ext.Init, hub *ext.Hub) (map[string]any, error) {
			app.mu.Lock()
			app.cfg = cfg
			app.hub = hub
			app.dataDir = dataDir
			app.audit = newAuditLog(dataDir)
			app.mu.Unlock()
			return nil, nil
		},
		Namespaces: map[string]ext.Handler{
			"connector": func(ctx context.Context, method string, params json.RawMessage) (any, error) {
				return app.handleConnector(ctx, method, params)
			},
		},
	}

	h := &fakeHubHarness{app: app, onCall: onCall}

	serveDone := make(chan error, 1)
	go func() {
		serveDone <- ext.Serve(ctx, h2pR, p2hW, prog)
	}()

	var wmu sync.Mutex
	writeLine := func(v any) {
		b, err := json.Marshal(v)
		if err != nil {
			return
		}
		b = append(b, '\n')
		wmu.Lock()
		_, _ = h2pW.Write(b)
		wmu.Unlock()
	}

	initDone := make(chan struct{})
	go func() {
		sc := bufio.NewScanner(p2hR)
		sc.Buffer(make([]byte, 0, 64<<10), 16<<20)
		for sc.Scan() {
			var msg struct {
				ID     string          `json:"id"`
				Method string          `json:"method"`
				Params json.RawMessage `json:"params"`
				Result json.RawMessage `json:"result"`
			}
			if json.Unmarshal(sc.Bytes(), &msg) != nil {
				continue
			}
			if msg.Method == "" {
				select {
				case <-initDone:
				default:
					close(initDone)
				}
				continue
			}
			if msg.Method == "nodes.call" {
				go func(id string, rawParams json.RawMessage) {
					var req nodeCallRequest
					_ = json.Unmarshal(rawParams, &req)
					h.mu.Lock()
					h.calls = append(h.calls, req.Params)
					fn := h.onCall
					h.mu.Unlock()
					var res any = adbwire.Result{OK: true}
					if fn != nil {
						res = fn(ctx, req.Params)
					}
					writeLine(struct {
						ID     string `json:"id"`
						Result any    `json:"result"`
					}{ID: id, Result: res})
				}(msg.ID, msg.Params)
			}
		}
	}()

	writeLine(struct {
		ID     string                `json:"id"`
		Method string                `json:"method"`
		Params wire.InitializeParams `json:"params"`
	}{
		ID:     "1",
		Method: wire.MethodInitialize,
		Params: wire.InitializeParams{Protocol: ext.Protocol},
	})
	<-initDone

	h.close = func() {
		cancel()
		_ = h2pW.Close()
		_ = p2hR.Close()
		<-serveDone
	}
	t.Cleanup(h.close)
	return h
}

func boolPtr(b bool) *bool { return &b }

func TestSwipeAcceptsX1Y1AndLegacyXY(t *testing.T) {
	h := newFakeHubHarness(t, hubConfig{
		Machines:            []string{"m1"},
		RequireConfirmation: boolPtr(false),
	}, func(ctx context.Context, call adbwire.Call) any {
		return adbwire.Result{OK: true}
	})

	// Schema-compliant x1/y1.
	if _, err := h.app.callTool(context.Background(), "personaadb_swipe", json.RawMessage(`{"serial":"s1","x1":500,"y1":1500,"x2":500,"y2":400,"duration_ms":300}`), true); err != nil {
		t.Fatalf("swipe x1/y1: %v", err)
	}
	// Legacy x/y compatibility.
	if _, err := h.app.callTool(context.Background(), "personaadb_swipe", json.RawMessage(`{"serial":"s1","x":10,"y":20,"x2":30,"y2":40}`), true); err != nil {
		t.Fatalf("swipe legacy x/y: %v", err)
	}
	// Negative or conflicting coordinates rejected before reaching node.
	for _, raw := range []string{
		`{"serial":"s1","x1":-1,"y1":0,"x2":10,"y2":10}`,
		`{"serial":"s1","x1":10,"x":20,"y1":0,"x2":10,"y2":10}`,
		`{"serial":"s1","x2":10,"y2":10}`,
	} {
		out, err := h.app.callTool(context.Background(), "personaadb_swipe", json.RawMessage(raw), true)
		if err != nil {
			t.Fatalf("unexpected err for %s: %v", raw, err)
		}
		var r adbwire.Result
		if err := json.Unmarshal([]byte(out), &r); err != nil || r.OK || r.Error != "bad_args" {
			t.Errorf("swipe(%s) = %s, want bad_args", raw, out)
		}
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	if len(h.calls) != 2 {
		t.Fatalf("got %d node calls, want 2", len(h.calls))
	}
	if h.calls[0].X != 500 || h.calls[0].Y != 1500 || h.calls[0].X2 != 500 || h.calls[0].Y2 != 400 {
		t.Fatalf("first swipe call wrong: %+v", h.calls[0])
	}
	if h.calls[1].X != 10 || h.calls[1].Y != 20 || h.calls[1].X2 != 30 || h.calls[1].Y2 != 40 {
		t.Fatalf("second swipe call wrong: %+v", h.calls[1])
	}
}

func TestDescribeActionMatchesExecutedShellArgs(t *testing.T) {
	h := newFakeHubHarness(t, hubConfig{Machines: []string{"m1"}}, func(ctx context.Context, call adbwire.Call) any {
		return adbwire.Result{OK: true}
	})

	// Conflicting command vs argv must fail closed in both describeAction and runShell.
	conflict := json.RawMessage(`{"command":"echo safe","argv":["pm","uninstall","com.bank"]}`)
	if desc, err := h.app.describeAction(context.Background(), "personaadb_shell", conflict); err == nil {
		t.Fatalf("expected conflict error in describeAction, got %+v", desc)
	}
	out, err := h.app.callTool(context.Background(), "personaadb_shell", conflict, true)
	if err != nil {
		t.Fatalf("unexpected err: %v", err)
	}
	var res adbwire.Result
	if json.Unmarshal([]byte(out), &res) != nil || res.OK || res.Error != "bad_args" {
		t.Fatalf("expected bad_args for conflicting shell args, got %s", out)
	}

	// argv-only must classify and display the exact command on the approval card.
	argvOnly := json.RawMessage(`{"argv":["pm","uninstall","com.bank"]}`)
	desc, err := h.app.describeAction(context.Background(), "personaadb_shell", argvOnly)
	if err != nil {
		t.Fatalf("describeAction argv-only: %v", err)
	}
	if !strings.Contains(desc.Summary, "pm uninstall com.bank") {
		t.Fatalf("approval summary missing argv command: %q", desc.Summary)
	}
	if len(desc.Categories) != 1 || desc.Categories[0] != "uninstall" {
		t.Fatalf("unexpected categories: %v", desc.Categories)
	}

	// Matching command + argv is accepted.
	matching := json.RawMessage(`{"command":"pm list packages","argv":["pm","list","packages"]}`)
	if desc, err := h.app.describeAction(context.Background(), "personaadb_shell", matching); err != nil || !strings.Contains(desc.Summary, "pm list packages") {
		t.Fatalf("matching command/argv failed: %+v %v", desc, err)
	}

	// Unknown or read-only tools rejected in describeAction and doAction.
	for _, badTool := range []string{"", "personaadb_devices", "personaadb_unknown"} {
		if _, err := h.app.describeAction(context.Background(), badTool, json.RawMessage(`{}`)); err == nil {
			t.Errorf("describeAction(%q) succeeded, want error", badTool)
		}
		if _, err := h.app.doAction(context.Background(), "req-x", badTool, json.RawMessage(`{}`)); err == nil {
			t.Errorf("doAction(%q) succeeded, want error", badTool)
		}
	}
}

func TestDisconnectRejectsInjectionAndRevokesInFlightLease(t *testing.T) {
	inFlight := make(chan struct{})
	nodeUnblock := make(chan struct{})
	var once sync.Once
	h := newFakeHubHarness(t, hubConfig{
		Machines:            []string{"m1"},
		RequireConfirmation: boolPtr(false),
	}, func(ctx context.Context, call adbwire.Call) any {
		if call.Op == "tap" {
			once.Do(func() { close(inFlight) })
			<-nodeUnblock
		}
		return adbwire.Result{OK: true}
	})

	// Shell injection via disconnect serial must never reach the node.
	out, err := h.app.callTool(context.Background(), "personaadb_disconnect", json.RawMessage(`{"serial":"192.0.2.1:5555; rm -rf /sdcard"}`), true)
	if err != nil {
		t.Fatalf("disconnect bad serial err: %v", err)
	}
	var badRes adbwire.Result
	if json.Unmarshal([]byte(out), &badRes) != nil || badRes.OK || badRes.Error != "bad_args" {
		t.Fatalf("expected bad_args, got %s", out)
	}
	h.mu.Lock()
	if len(h.calls) != 0 {
		h.mu.Unlock()
		t.Fatalf("injected disconnect serial reached node: %+v", h.calls[0])
	}
	h.mu.Unlock()

	// Start an in-flight write on 192.0.2.5:37123 and also hold a separate lease on emulator-5554.
	if !h.app.leaseTable().acquire("emulator-5554", "other-owner") {
		t.Fatal("failed to acquire unrelated lease")
	}
	tapDone := make(chan string, 1)
	go func() {
		resText, _ := h.app.callTool(context.Background(), "personaadb_tap", json.RawMessage(`{"serial":"192.0.2.5:37123","x":1,"y":2}`), true)
		tapDone <- resText
	}()
	<-inFlight

	// Targeted disconnect sends host Op="disconnect" with Address and cancels the in-flight tap.
	if _, err := h.app.callTool(context.Background(), "personaadb_disconnect", json.RawMessage(`{"serial":"192.0.2.5:37123"}`), true); err != nil {
		t.Fatalf("targeted disconnect failed: %v", err)
	}
	select {
	case tapText := <-tapDone:
		var tapRes adbwire.Result
		if json.Unmarshal([]byte(tapText), &tapRes) != nil || tapRes.OK || tapRes.Error != "lease_revoked" {
			t.Fatalf("expected lease_revoked for interrupted tap, got %s", tapText)
		}
	case <-time.After(2 * time.Second):
		close(nodeUnblock)
		t.Fatal("in-flight tap did not observe lease revocation cancel")
	}
	close(nodeUnblock)

	// Unrelated serial lease must remain intact after targeted disconnect.
	if h.app.leaseTable().acquire("emulator-5554", "intruder") {
		t.Fatal("targeted disconnect wrongly revoked unrelated serial lease")
	}
	// Verify node saw Op=disconnect (never Op=shell).
	h.mu.Lock()
	defer h.mu.Unlock()
	foundDisconnect := false
	for _, c := range h.calls {
		if c.Op == "shell" {
			t.Fatalf("disconnect must never invoke Op=shell: %+v", c)
		}
		if c.Op == "disconnect" && c.Address == "192.0.2.5:37123" {
			foundDisconnect = true
		}
	}
	if !foundDisconnect {
		t.Fatalf("expected Op=disconnect with Address=192.0.2.5:37123, got %+v", h.calls)
	}
}

func TestActionsDoIdempotencyConcurrentJoinAndMismatch(t *testing.T) {
	var runs atomic.Int32
	started := make(chan struct{})
	release := make(chan struct{})
	h := newFakeHubHarness(t, hubConfig{Machines: []string{"m1"}}, func(ctx context.Context, call adbwire.Call) any {
		if runs.Add(1) == 1 {
			close(started)
			<-release
		}
		return adbwire.Result{OK: true, Stdout: "done"}
	})
	raw := json.RawMessage(`{"name":"personaadb_tap","request_id":"req-123","args":{"serial":"s1","x":10,"y":20}}`)

	var wg sync.WaitGroup
	results := make([]doActionResult, 2)
	errs := make([]error, 2)
	wg.Add(1)
	go func() {
		defer wg.Done()
		r, err := h.app.handleConnector(context.Background(), "actions.do", raw)
		if err == nil {
			results[0] = r.(doActionResult)
		}
		errs[0] = err
	}()
	<-started

	// Concurrent duplicate joins in-flight run without double execution.
	wg.Add(1)
	go func() {
		defer wg.Done()
		r, err := h.app.handleConnector(context.Background(), "actions.do", raw)
		if err == nil {
			results[1] = r.(doActionResult)
		}
		errs[1] = err
	}()

	// A third duplicate whose caller cancels must unblock immediately without disturbing run 1.
	cctx, ccancel := context.WithCancel(context.Background())
	ccancel()
	if _, err := h.app.handleConnector(cctx, "actions.do", raw); err == nil {
		t.Fatal("pre-canceled duplicate should return context error")
	}

	close(release)
	wg.Wait()
	if errs[0] != nil || errs[1] != nil {
		t.Fatalf("concurrent actions.do errors: %v, %v", errs[0], errs[1])
	}
	if results[0] != results[1] {
		t.Fatalf("joined result mismatch: %+v vs %+v", results[0], results[1])
	}

	// Sequential replay returns cached outcome without re-running.
	if _, err := h.app.handleConnector(context.Background(), "actions.do", raw); err != nil {
		t.Fatalf("replay actions.do: %v", err)
	}
	if got := runs.Load(); got != 1 {
		t.Fatalf("actions.do executed %d times for same request_id, want 1", got)
	}

	// Reusing the same request_id with different args fails closed.
	tampered := json.RawMessage(`{"name":"personaadb_tap","request_id":"req-123","args":{"serial":"s1","x":99,"y":99}}`)
	if _, err := h.app.handleConnector(context.Background(), "actions.do", tampered); err == nil {
		t.Fatal("reusing request_id with different args must fail closed")
	}
}

func TestAuthorizeSerialAllowlistAndValidation(t *testing.T) {
	h := newFakeHubHarness(t, hubConfig{
		Machines:       []string{"m1"},
		AllowedSerials: []string{"  DEV_A  "},
	}, func(ctx context.Context, call adbwire.Call) any {
		return adbwire.DevicesResult{
			Result: adbwire.Result{OK: true},
			Devices: []adbwire.Device{
				{Serial: "DEV_A", State: "device"},
				{Serial: "DEV_B", State: "device"},
			},
		}
	})
	got, err := h.app.authorizeSerial(context.Background(), "")
	if err != nil || got != "DEV_A" {
		t.Fatalf("authorizeSerial with allowlist got (%q, %v), want (DEV_A, nil)", got, err)
	}
	if _, err := h.app.authorizeSerial(context.Background(), "DEV_B"); err == nil {
		t.Fatal("disallowed serial DEV_B must be rejected")
	}
	if _, err := h.app.authorizeSerial(context.Background(), "-H"); err == nil {
		t.Fatal("flag-like serial -H must be rejected")
	}
}

func TestAuditRedactionRotationSymlinkAndMetadata(t *testing.T) {
	h := newFakeHubHarness(t, hubConfig{
		Machines:            []string{"m1"},
		RequireConfirmation: boolPtr(false),
	}, func(ctx context.Context, call adbwire.Call) any {
		if call.Op == "devices" {
			return adbwire.DevicesResult{
				Result:  adbwire.Result{OK: true},
				Devices: []adbwire.Device{{Serial: "RESOLVED_1", State: "device"}},
			}
		}
		return adbwire.Result{OK: true}
	})

	// Secrets must be redacted while safe commands like `pwd && ls` stay readable.
	_, err := h.app.callTool(context.Background(), "personaadb_shell", json.RawMessage(`{"command":"curl -H 'Authorization: Bearer tok_secret_999' -H 'X-Api-Key: k_secret' https://alice:pw_secret_888@example.com --password=my_pw && pwd && ls"}`), true)
	if err != nil {
		t.Fatalf("shell call: %v", err)
	}
	rawLog, err := os.ReadFile(h.app.audit.path)
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	for _, secret := range []string{"tok_secret_999", "pw_secret_888", "k_secret", "my_pw"} {
		if strings.Contains(string(rawLog), secret) {
			t.Fatalf("audit log leaked secret %q: %s", secret, string(rawLog))
		}
	}
	entries := h.app.audit.tail(10)
	if len(entries) != 1 || entries[0].Machine != "m1" || entries[0].Serial != "RESOLVED_1" || !entries[0].OK {
		t.Fatalf("audit metadata wrong: %+v", entries)
	}
	if len(entries[0].Argv) < 2 || !strings.Contains(entries[0].Argv[1], "pwd && ls") {
		t.Fatalf("safe command `pwd && ls` was over-redacted: %+v", entries[0].Argv)
	}

	// Failed doctor must record OK=false in audit log.
	hNoMach := newFakeHubHarness(t, hubConfig{}, nil)
	_, err = hNoMach.app.callTool(context.Background(), "personaadb_doctor", json.RawMessage(`{}`), false)
	if err != nil {
		t.Fatalf("doctor: %v", err)
	}
	if docRecs := hNoMach.app.audit.tail(5); len(docRecs) != 1 || docRecs[0].OK {
		t.Fatalf("unconfigured doctor should audit OK=false, got %+v", docRecs)
	}

	// Symlink audit target must not be written through.
	dir := t.TempDir()
	victim := filepath.Join(dir, "victim.txt")
	if err := os.WriteFile(victim, []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	auditDir := filepath.Join(dir, "audit")
	if err := os.MkdirAll(auditDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, filepath.Join(auditDir, "persona-adb.jsonl")); err != nil {
		t.Fatal(err)
	}
	al := newAuditLog(dir)
	al.append(auditEntry{Time: nowRFC3339(), Tool: "personaadb_devices", OK: true})
	after, _ := os.ReadFile(victim)
	if string(after) != "original" {
		t.Fatalf("auditLog.append wrote through symlink into victim file: %q", string(after))
	}

	// Rotation bounds active file size and tail seamlessly spans .1 + current.
	rotDir := t.TempDir()
	rot := newAuditLog(rotDir)
	rot.maxBytes = 400
	for i := 0; i < 12; i++ {
		rot.append(auditEntry{
			Time: nowRFC3339(),
			Tool: "personaadb_shell",
			Op:   "shell",
			Argv: []string{"shell", strings.Repeat("x", 60)},
			OK:   true,
		})
	}
	if _, err := os.Stat(rot.path + ".1"); err != nil {
		t.Fatalf("expected rotated backup .1 file: %v", err)
	}
	tailed := rot.tail(8)
	if len(tailed) < 4 {
		t.Fatalf("expected tail to span backup + current files, got %d records", len(tailed))
	}
}

func TestScreenshotAtomicUniqueAndUTF8Helpers(t *testing.T) {
	validPNG := []byte("\x89PNG\r\n\x1a\n\x00\x00\x00\rIHDR\x00\x00\x00\x01")
	b64PNG := base64.StdEncoding.EncodeToString(validPNG)
	h := newFakeHubHarness(t, hubConfig{Machines: []string{"m1"}}, func(ctx context.Context, call adbwire.Call) any {
		if call.Op == "screenshot" {
			return adbwire.Result{OK: true, DataB64: b64PNG, DataKind: "png"}
		}
		return adbwire.Result{OK: true}
	})

	paths := make([]string, 4)
	var wg sync.WaitGroup
	for i := range paths {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			out, err := h.app.callTool(context.Background(), "personaadb_screenshot", json.RawMessage(`{"serial":"s1"}`), false)
			if err != nil {
				t.Errorf("screenshot %d err: %v", idx, err)
				return
			}
			var sr screenshotResult
			if err := json.Unmarshal([]byte(out), &sr); err != nil || !sr.OK || sr.Path == "" {
				t.Errorf("screenshot %d bad result: %s", idx, out)
				return
			}
			paths[idx] = sr.Path
		}(i)
	}
	wg.Wait()
	seen := map[string]bool{}
	for _, p := range paths {
		if p == "" || seen[p] {
			t.Fatalf("concurrent screenshots collided or failed: %v", paths)
		}
		seen[p] = true
		fi, err := os.Stat(p)
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("screenshot file %q stat/mode wrong: %v", p, err)
		}
	}

	if !utf8.ValidString(clipForModel("你好世界测试", 4)) {
		t.Fatalf("clipForModel split multi-byte UTF-8 rune")
	}
	if sanitize("..") != "nodefault" || sanitize("...") != "nodefault" {
		t.Fatalf("sanitize dot-only failed: %q %q", sanitize(".."), sanitize("..."))
	}
}

func TestNodeProgramConcurrencyAndConfigValidation(t *testing.T) {
	prog := nodeProgram()
	if _, err := prog.Init(context.Background(), nil, nil); err != nil {
		t.Fatalf("nil Init failed: %v", err)
	}
	badInit := &ext.Init{InitializeParams: wire.InitializeParams{Config: json.RawMessage(`{"adb_path":"/bin/adb\n--evil"}`)}}
	if _, err := prog.Init(context.Background(), badInit, nil); err == nil {
		t.Fatal("expected control-char adb_path to fail Init")
	}
	badJSON := &ext.Init{InitializeParams: wire.InitializeParams{Config: json.RawMessage(`{"adb_path":123}`)}}
	if _, err := prog.Init(context.Background(), badJSON, nil); err == nil {
		t.Fatal("expected invalid config JSON to fail Init")
	}

	// Concurrent Init + connector calls must be race-free.
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			<-start
			if id%2 == 0 {
				_, _ = prog.Init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{Config: json.RawMessage(`{}`)}}, nil)
			} else {
				_, _ = prog.Namespaces["connector"](context.Background(), "ping", nil)
			}
		}(i)
	}
	close(start)
	wg.Wait()
}

func TestStrictArgsDecodingAndConfigClamping(t *testing.T) {
	for _, bad := range []string{`null`, `[]`, `{"unknown_field":1}`, `{"serial":"s1"} {"extra":2}`} {
		if _, err := parseArgs(json.RawMessage(bad)); err == nil {
			t.Errorf("parseArgs(%s) succeeded, want error", bad)
		}
	}
	if got := (hubConfig{CommandTimeoutSeconds: 0}).timeoutS(); got != 30 {
		t.Errorf("default timeoutS = %d, want 30", got)
	}
	if got := (hubConfig{CommandTimeoutSeconds: 1}).timeoutS(); got != 5 {
		t.Errorf("min clamped timeoutS = %d, want 5", got)
	}
	if got := (hubConfig{CommandTimeoutSeconds: 999}).timeoutS(); got != 120 {
		t.Errorf("max clamped timeoutS = %d, want 120", got)
	}

	// routeCall without machine must populate Error="no_machine".
	app := &hubApp{leases: newLeaseTable()}
	out, err := app.callTool(context.Background(), "personaadb_shell", json.RawMessage(`{"command":"echo hi"}`), true)
	if err != nil {
		t.Fatalf("callTool no_machine err: %v", err)
	}
	var res adbwire.Result
	if json.Unmarshal([]byte(out), &res) != nil || res.OK || res.Error != "no_machine" {
		t.Fatalf("expected no_machine error, got %s", out)
	}
}

func TestLeaseKeeperRenewsAcrossTTLBoundary(t *testing.T) {
	// Verify that an active write's lease is renewed beyond a single TTL window
	// without wall-clock sleeps: observe renewal via an atomic counter on a custom clock.
	var clockMu sync.Mutex
	curTime := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)
	renewed := make(chan struct{}, 1)
	var renewCount atomic.Int32

	lt := newLeaseTable()
	lt.ttl = 100 * time.Millisecond
	lt.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return curTime
	}

	inFlight := make(chan struct{})
	release := make(chan struct{})
	h := newFakeHubHarness(t, hubConfig{
		Machines:            []string{"m1"},
		RequireConfirmation: boolPtr(false),
	}, func(ctx context.Context, call adbwire.Call) any {
		close(inFlight)
		<-release
		return adbwire.Result{OK: true}
	})
	h.app.mu.Lock()
	h.app.leases = lt
	h.app.renewEvery = 5 * time.Millisecond
	h.app.mu.Unlock()

	origNow := lt.now
	lt.now = func() time.Time {
		_ = origNow()
		// Advance virtual time slightly on each check; after renewal extends expires,
		// signal the test once expires moves past initial t0+ttl.
		clockMu.Lock()
		if curTime.Sub(time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)) < 150*time.Millisecond {
			curTime = curTime.Add(15 * time.Millisecond)
		}
		if curTime.Sub(time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)) >= 120*time.Millisecond {
			if renewCount.Add(1) == 1 {
				select {
				case renewed <- struct{}{}:
				default:
				}
			}
		}
		res := curTime
		clockMu.Unlock()
		return res
	}

	done := make(chan error, 1)
	go func() {
		_, err := h.app.callTool(context.Background(), "personaadb_tap", json.RawMessage(`{"serial":"s1","x":1,"y":2}`), true)
		done <- err
	}()
	<-inFlight
	select {
	case <-renewed:
	case <-time.After(2 * time.Second):
		close(release)
		t.Fatal("lease keeper did not renew lease past original TTL")
	}

	// Past original 100ms TTL, another caller must still be rejected as busy.
	if lt.acquire("s1", "intruder") {
		close(release)
		t.Fatal("intruder acquired lease despite active lease keeper renewal")
	}

	close(release)
	if err := <-done; err != nil {
		t.Fatalf("tap failed: %v", err)
	}
	// After release, serial is immediately available again.
	if !lt.acquire("s1", "next-caller") {
		t.Fatal("serial not released after write finished")
	}
}
