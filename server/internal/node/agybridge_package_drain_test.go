//go:build !windows && (!node_shard || node_agy)

package node

import (
	"context"
	"log"
	"net"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/runtimepkg"
	"github.com/nwverse/persona/server/internal/sessionhost"
)

type agyTestClock struct {
	mu  sync.Mutex
	now time.Time
}

func newAgyTestClock(t *testing.T) *agyTestClock {
	t.Helper()
	c := &agyTestClock{now: time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)}
	swap(t, &agyBridgeNow, c.Now)
	return c
}

func (c *agyTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *agyTestClock) Advance(d time.Duration) {
	c.mu.Lock()
	c.now = c.now.Add(d)
	c.mu.Unlock()
}

func stageOverrideAgyPackage(t *testing.T, dir, version string) (string, string) {
	t.Helper()
	pkgPath := filepath.Join(dir, agyPackage, "antigravity", "package.json")
	writeAgy(t, pkgPath, `{"type":"module","version":"`+version+`"}`)
	t.Setenv(runtimepkg.OverrideEnv, dir)
	hash := builtinAgyPackageHash()
	if hash == "" {
		t.Fatal("builtinAgyPackageHash() = empty after staging override package")
	}
	return pkgPath, hash
}

func shortHash12(h string) string {
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

func waitProbes(t *testing.T, probes *atomic.Int32, delta int32) {
	t.Helper()
	target := probes.Load() + delta
	waitFor(t, "probe ticks to advance", func() bool { return probes.Load() >= target })
}

func TestAgyBridgePackageUpgradeLogsRateLimitedWaitAndRestartsOnIdle(t *testing.T) {
	dir := t.TempDir()
	pkgPath, oldHash := stageOverrideAgyPackage(t, dir, "0.1.0")
	bin, marks := filepath.Join(dir, "agy"), filepath.Join(dir, "marks")
	writeAgy(t, bin, "v1")

	clock := newAgyTestClock(t)
	var probes atomic.Int32
	swap(t, &agyBridgeProbeEvery, 10*time.Millisecond)
	swap(t, &agyBridgeDrainMax, 2*time.Minute)
	swap(t, &agyBridgeWaitLogEvery, time.Minute)
	swap(t, &agyBridgeOnProbe, func() { probes.Add(1) })
	swap(t, &findAgyExecutable, func() string { return bin })
	swap(t, &agyBridgeCommand, func(context.Context, *RuntimeHost, string, string) (*exec.Cmd, error) {
		return markedUntilTerm(marks, "start"), nil
	})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	host := testRuntimeHost(t, "test", filepath.Join(dir, "runtime.sock"))
	logs := &syncBuffer{}
	host.logger = log.New(logs, "", 0)
	host.setAgyBridge(true)
	defer host.setAgyBridge(false)

	waitFor(t, "companion started", func() bool {
		return slices.Equal(starts(marks), []string{"start"}) && strings.Contains(logs.String(), "agy runtime: running")
	})
	instance := host.builtinAgyInstance()
	client, hello := startAgyHello(t, ctx, host, instance)
	if err := <-hello; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })

	var builtin *runtimeConn
	waitFor(t, "companion registered", func() bool { builtin, _ = host.agyPeers(instance); return builtin != nil })
	builtin.mu.Lock()
	builtin.sessionsListed = true
	builtin.sessions = []proto.Session{{SessionID: "s1", Status: proto.StatusWorking}}
	builtin.mu.Unlock()

	// Upgrade the embedded package while a session is working.
	writeAgy(t, pkgPath, `{"type":"module","version":"0.2.0"}`)
	newHash := builtinAgyPackageHash()
	if newHash == "" || newHash == oldHash {
		t.Fatalf("new package hash = %q, want distinct from %q", newHash, oldHash)
	}

	waitNeedle := "companion package upgrade waiting for active sessions"
	waitFor(t, "initial rate-limited wait log", func() bool {
		return strings.Contains(logs.String(), waitNeedle) && host.agy().pkgDraining.Load()
	})
	if got := logs.String(); !strings.Contains(got, "old="+shortHash12(oldHash)) || !strings.Contains(got, "new="+shortHash12(newHash)) || !strings.Contains(got, "state=draining") {
		t.Fatalf("initial wait log missing expected fields:\n%s", got)
	}

	// Within the rate-limit interval, additional probes must not spam logs or stop the busy companion.
	clock.Advance(30 * time.Second)
	waitProbes(t, &probes, 4)
	if count := strings.Count(logs.String(), waitNeedle); count != 1 {
		t.Fatalf("wait log count at +30s = %d, want 1:\n%s", count, logs.String())
	}
	if got := starts(marks); !slices.Equal(got, []string{"start"}) {
		t.Fatalf("busy companion stopped before idle or drain limit: %v", got)
	}

	// Crossing the periodic interval emits one reminder; crossing approaching threshold emits approaching_limit.
	clock.Advance(30 * time.Second) // +1m
	waitFor(t, "periodic wait log at +1m", func() bool {
		return strings.Count(logs.String(), waitNeedle) == 2
	})
	clock.Advance(30 * time.Second) // +1m30s
	waitFor(t, "approaching-limit wait log at +1m30s", func() bool {
		return strings.Contains(logs.String(), "state=approaching_limit")
	})
	if count := strings.Count(logs.String(), waitNeedle); count != 3 {
		t.Fatalf("wait log count at +1m30s = %d, want 3:\n%s", count, logs.String())
	}

	// Becoming idle triggers immediate replacement onto the new package.
	builtin.mu.Lock()
	builtin.sessions = []proto.Session{{SessionID: "s1", Status: proto.StatusIdle}}
	builtin.mu.Unlock()
	waitFor(t, "idle companion restarted after draining", func() bool {
		return slices.Contains(starts(marks), "stopped") && strings.Contains(logs.String(), "after draining")
	})
	if host.agy().pkgDraining.Load() {
		t.Fatal("pkgDraining was not cleared after replacement")
	}
	_ = client.Close()
	waitFor(t, "replacement companion started", func() bool {
		m := starts(marks)
		return len(m) >= 3 && m[2] == "start"
	})
}

