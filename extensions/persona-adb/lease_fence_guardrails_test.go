package main

import (
	"context"
	"encoding/json"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-adb/internal/adbwire"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestDisconnectImmediatelyRevokesAndFencesConcurrentWrites(t *testing.T) {
	tapStarted := make(chan struct{})
	tapRelease := make(chan struct{})
	discStarted := make(chan struct{})
	discRelease := make(chan struct{})
	var tapOnce, discOnce sync.Once

	h := newFakeHubHarness(t, hubConfig{
		Machines:            []string{"m1"},
		RequireConfirmation: boolPtr(false),
	}, func(ctx context.Context, call adbwire.Call) any {
		switch call.Op {
		case "tap":
			if call.Serial == "192.0.2.10:5555" {
				tapOnce.Do(func() { close(tapStarted) })
				<-tapRelease
			}
			return adbwire.Result{OK: true, Stdout: "tap-ok"}
		case "disconnect":
			discOnce.Do(func() { close(discStarted) })
			<-discRelease
			return adbwire.Result{OK: true, Stdout: "disconnected"}
		default:
			return adbwire.Result{OK: true}
		}
	})
	defer func() {
		select {
		case <-tapRelease:
		default:
			close(tapRelease)
		}
		select {
		case <-discRelease:
		default:
			close(discRelease)
		}
	}()

	tapResCh := make(chan string, 1)
	go func() {
		out, _ := h.app.callTool(context.Background(), "personaadb_tap", json.RawMessage(`{"serial":"192.0.2.10:5555","x":1,"y":2}`), true)
		tapResCh <- out
	}()
	<-tapStarted

	discResCh := make(chan string, 1)
	go func() {
		out, _ := h.app.callTool(context.Background(), "personaadb_disconnect", json.RawMessage(`{"serial":"192.0.2.10:5555"}`), true)
		discResCh <- out
	}()
	<-discStarted

	// In-flight write must observe lease_revoked BEFORE remote disconnect returns.
	select {
	case out := <-tapResCh:
		var r adbwire.Result
		if err := json.Unmarshal([]byte(out), &r); err != nil || r.OK || r.Error != "lease_revoked" {
			t.Fatalf("interrupted tap = %s, want lease_revoked", out)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("disconnect did not immediately cancel in-flight write before RPC returned")
	}

	// While targeted disconnect is in flight, new writes and connects on the
	// disconnecting serial must fail closed with device_busy.
	for _, tc := range []struct {
		tool string
		args string
	}{
		{"personaadb_tap", `{"serial":"192.0.2.10:5555","x":3,"y":4}`},
		{"personaadb_connect", `{"address":"192.0.2.10:5555"}`},
	} {
		out, err := h.app.callTool(context.Background(), tc.tool, json.RawMessage(tc.args), true)
		if err != nil {
			t.Fatalf("%s during drain err: %v", tc.tool, err)
		}
		var r adbwire.Result
		if err := json.Unmarshal([]byte(out), &r); err != nil || r.OK || r.Error != "device_busy" {
			t.Fatalf("%s during targeted disconnect = %s, want device_busy", tc.tool, out)
		}
	}

	// Unrelated serial remains unaffected during targeted disconnect.
	otherOut, err := h.app.callTool(context.Background(), "personaadb_tap", json.RawMessage(`{"serial":"192.0.2.11:5555","x":5,"y":6}`), true)
	if err != nil {
		t.Fatalf("unrelated serial tap err: %v", err)
	}
	var otherR adbwire.Result
	if err := json.Unmarshal([]byte(otherOut), &otherR); err != nil || !otherR.OK {
		t.Fatalf("unrelated serial tap = %s, want OK", otherOut)
	}

	close(discRelease)
	close(tapRelease)

	discOut := <-discResCh
	var discR adbwire.Result
	if err := json.Unmarshal([]byte(discOut), &discR); err != nil || !discR.OK {
		t.Fatalf("disconnect result = %s, want OK", discOut)
	}

	// After disconnect finishes, the serial can be leased again.
	afterOut, err := h.app.callTool(context.Background(), "personaadb_tap", json.RawMessage(`{"serial":"192.0.2.10:5555","x":7,"y":8}`), true)
	if err != nil {
		t.Fatalf("post-disconnect tap err: %v", err)
	}
	var afterR adbwire.Result
	if err := json.Unmarshal([]byte(afterOut), &afterR); err != nil || !afterR.OK {
		t.Fatalf("post-disconnect tap = %s, want OK", afterOut)
	}
}

func TestGlobalDisconnectFencesAllSerialsUntilComplete(t *testing.T) {
	tap1Started := make(chan struct{})
	tap2Started := make(chan struct{})
	tapRelease := make(chan struct{})
	discStarted := make(chan struct{})
	discRelease := make(chan struct{})
	var o1, o2, od sync.Once

	h := newFakeHubHarness(t, hubConfig{
		Machines:            []string{"m1"},
		RequireConfirmation: boolPtr(false),
	}, func(ctx context.Context, call adbwire.Call) any {
		switch call.Op {
		case "tap":
			switch call.Serial {
			case "192.0.2.20:5555":
				o1.Do(func() { close(tap1Started) })
				<-tapRelease
			case "192.0.2.21:5555":
				o2.Do(func() { close(tap2Started) })
				<-tapRelease
			}
			return adbwire.Result{OK: true}
		case "disconnect":
			od.Do(func() { close(discStarted) })
			<-discRelease
			return adbwire.Result{OK: true}
		default:
			return adbwire.Result{OK: true}
		}
	})
	defer func() {
		select {
		case <-tapRelease:
		default:
			close(tapRelease)
		}
		select {
		case <-discRelease:
		default:
			close(discRelease)
		}
	}()

	res1 := make(chan string, 1)
	res2 := make(chan string, 1)
	go func() {
		out, _ := h.app.callTool(context.Background(), "personaadb_tap", json.RawMessage(`{"serial":"192.0.2.20:5555","x":1,"y":1}`), true)
		res1 <- out
	}()
	go func() {
		out, _ := h.app.callTool(context.Background(), "personaadb_tap", json.RawMessage(`{"serial":"192.0.2.21:5555","x":1,"y":1}`), true)
		res2 <- out
	}()
	<-tap1Started
	<-tap2Started

	discDone := make(chan string, 1)
	go func() {
		out, _ := h.app.callTool(context.Background(), "personaadb_disconnect", json.RawMessage(`{}`), true)
		discDone <- out
	}()
	<-discStarted

	// Both active writes must be revoked before global disconnect RPC returns.
	for i, ch := range []chan string{res1, res2} {
		select {
		case out := <-ch:
			var r adbwire.Result
			if err := json.Unmarshal([]byte(out), &r); err != nil || r.OK || r.Error != "lease_revoked" {
				t.Fatalf("holder %d = %s, want lease_revoked", i+1, out)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("holder %d not revoked immediately by global disconnect", i+1)
		}
	}

	// Any third serial must also be blocked while global disconnect drains.
	blockedOut, err := h.app.callTool(context.Background(), "personaadb_tap", json.RawMessage(`{"serial":"192.0.2.22:5555","x":1,"y":1}`), true)
	if err != nil {
		t.Fatalf("blocked tap err: %v", err)
	}
	var blockedR adbwire.Result
	if err := json.Unmarshal([]byte(blockedOut), &blockedR); err != nil || blockedR.OK || blockedR.Error != "device_busy" {
		t.Fatalf("third serial during global disconnect = %s, want device_busy", blockedOut)
	}

	close(discRelease)
	close(tapRelease)
	<-discDone

	afterOut, err := h.app.callTool(context.Background(), "personaadb_tap", json.RawMessage(`{"serial":"192.0.2.22:5555","x":1,"y":1}`), true)
	if err != nil {
		t.Fatalf("post-global-disconnect tap err: %v", err)
	}
	var afterR adbwire.Result
	if err := json.Unmarshal([]byte(afterOut), &afterR); err != nil || !afterR.OK {
		t.Fatalf("post-global-disconnect tap = %s, want OK", afterOut)
	}
}

func TestConnectSerializedByLeaseRevokedByDisconnectAndAudited(t *testing.T) {
	connStarted := make(chan struct{})
	connRelease := make(chan struct{})
	var connOnce sync.Once

	h := newFakeHubHarness(t, hubConfig{
		Machines:            []string{"m1"},
		RequireConfirmation: boolPtr(false),
	}, func(ctx context.Context, call adbwire.Call) any {
		if call.Op == "connect" {
			connOnce.Do(func() { close(connStarted) })
			<-connRelease
		}
		return adbwire.Result{OK: true, Stdout: "connected"}
	})
	defer func() {
		select {
		case <-connRelease:
		default:
			close(connRelease)
		}
	}()

	firstCh := make(chan string, 1)
	go func() {
		out, _ := h.app.callTool(context.Background(), "personaadb_connect", json.RawMessage(`{"address":"192.0.2.30:5555"}`), true)
		firstCh <- out
	}()
	<-connStarted

	// Concurrent connect and tap on the same endpoint must fail closed with device_busy.
	for _, tc := range []struct {
		tool string
		args string
	}{
		{"personaadb_connect", `{"address":"192.0.2.30:5555"}`},
		{"personaadb_tap", `{"serial":"192.0.2.30:5555","x":1,"y":2}`},
	} {
		out, err := h.app.callTool(context.Background(), tc.tool, json.RawMessage(tc.args), true)
		if err != nil {
			t.Fatalf("%s err: %v", tc.tool, err)
		}
		var r adbwire.Result
		if err := json.Unmarshal([]byte(out), &r); err != nil || r.OK || r.Error != "device_busy" {
			t.Fatalf("%s while connect in flight = %s, want device_busy", tc.tool, out)
		}
	}

	// Targeted disconnect cancels the in-flight connect immediately.
	if _, err := h.app.callTool(context.Background(), "personaadb_disconnect", json.RawMessage(`{"serial":"192.0.2.30:5555"}`), true); err != nil {
		t.Fatalf("disconnect err: %v", err)
	}
	select {
	case out := <-firstCh:
		var r adbwire.Result
		if err := json.Unmarshal([]byte(out), &r); err != nil || r.OK || r.Error != "lease_revoked" {
			t.Fatalf("interrupted connect = %s, want lease_revoked", out)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("in-flight connect was not canceled by disconnect")
	}
	close(connRelease)

	// Audit entries for personaadb_connect must record the validated endpoint in Serial.
	recs := h.app.audit.tail(10)
	foundConnectSerial := false
	for _, rec := range recs {
		if rec.Tool == "personaadb_connect" && rec.Serial == "192.0.2.30:5555" {
			foundConnectSerial = true
			break
		}
	}
	if !foundConnectSerial {
		t.Fatalf("audit records missing serial for personaadb_connect: %+v", recs)
	}
}

func TestAllowedSerialsEnforcedOnConnectDisconnectAndDescribeAction(t *testing.T) {
	h := newFakeHubHarness(t, hubConfig{
		Machines:            []string{"m1"},
		AllowedSerials:      []string{"192.0.2.1:5555", "DEV_USB"},
		RequireConfirmation: boolPtr(false),
	}, func(ctx context.Context, call adbwire.Call) any {
		return adbwire.Result{OK: true, Stdout: "ok:" + call.Address}
	})

	// Disallowed connect and targeted disconnect must fail closed before reaching node.
	for _, tc := range []struct {
		tool string
		args string
	}{
		{"personaadb_connect", `{"address":"192.0.2.99:5555"}`},
		{"personaadb_disconnect", `{"serial":"192.0.2.99:5555"}`},
	} {
		if _, err := h.app.describeAction(context.Background(), tc.tool, json.RawMessage(tc.args)); err == nil {
			t.Fatalf("describeAction(%s, %s) succeeded for disallowed endpoint", tc.tool, tc.args)
		}
		out, err := h.app.callTool(context.Background(), tc.tool, json.RawMessage(tc.args), true)
		if err != nil {
			t.Fatalf("%s err: %v", tc.tool, err)
		}
		var r adbwire.Result
		if err := json.Unmarshal([]byte(out), &r); err != nil || r.OK || r.Error != "device_error" {
			t.Fatalf("%s disallowed = %s, want device_error", tc.tool, out)
		}
	}

	// describeAction also rejects disallowed explicit serials on other write tools.
	if _, err := h.app.describeAction(context.Background(), "personaadb_tap", json.RawMessage(`{"serial":"DEV_OTHER","x":1,"y":2}`)); err == nil {
		t.Fatal("describeAction(tap) allowed serial outside allowed_serials")
	}
	if _, err := h.app.describeAction(context.Background(), "personaadb_shell", json.RawMessage(`{"serial":"-H","command":"id"}`)); err == nil {
		t.Fatal("describeAction(shell) accepted flag-like serial")
	}

	h.mu.Lock()
	if len(h.calls) != 0 {
		h.mu.Unlock()
		t.Fatalf("disallowed calls reached node: %+v", h.calls)
	}
	h.mu.Unlock()

	// Allowed connect succeeds.
	okOut, err := h.app.callTool(context.Background(), "personaadb_connect", json.RawMessage(`{"address":"192.0.2.1:5555"}`), true)
	if err != nil {
		t.Fatalf("allowed connect err: %v", err)
	}
	var okR adbwire.Result
	if err := json.Unmarshal([]byte(okOut), &okR); err != nil || !okR.OK {
		t.Fatalf("allowed connect = %s, want OK", okOut)
	}

	// Global disconnect under allowed_serials only disconnects allowed wireless
	// endpoints (never wildcard empty-address disconnect) and revokes all leases.
	if !h.app.leaseTable().acquire("DEV_USB", "usb-holder") {
		t.Fatal("acquire DEV_USB failed")
	}
	gOut, err := h.app.callTool(context.Background(), "personaadb_disconnect", json.RawMessage(`{}`), true)
	if err != nil {
		t.Fatalf("global disconnect err: %v", err)
	}
	var gR adbwire.Result
	if err := json.Unmarshal([]byte(gOut), &gR); err != nil || !gR.OK {
		t.Fatalf("global disconnect = %s, want OK", gOut)
	}
	if !h.app.leaseTable().acquire("DEV_USB", "next-usb-holder") {
		t.Fatal("global disconnect failed to revoke DEV_USB lease")
	}
	h.mu.Lock()
	for _, c := range h.calls {
		if c.Op == "disconnect" && c.Address == "" {
			h.mu.Unlock()
			t.Fatalf("global disconnect issued wildcard disconnect despite allowed_serials: %+v", h.calls)
		}
	}
	h.mu.Unlock()

	// USB-only allowlist global disconnect releases leases without invoking wildcard node disconnect.
	hUSB := newFakeHubHarness(t, hubConfig{
		Machines:       []string{"m1"},
		AllowedSerials: []string{"DEV_USB"},
	}, func(ctx context.Context, call adbwire.Call) any {
		return adbwire.Result{OK: true}
	})
	if !hUSB.app.leaseTable().acquire("DEV_USB", "holder") {
		t.Fatal("acquire DEV_USB failed")
	}
	usbOut, err := hUSB.app.callTool(context.Background(), "personaadb_disconnect", json.RawMessage(`{}`), true)
	if err != nil {
		t.Fatalf("usb-only global disconnect err: %v", err)
	}
	var usbR adbwire.Result
	if err := json.Unmarshal([]byte(usbOut), &usbR); err != nil || !usbR.OK {
		t.Fatalf("usb-only global disconnect = %s, want OK", usbOut)
	}
	hUSB.mu.Lock()
	if len(hUSB.calls) != 0 {
		hUSB.mu.Unlock()
		t.Fatalf("usb-only allowlist global disconnect unexpectedly called node: %+v", hUSB.calls)
	}
	hUSB.mu.Unlock()
}

func TestDoActionCanonicalFingerprintAndEarlyArgValidation(t *testing.T) {
	var runs atomic.Int32
	h := newFakeHubHarness(t, hubConfig{Machines: []string{"m1"}}, func(ctx context.Context, call adbwire.Call) any {
		runs.Add(1)
		return adbwire.Result{OK: true, Stdout: "ok"}
	})

	// Malformed / unknown-field / duplicate-key actions.do must fail immediately
	// without poisoning request_id in the writeLedger.
	for _, badArgs := range []string{
		`{"unknown_field":1}`,
		`{"serial":"s1","x":10,"X":20,"y":5}`,
	} {
		raw := json.RawMessage(`{"name":"personaadb_tap","request_id":"req-clean","args":` + badArgs + `}`)
		if _, err := h.app.handleConnector(context.Background(), "actions.do", raw); err == nil {
			t.Fatalf("actions.do(%s) succeeded, want validation error", badArgs)
		}
	}
	h.app.writeLedger().mu.Lock()
	if len(h.app.writeLedger().runs) != 0 {
		h.app.writeLedger().mu.Unlock()
		t.Fatal("invalid actions.do polluted writeLedger")
	}
	h.app.writeLedger().mu.Unlock()

	// Valid call using the same request_id succeeds, and a retry with reordered
	// JSON keys matches the canonical fingerprint without re-executing.
	firstRaw := json.RawMessage(`{"name":"personaadb_tap","request_id":"req-clean","args":{"serial":"s1","x":10,"y":20}}`)
	reorderedRaw := json.RawMessage(`{"name":"personaadb_tap","request_id":"req-clean","args":{"y":20,"serial":"s1","x":10}}`)
	r1, err := h.app.handleConnector(context.Background(), "actions.do", firstRaw)
	if err != nil {
		t.Fatalf("first actions.do: %v", err)
	}
	r2, err := h.app.handleConnector(context.Background(), "actions.do", reorderedRaw)
	if err != nil {
		t.Fatalf("reordered retry actions.do: %v", err)
	}
	if r1 != r2 {
		t.Fatalf("reordered retry result mismatch: %+v vs %+v", r1, r2)
	}
	if got := runs.Load(); got != 1 {
		t.Fatalf("expected 1 execution across canonical retry, got %d", got)
	}

	// Empty vs "{}" args for personaadb_disconnect also produce the same fingerprint.
	d1, err := h.app.handleConnector(context.Background(), "actions.do", json.RawMessage(`{"name":"personaadb_disconnect","request_id":"req-disc","args":{}}`))
	if err != nil {
		t.Fatalf("first disconnect actions.do: %v", err)
	}
	d2, err := h.app.handleConnector(context.Background(), "actions.do", json.RawMessage(`{"name":"personaadb_disconnect","request_id":"req-disc"}`))
	if err != nil {
		t.Fatalf("empty-args retry disconnect actions.do: %v", err)
	}
	if d1 != d2 {
		t.Fatalf("disconnect retry result mismatch: %+v vs %+v", d1, d2)
	}
	if got := runs.Load(); got != 2 {
		t.Fatalf("expected 2 total executions (1 tap + 1 disconnect), got %d", got)
	}
}

func TestAuditSplitArgvRedactionCorruptTailAndReInitMutex(t *testing.T) {
	h := newFakeHubHarness(t, hubConfig{
		Machines:            []string{"m1"},
		RequireConfirmation: boolPtr(false),
	}, func(ctx context.Context, call adbwire.Call) any {
		return adbwire.Result{OK: true}
	})

	// Split-argv secrets must never be written in plaintext to the audit log.
	raw := json.RawMessage(`{"serial":"s1","argv":["mytool","--password","Bearer","--token","tok_live_999","-H","Authorization:","Bearer","jwt_secret_777","-H","X-Api-Key:","api_secret_888","--ok","visible"]}`)
	if _, err := h.app.callTool(context.Background(), "personaadb_shell", raw, true); err != nil {
		t.Fatalf("shell split argv err: %v", err)
	}
	logBytes, err := os.ReadFile(h.app.audit.path)
	if err != nil {
		t.Fatalf("read audit log: %v", err)
	}
	for _, secret := range []string{"tok_live_999", "jwt_secret_777", "api_secret_888"} {
		if strings.Contains(string(logBytes), secret) {
			t.Fatalf("audit log leaked split-argv secret %q: %s", secret, string(logBytes))
		}
	}
	recs := h.app.audit.tail(5)
	if len(recs) != 1 {
		t.Fatalf("got %d audit records, want 1", len(recs))
	}
	joined := strings.Join(recs[0].Argv, " ")
	for _, keep := range []string{"--password [REDACTED]", "--token [REDACTED]", "Authorization: Bearer [REDACTED]", "X-Api-Key: [REDACTED]", "--ok visible"} {
		if !strings.Contains(joined, keep) {
			t.Fatalf("unexpected redacted argv %q, want substring %q", joined, keep)
		}
	}

	// Corrupt/truncated trailing lines must not starve audit.tail(limit).
	dir := t.TempDir()
	al := newAuditLog(dir)
	for i := 0; i < 4; i++ {
		al.append(auditEntry{Time: nowRFC3339(), Tool: "personaadb_devices", Op: "devices", OK: true})
	}
	f, err := os.OpenFile(al.path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("{corrupt-line-1\nnot-json\n{\"truncated\":\n"); err != nil {
		_ = f.Close()
		t.Fatal(err)
	}
	_ = f.Close()
	tailed := al.tail(3)
	if len(tailed) != 3 {
		t.Fatalf("tail(3) with 3 corrupt trailing lines returned %d records, want 3", len(tailed))
	}

	// Re-Init on the same dataDir preserves a single audit mutex cleanly under concurrent access.
	prog := hubProgram()
	initDir := t.TempDir()
	initParams := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:    json.RawMessage(`{"machines":["m1"]}`),
		Extension: &wire.ExtensionInfo{DataDir: initDir},
	}}
	if _, err := prog.Init(context.Background(), initParams, nil); err != nil {
		t.Fatalf("first Init: %v", err)
	}
	var initWG sync.WaitGroup
	for i := 0; i < 6; i++ {
		initWG.Add(1)
		go func(id int) {
			defer initWG.Done()
			if id%2 == 0 {
				if _, err := prog.Init(context.Background(), initParams, nil); err != nil {
					t.Errorf("concurrent Init %d: %v", id, err)
				}
			} else {
				_, _ = prog.Namespaces["connector"](context.Background(), "tools.call", json.RawMessage(`{"name":"personaadb_audit","args":{"limit":5}}`))
			}
		}(i)
	}
	initWG.Wait()
}