func TestAgyBridgePackageUpgradeDrainLimitRestartsBusyCompanion(t *testing.T) {
	dir := t.TempDir()
	pkgPath, oldHash := stageOverrideAgyPackage(t, dir, "0.1.0")
	bin, marks := filepath.Join(dir, "agy"), filepath.Join(dir, "marks")
	writeAgy(t, bin, "v1")

	clock := newAgyTestClock(t)
	var probes atomic.Int32
	swap(t, &agyBridgeProbeEvery, 10*time.Millisecond)
	swap(t, &agyBridgeDrainMax, 2*time.Minute)
	swap(t, &agyBridgeWaitLogEvery, time.Minute)
	swap(t, &agyBridgeOnProbe, func() { probes.Add(1) })
	swap(t, &findAgyExecutable, func() string { return bin })
	swap(t, &agyBridgeCommand, func(context.Context, *RuntimeHost, string, string) (*exec.Cmd, error) {
		return markedUntilTerm(marks, "start"), nil
	})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	host := testRuntimeHost(t, "test", filepath.Join(dir, "runtime.sock"))
	logs := &syncBuffer{}
	host.logger = log.New(logs, "", 0)
	host.setAgyBridge(true)
	defer host.setAgyBridge(false)

	waitFor(t, "companion started", func() bool {
		return slices.Equal(starts(marks), []string{"start"}) && strings.Contains(logs.String(), "agy runtime: running")
	})
	instance := host.builtinAgyInstance()
	client, hello := startAgyHello(t, ctx, host, instance)
	if err := <-hello; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })

	var builtin *runtimeConn
	waitFor(t, "companion registered", func() bool { builtin, _ = host.agyPeers(instance); return builtin != nil })
	builtin.mu.Lock()
	builtin.sessionsListed = true
	builtin.sessions = []proto.Session{{SessionID: "s1", Status: proto.StatusWorking}}
	builtin.mu.Unlock()

	writeAgy(t, pkgPath, `{"type":"module","version":"0.2.0"}`)
	newHash := builtinAgyPackageHash()
	waitFor(t, "initial package drain wait log", func() bool {
		return strings.Contains(logs.String(), "state=draining")
	})

	// Before drainMax, busy companion stays alive.
	clock.Advance(90 * time.Second)
	waitFor(t, "approaching limit logged", func() bool {
		return strings.Contains(logs.String(), "state=approaching_limit")
	})
	waitProbes(t, &probes, 2)
	if got := starts(marks); !slices.Equal(got, []string{"start"}) {
		t.Fatalf("companion restarted before drain limit: %v", got)
	}

	// Reaching drainMax restarts the companion even while sessions remain active.
	clock.Advance(30 * time.Second)
	wantLog := "companion package " + shortHash12(oldHash) + " replaced by " + shortHash12(newHash) + "; drain limit (2m0s) reached"
	waitFor(t, "drain limit forced package restart", func() bool {
		return slices.Contains(starts(marks), "stopped") && strings.Contains(logs.String(), wantLog)
	})
	if host.agy().pkgDraining.Load() {
		t.Fatal("pkgDraining was not cleared after drain-limit restart")
	}
	_ = client.Close()
	waitFor(t, "replacement companion started", func() bool {
		m := starts(marks)
		return len(m) >= 3 && m[2] == "start"
	})
}

func TestAgyBridgeAdoptedPackageUpgradeWaitsForSessionList(t *testing.T) {
	resetRunnerHandover(t)
	dir := t.TempDir()
	pkgPath, oldHash := stageOverrideAgyPackage(t, dir, "0.1.0")
	bin, marks := filepath.Join(dir, "agy"), filepath.Join(dir, "marks")
	writeAgy(t, bin, "v1")

	clock := newAgyTestClock(t)
	var probes atomic.Int32
	swap(t, &agyBridgeProbeEvery, 10*time.Millisecond)
	swap(t, &agyBridgeDrainMax, 2*time.Minute)
	swap(t, &agyBridgeWaitLogEvery, time.Minute)
	swap(t, &agyBridgeOnProbe, func() { probes.Add(1) })
	swap(t, &findAgyExecutable, func() string { return bin })
	swap(t, &agyBridgeCommand, func(context.Context, *RuntimeHost, string, string) (*exec.Cmd, error) {
		return markedUntilTerm(marks, "start"), nil
	})

	data := agyCompanionTestDir(t)
	sock := filepath.Join(dir, "runtime.sock")
	first := NewRuntimeHost("v1", data, sock)
	first.setAgyBridge(true)
	t.Cleanup(func() { first.setAgyBridge(false) })
	waitFor(t, "initial companion started", func() bool { return slices.Equal(starts(marks), []string{"start"}) })

	var conv string
	var pid int
	waitFor(t, "initial companion supervised", func() bool {
		pid = first.builtinAgyPID()
		liveCompanions.Range(func(k, v any) bool {
			if hc := v.(*hostedCompanion); hc.runner.Runtime() == agyCompanionRuntime && hc.runner.Meta().ChildPID == pid && pid > 0 {
				conv = k.(string)
				return false
			}
			return true
		})
		return conv != ""
	})
	instance := first.builtinAgyInstance()

	// Hand off the companion to a new host with slotAdopted=true and an upgraded embedded package.
	onDisk := map[sessionhost.ConvID]sessionhost.Hosted{
		sessionhost.ConvID(conv): {Conv: sessionhost.ConvID(conv), Runtime: agyCompanionRuntime, ChildPID: pid},
	}
	entries, _ := handOffCompanions()(onDisk)
	if len(entries) != 1 {
		t.Fatalf("handOffCompanions entries = %d, want 1", len(entries))
	}
	first.setAgyBridge(false)

	writeAgy(t, pkgPath, `{"type":"module","version":"0.2.0"}`)
	newHash := builtinAgyPackageHash()
	if newHash == oldHash {
		t.Fatal("package hash did not change")
	}

	next := NewRuntimeHost("v2", data, sock)
	logs := &syncBuffer{}
	next.logger = log.New(logs, "", 0)
	next.autoCompanions = true
	runnerHandover.Lock()
	runnerHandover.pending = &runnerPending{snap: sessionhost.Snapshot{Generation: 1, Companions: entries}}
	runnerHandover.adopting = true
	runnerHandover.Unlock()
	next.setAgyBridge(true)
	defer next.setAgyBridge(false)

	clientStream, meta, err := noderunner.Attach(t.Context(), data, conv, entries[0].OutSeq)
	if err != nil {
		t.Fatal(err)
	}
	state, err := agy.DecodeCompanionState(entries[0].AdapterBlob)
	if err != nil {
		t.Fatal(err)
	}
	if err := next.attachAgyCompanion(entries[0], &runnerHostStream{client: clientStream, meta: meta}, state, &resident.SlotReceipt{
		Binary: resident.BinaryStamp(statAgy(bin).Info),
	}); err != nil {
		t.Fatal(err)
	}
	runnerHandover.Lock()
	runnerHandover.adopting = false
	runnerHandover.Unlock()
	waitFor(t, "adopted companion supervised", func() bool {
		return next.builtinAgyInstance() == instance && next.builtinAgyPID() == pid
	})

	// Connect peer WITHOUT sending runtime.sessions (listedSessions() == false).
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	serverConn, clientConn := net.Pipe()
	t.Cleanup(func() { _ = clientConn.Close() })
	go next.serve(ctx, serverConn)
	peer := rpc.New("adopted-agy", clientConn)
	go peer.Serve(ctx, clientConn)
	if err := peer.Call(ctx, "runtime.hello", map[string]any{
		"runtime":        agyRuntimeID,
		"name":           "Antigravity",
		"instance":       instance,
		"companion_hash": oldHash,
	}, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "adopted peer registered", func() bool { p, _ := next.agyPeers(instance); return p != nil })

	// Advance clock well past drainMax while sessions have not been listed yet: must NOT restart or start draining.
	clock.Advance(5 * time.Minute)
	waitProbes(t, &probes, 4)
	if next.agy().pkgDraining.Load() {
		t.Fatal("pkgDraining became true before initial runtime.sessions")
	}
	if got := starts(marks); !slices.Equal(got, []string{"start"}) {
		t.Fatalf("adopted companion restarted before initial runtime.sessions: %v", got)
	}
	if strings.Contains(logs.String(), "companion package") {
		t.Fatalf("unexpected package upgrade log before initial runtime.sessions:\n%s", logs.String())
	}

	// Now push initial runtime.sessions with a working session: drain starts from the current clock (waited=0s),
	// NOT from before session list arrived.
	if err := peer.Notify("runtime.sessions", map[string]any{
		"sessions": []map[string]any{{"session_id": "s1", "status": proto.StatusWorking}},
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "drain starts after first runtime.sessions", func() bool {
		return strings.Contains(logs.String(), "waited=0s") && strings.Contains(logs.String(), "state=draining")
	})
	if got := starts(marks); !slices.Equal(got, []string{"start"}) {
		t.Fatalf("adopted companion cut active turn immediately after first session list: %v", got)
	}

	// Transition to idle via runtime.sessions: immediate wakeup replaces the companion.
	if err := peer.Notify("runtime.sessions", map[string]any{
		"sessions": []map[string]any{{"session_id": "s1", "status": proto.StatusIdle}},
	}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "adopted companion restarted once idle", func() bool {
		return slices.Contains(starts(marks), "stopped") && strings.Contains(logs.String(), "replaced by "+shortHash12(newHash))
	})
}

func TestMaybeWakeAgyPackageDrainOnlyWhenDrainingAndIdle(t *testing.T) {
	host := testRuntimeHost(t, "test", filepath.Join(t.TempDir(), "runtime.sock"))
	wake := make(chan struct{}, 1)
	host.agy().mu.Lock()
	host.agy().wakeCh = wake
	host.agy().instance = "builtin-agy-1"
	host.agy().mu.Unlock()

	registerPeer := func(serial int, hello runtimeHello) *runtimeConn {
		t.Helper()
		a, b := net.Pipe()
		p := rpc.New("test", a)
		t.Cleanup(func() {
			p.Close(nil)
			_ = a.Close()
			_ = b.Close()
		})
		conn := &runtimeConn{peer: p, serial: serial, ready: true, hello: hello}
		host.reg.mu.Lock()
		host.reg.conns[serial] = conn
		host.reg.mu.Unlock()
		return conn
	}
	h := registerPeer(1, runtimeHello{Runtime: agyRuntimeID, Instance: "builtin-agy-1"})

	// Steady state (pkgDraining == false): no wake even when idle.
	host.maybeWakeAgyPackageDrain(h)
	select {
	case <-wake:
		t.Fatal("woke bridge in steady state when pkgDraining is false")
	default:
	}

	// Draining with active working session: no wake.
	host.agy().pkgDraining.Store(true)
	h.sessions = []proto.Session{{SessionID: "s1", Status: proto.StatusWorking}}
	host.maybeWakeAgyPackageDrain(h)
	select {
	case <-wake:
		t.Fatal("woke bridge while session is still working")
	default:
	}

	// Draining and companion reports idle: wakes immediately.
	h.sessions = []proto.Session{{SessionID: "s1", Status: proto.StatusIdle}}
	host.maybeWakeAgyPackageDrain(h)
	select {
	case <-wake:
	default:
		t.Fatal("did not wake bridge when draining companion turned idle")
	}

	// Non-agy runtime never wakes the agy bridge.
	other := registerPeer(2, runtimeHello{Runtime: "codex", Instance: "builtin-agy-1"})
	host.maybeWakeAgyPackageDrain(other)
	select {
	case <-wake:
		t.Fatal("woke agy bridge for unrelated runtime")
	default:
	}

	// An external agy runtime with a different instance never wakes the builtin package drain.
	external := registerPeer(3, runtimeHello{Runtime: agyRuntimeID, Instance: "external-agy"})
	host.maybeWakeAgyPackageDrain(external)
	select {
	case <-wake:
		t.Fatal("woke agy bridge for non-builtin agy instance")
	default:
	}

	// Missing builtin instance never wakes the bridge.
	host.agy().mu.Lock()
	host.agy().instance = ""
	host.agy().mu.Unlock()
	host.maybeWakeAgyPackageDrain(h)
	select {
	case <-wake:
		t.Fatal("woke agy bridge when builtin instance is cleared")
	default:
	}
}

func TestAgyBridgeProxyChangeLogsWaitOnceWhileBusy(t *testing.T) {
	dir := t.TempDir()
	bin, marks := filepath.Join(dir, "agy"), filepath.Join(dir, "marks")
	writeAgy(t, bin, "v1")

	var proxy atomic.Value
	proxy.Store("HTTP_PROXY=http://127.0.0.1:8080")
	var probes atomic.Int32
	swap(t, &agyBridgeProbeEvery, 10*time.Millisecond)
	swap(t, &findAgyExecutable, func() string {
		probes.Add(1)
		return bin
	})
	swap(t, &agyProxySignature, func(context.Context) string {
		return proxy.Load().(string)
	})
	swap(t, &agyBridgeCommand, func(context.Context, *RuntimeHost, string, string) (*exec.Cmd, error) {
		return markedUntilTerm(marks, "start"), nil
	})

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	host := testRuntimeHost(t, "test", filepath.Join(dir, "runtime.sock"))
	logs := &syncBuffer{}
	host.logger = log.New(logs, "", 0)
	host.setAgyBridge(true)
	defer host.setAgyBridge(false)

	waitFor(t, "companion started", func() bool {
		return slices.Equal(starts(marks), []string{"start"}) && strings.Contains(logs.String(), "agy runtime: running")
	})
	instance := host.builtinAgyInstance()
	client, hello := startAgyHello(t, ctx, host, instance)
	if err := <-hello; err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })

	var builtin *runtimeConn
	waitFor(t, "companion registered", func() bool { builtin, _ = host.agyPeers(instance); return builtin != nil })
	builtin.mu.Lock()
	builtin.sessionsListed = true
	builtin.sessions = []proto.Session{{SessionID: "s1", Status: proto.StatusWorking}}
	builtin.mu.Unlock()

	proxy.Store("HTTP_PROXY=http://127.0.0.1:9090")
	wantWait := "system proxy changed; restarting once no agy session is working"
	waitFor(t, "proxy change wait log", func() bool {
		return strings.Contains(logs.String(), wantWait)
	})
	waitProbes(t, &probes, 4)
	if count := strings.Count(logs.String(), wantWait); count != 1 {
		t.Fatalf("proxy wait log count = %d, want 1:\n%s", count, logs.String())
	}
	if got := starts(marks); !slices.Equal(got, []string{"start"}) {
		t.Fatalf("busy companion restarted on proxy change: %v", got)
	}

	builtin.mu.Lock()
	builtin.sessions = []proto.Session{{SessionID: "s1", Status: proto.StatusIdle}}
	builtin.mu.Unlock()
	waitFor(t, "companion restarted on proxy change once idle", func() bool {
		return slices.Contains(starts(marks), "stopped") && strings.Contains(logs.String(), "system proxy changed; restarting")
	})
	_ = client.Close()
}
