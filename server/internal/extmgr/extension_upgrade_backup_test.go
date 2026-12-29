package extmgr

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extension/host"
	"pgregory.net/rapid"
)

// writeUIData writes name in example-ui's data directory.
func writeUIData(t *testing.T, h *Manager, name, body string) {
	t.Helper()
	dir := h.extensions.reg.DataDir("example-ui")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readUIData(h *Manager, name string) string {
	b, err := os.ReadFile(filepath.Join(h.extensions.reg.DataDir("example-ui"), name))
	if err != nil {
		return "<" + err.Error() + ">"
	}
	return string(b)
}

// autoUpgradeTo publishes dir as version v, lets the hub upgrade itself to it and waits until v runs.
func autoUpgradeTo(t *testing.T, h *Manager, mk *upgradeMarket, dir, mid, v string) {
	t.Helper()
	ctx := context.Background()
	setUIVersion(t, dir, v)
	mk.publish(dir)
	if _, err := h.marketRead(ctx, mid); err != nil {
		t.Fatal(err)
	}
	upgradeWhenIdle(t, h)
	waitLong(t, "running "+v, func() bool {
		p := h.extensions.reg.Get("example-ui")
		return p.Record.Version == v && h.extensions.view(ctx, p).Status == "running"
	})
}

// upgradeWhenIdle runs one automatic-upgrade pass once example-ui's program has no call in flight. A pass that finds
// it busy only waits for the next tick (the loop's), which a test never gets: on a busy runner the program just
// started or upgraded could still be answering, and the pass did nothing.
func upgradeWhenIdle(t *testing.T, h *Manager) {
	t.Helper()
	u := h.extensionUpgrades()
	waitLong(t, "example-ui idle", func() bool { return u.busy("example-ui") == "" })
	u.upgrade(context.Background())
}

// Before each automatic upgrade the extension's data is backed up; at most three backups are kept; the upgrade that
// stays keeps its data as it was.
func TestExtensionAutoUpgradeBacksUpData(t *testing.T) {
	h, _, _, mk, dir, mid := upgradeHub(t)
	reg := h.extensions.reg
	writeUIData(t, h, "memory.json", `{"rows":1}`)

	autoUpgradeTo(t, h, mk, dir, mid, "1.1.0")
	backups := reg.Backups("example-ui")
	if len(backups) != 1 || !strings.HasSuffix(backups[0], "-1.0.0.tar.gz") {
		t.Fatalf("after one upgrade: %v", backups)
	}
	if got := readUIData(h, "memory.json"); got != `{"rows":1}` {
		t.Fatalf("data after the upgrade: %s", got)
	}

	for _, v := range []string{"1.2.0", "1.3.0", "1.4.0"} {
		autoUpgradeTo(t, h, mk, dir, mid, v)
	}
	backups = reg.Backups("example-ui")
	if len(backups) != 3 {
		t.Fatalf("kept: %v", backups)
	}
	for i, from := range []string{"1.3.0", "1.2.0", "1.1.0"} { // newest first; the one of 1.0.0 is gone
		if !strings.HasSuffix(backups[i], "-"+from+".tar.gz") {
			t.Fatalf("kept: %v", backups)
		}
	}
}

// A new version that does not come up goes back to the old one and to the data from before it: what it wrote on its
// way down is gone.
func TestExtensionAutoUpgradeRollbackRestoresData(t *testing.T) {
	h, mux, phone, mk, dir, mid := upgradeHub(t)
	ctx := context.Background()
	writeUIData(t, h, "memory.json", `{"schema":1}`)

	setVersion(t, dir, "1.3.0")
	_ = os.WriteFile(filepath.Join(dir, "bin", "ui"), []byte("#!/bin/sh\n"+
		"echo '{\"schema\":2}' > \"$PERSONA_PLUGIN_DATA/memory.json\"\n"+
		"echo half > \"$PERSONA_PLUGIN_DATA/migration.lock\"\nexit 3\n"), 0o755)
	mk.publish(dir)
	if _, err := h.marketRead(ctx, mid); err != nil {
		t.Fatal(err)
	}
	upgradeWhenIdle(t, h)
	waitLong(t, "the rollback", func() bool {
		_, d := call(t, mux, "GET", "/api/v1/plugins/example-ui/-/", phone, "")
		n, _ := d["upgrade_note"].(map[string]any)
		return d["version"] == "1.0.0" && n["kind"] == "rolled_back" && n["to"] == "1.3.0"
	})
	waitLong(t, "1.0.0 running", func() bool {
		return h.extensions.view(ctx, h.extensions.reg.Get("example-ui")).Status == "running"
	})
	if got := readUIData(h, "memory.json"); got != `{"schema":1}` {
		t.Fatalf("data not restored: %s", got)
	}
	if _, err := os.Stat(filepath.Join(h.extensions.reg.DataDir("example-ui"), "migration.lock")); !os.IsNotExist(err) {
		t.Fatalf("what the new version wrote stayed: %v", err)
	}
	if n := len(h.extensions.reg.Backups("example-ui")); n != 1 {
		t.Fatalf("backups: %d", n)
	}
}

// A new version that declares upgrade.health_check and fails it is rolled back even though it is running; an old
// version that declares upgrade.prepare is asked before its data is kept.
func TestExtensionAutoUpgradeHealthCheckAndPrepare(t *testing.T) {
	h, mux, phone, mk, dir, mid := upgradeHub(t)
	ctx := context.Background()
	editManifest(t, dir, func(m map[string]any) { m["upgrade"] = map[string]any{"prepare": true, "health_check": true} })
	autoUpgradeTo(t, h, mk, dir, mid, "1.1.0") // healthy: it stays
	writeUIData(t, h, "memory.json", `{"schema":1}`)

	setUIVersion(t, dir, "1.2.0")
	self, _ := os.Executable()
	_ = os.WriteFile(filepath.Join(dir, "bin", "ui"), []byte("#!/bin/sh\n"+
		"echo '{\"schema\":2}' > \"$PERSONA_PLUGIN_DATA/memory.json\"\n"+
		"EXAMPLE_UI_VERSION=1.2.0 EXAMPLE_UI_UNHEALTHY='index missing' PERSONA_TEST_PLUGIN=ui exec "+self+" \"$@\"\n"), 0o755)
	mk.publish(dir)
	if _, err := h.marketRead(ctx, mid); err != nil {
		t.Fatal(err)
	}
	upgradeWhenIdle(t, h)
	var note map[string]any
	waitLong(t, "the rollback", func() bool {
		_, d := call(t, mux, "GET", "/api/v1/plugins/example-ui/-/", phone, "")
		note, _ = d["upgrade_note"].(map[string]any)
		return d["version"] == "1.1.0" && note["kind"] == "rolled_back" && note["to"] == "1.2.0"
	})
	if !strings.Contains(note["detail"].(string), "index missing") {
		t.Fatalf("why: %v", note)
	}
	if got := readUIData(h, "memory.json"); got != `{"schema":1}` {
		t.Fatalf("data not restored: %s", got)
	}
	if got := readUIData(h, "prepared-1.2.0"); got != "ok" { // 1.1.0 was asked, and its answer is in the backup
		t.Fatalf("upgrade.prepare: %s", got)
	}
}

// An extension that requires a backup is not upgraded when the backup fails, and its installed version runs again.
func TestExtensionAutoUpgradeRequiredBackupFails(t *testing.T) {
	h, mux, phone, mk, dir, mid := upgradeHub(t)
	ctx := context.Background()
	reg := h.extensions.reg
	writeUIData(t, h, "memory.json", `{"schema":1}`)
	// Its backup directory cannot be made: a file is in its way.
	if err := os.MkdirAll(filepath.Dir(reg.BackupDir("example-ui")), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(reg.BackupDir("example-ui"), []byte("in the way"), 0o600); err != nil {
		t.Fatal(err)
	}
	editManifest(t, dir, func(m map[string]any) { m["upgrade"] = map[string]any{"backup": "required"} })
	setUIVersion(t, dir, "1.1.0")
	mk.publish(dir)
	if _, err := h.marketRead(ctx, mid); err != nil {
		t.Fatal(err)
	}
	upgradeWhenIdle(t, h)
	waitLong(t, "the failure", func() bool {
		_, d := call(t, mux, "GET", "/api/v1/plugins/example-ui/-/", phone, "")
		n, _ := d["upgrade_note"].(map[string]any)
		return n["kind"] == upgradeFailed && n["to"] == "1.1.0"
	})
	if v := installedVersion(h); v != "1.0.0" {
		t.Fatalf("upgraded without its backup: %s", v)
	}
	waitLong(t, "1.0.0 running again", func() bool {
		return h.extensions.view(ctx, reg.Get("example-ui")).Status == "running"
	})

	// Without "required" the same failure does not hold the upgrade back.
	editManifest(t, dir, func(m map[string]any) { delete(m, "upgrade") })
	autoUpgradeTo(t, h, mk, dir, mid, "1.2.0")
	if got := readUIData(h, "memory.json"); got != `{"schema":1}` {
		t.Fatalf("data: %s", got)
	}
}

// Non-OnCall health_check extensions start Stopped until held; the watch must wait for Running
// rather than call upgrade.health on a stopped process, while OnCall ones are lazily started and
// genuinely unhealthy ones roll back.
func TestWatchUpgradeNonOnCallHealthCheckWaitsForRunning(t *testing.T) {
	watch := func(ctx context.Context, h *Manager) (bool, string) {
		ps := h.extensions
		verdict, why := ps.watchUpgrade(ctx, ps.reg.SnapshotExact("example-ui"), ps.runtimeAt("example-ui"), nil, true)
		return verdict == watchRolledBack || verdict == watchRestoreFailed, why
	}
	// waitWatch runs watch until hold() starts the process, failing if it returns early.
	waitWatch := func(h *Manager, hold func() func()) (<-chan struct{}, *bool, *string) {
		done := make(chan struct{})
		var rolledBack bool
		var why string
		go func() { defer close(done); rolledBack, why = watch(t.Context(), h) }()
		timer := time.NewTimer(50 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-done:
			t.Fatal("watchUpgrade returned before the hold started the process")
		case <-timer.C:
		}
		t.Cleanup(hold())
		return done, &rolledBack, &why
	}
	setupStoppedHealthCheckProc := func(t *testing.T, onCall bool, unhealthy string) (*Manager, *host.Proc) {
		t.Helper()
		h, mux, phone, mk, dir, mid := upgradeHub(t)
		editManifest(t, dir, func(m map[string]any) { m["upgrade"] = map[string]any{"health_check": true} })
		autoUpgradeTo(t, h, mk, dir, mid, "1.1.0")
		// Wait for autoUpgradeTo's background watchUpgrade goroutine to settle before replacing byID["example-ui"].
		waitLong(t, "1.1.0 watch settled", func() bool {
			_, d := call(t, mux, "GET", "/api/v1/plugins/example-ui/-/", phone, "")
			n, _ := d["upgrade_note"].(map[string]any)
			return n["kind"] == "upgraded" && n["to"] == "1.1.0"
		})

		// Replace the running proc with a stopped non-Startup one (connector/on_http, OnCall=false, or lazy on_call).
		h.extensions.mu.Lock()
		old := h.extensions.byID["example-ui"]
		delete(h.extensions.byID, "example-ui")
		h.extensions.mu.Unlock()
		if old != nil && old.proc != nil {
			old.proc.Stop()
		}
		self, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		env := []string{"PERSONA_TEST_PLUGIN=ui", "EXAMPLE_UI_VERSION=1.1.0"}
		if unhealthy != "" {
			env = append(env, "EXAMPLE_UI_UNHEALTHY="+unhealthy)
		}
		p := host.Start(t.Context(), host.Spec{ID: "example-ui", Name: "example-ui", Command: self,
			Dir: h.extensions.reg.DataDir("example-ui"), Env: env, RPC: true, Startup: false, OnCall: onCall})
		t.Cleanup(p.Stop)
		if st, _ := p.Status(); st != host.StateStopped {
			t.Fatalf("initial proc state = %q, want %q", st, host.StateStopped)
		}
		h.extensions.mu.Lock()
		h.extensions.byID["example-ui"] = &hubExtension{id: "example-ui", proc: p}
		h.extensions.mu.Unlock()
		return h, p
	}

	t.Run("unheld non-OnCall stopped proc does not falsely roll back", func(t *testing.T) {
		h, _ := setupStoppedHealthCheckProc(t, false, "")
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		defer cancel()

		rolledBack, why := watch(ctx, h)
		if rolledBack {
			t.Fatalf("unheld non-OnCall extension was falsely rolled back: %q", why)
		}
		if v := installedVersion(h); v != "1.1.0" {
			t.Fatalf("installed version = %s, want 1.1.0", v)
		}
	})

	t.Run("held non-OnCall connector-style start passes upgrade.health after reaching StateRunning", func(t *testing.T) {
		h, p := setupStoppedHealthCheckProc(t, false, "")
		done, rolledBack, why := waitWatch(h, p.Hold)
		<-done
		if *rolledBack || installedVersion(h) != "1.1.0" {
			t.Fatalf("rolledBack=%v why=%q version=%s, want confirmed 1.1.0", *rolledBack, *why, installedVersion(h))
		}
	})

	t.Run("held non-OnCall unhealthy extension rolls back with real health error after reaching StateRunning", func(t *testing.T) {
		h, p := setupStoppedHealthCheckProc(t, false, "index missing")
		done, rolledBack, why := waitWatch(h, p.Hold)
		<-done
		if !*rolledBack || !strings.Contains(*why, "index missing") || installedVersion(h) != "1.0.0" {
			t.Fatalf("rolledBack=%v why=%q version=%s, want rollback with health error", *rolledBack, *why, installedVersion(h))
		}
	})

	t.Run("control OnCall extension lazily starts from StateStopped for upgrade.health", func(t *testing.T) {
		h, _ := setupStoppedHealthCheckProc(t, true, "lazy broken")
		rolledBack, why := watch(t.Context(), h)
		if !rolledBack {
			t.Fatal("unhealthy OnCall extension was not rolled back")
		}
		if !strings.Contains(why, "lazy broken") {
			t.Fatalf("rollback reason = %q, want substring %q", why, "lazy broken")
		}
		if v := installedVersion(h); v != "1.0.0" {
			t.Fatalf("installed version = %s, want 1.0.0 after rollback", v)
		}
	})

	t.Run("superseded watchUpgrade preserves newer backup and inflight tracking", func(t *testing.T) {
		h, p := setupStoppedHealthCheckProc(t, false, "")
		key := h.extensions.reg.StorageKeyOf("example-ui")
		done := make(chan struct{})
		var rolledBack bool
		go func() { defer close(done); rolledBack, _ = watch(t.Context(), h) }()
		timer := time.NewTimer(40 * time.Millisecond)
		defer timer.Stop()
		select {
		case <-done:
			t.Fatal("watchUpgrade exited prematurely before superseding")
		case <-timer.C:
		}
		h.extensions.upgradeBackups.hold(key, pendingBackup{from: "1.1.0", to: "1.2.0", backup: "backup-1.1.0.tar.gz"})
		u := h.extensionUpgrades()
		u.mu.Lock()
		if u.inflight == nil {
			u.inflight = map[string]string{}
		}
		u.inflight[key] = "1.2.0"
		u.mu.Unlock()
		h.extensions.mu.Lock()
		h.extensions.byID["example-ui"] = &hubExtension{id: "example-ui"}
		h.extensions.mu.Unlock()
		release := p.Hold() // wake the old proc's watch immediately
		defer release()
		<-done
		if rolledBack {
			t.Fatal("superseded watchUpgrade rolled back")
		}
		if got, ok := h.extensions.upgradeBackups.take(key, "1.2.0", false); !ok || got.backup != "backup-1.1.0.tar.gz" {
			t.Fatalf("dropped newer backup: %+v ok=%v", got, ok)
		}
		u.watched(t.Context(), "example-ui", "1.0.0", "1.1.0", watchConfirmed, "")
		u.mu.Lock()
		inflight := u.inflight[key]
		u.mu.Unlock()
		if inflight != "1.2.0" {
			t.Fatalf("watched() clobbered inflight: %q", inflight)
		}
	})

	t.Run("canceled context during upgradeHealth does not roll back", func(t *testing.T) {
		h, _ := setupStoppedHealthCheckProc(t, true, "")
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		rolledBack, why := watch(ctx, h)
		if rolledBack {
			t.Fatalf("canceled watchUpgrade rolled back: %q", why)
		}
		if v := installedVersion(h); v != "1.1.0" {
			t.Fatalf("installed version = %s, want 1.1.0", v)
		}
	})
}

// installStoppedProc replaces example-ui's runtime with a real process starting Stopped under the OnCall flag.
func installStoppedProc(t *testing.T, h *Manager, onCall bool) *host.Proc {
	t.Helper()
	ps := h.extensions
	ps.mu.Lock()
	old := ps.byID["example-ui"]
	delete(ps.byID, "example-ui")
	ps.mu.Unlock()
	if old != nil && old.proc != nil {
		old.proc.Stop()
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	p := host.Start(t.Context(), host.Spec{ID: "example-ui", Name: "example-ui", Command: self,
		Dir: ps.reg.DataDir("example-ui"),
		Env: []string{"PERSONA_TEST_PLUGIN=ui", "EXAMPLE_UI_VERSION=" + ps.reg.Get("example-ui").Record.Version},
		RPC: true, Startup: false, OnCall: onCall})
	t.Cleanup(p.Stop)
	if st, _ := p.Status(); st != host.StateStopped {
		t.Fatalf("initial proc state = %q, want %q", st, host.StateStopped)
	}
	ps.mu.Lock()
	ps.byID["example-ui"] = &hubExtension{id: "example-ui", proc: p}
	ps.mu.Unlock()
	return p
}

// A call-started extension without health_check is held once and confirmed when healthy; release stops it again.
func TestWatchUpgradeOnCallWithoutHealthCheckStartsOnceAndStops(t *testing.T) {
	h, _, _, _, _, _ := upgradeHub(t)
	ps := h.extensions
	proc := installStoppedProc(t, h, true)
	verdict, why := ps.watchUpgrade(t.Context(), ps.reg.SnapshotExact("example-ui"), ps.runtimeAt("example-ui"), nil, false)
	if verdict != watchConfirmed {
		t.Fatalf("verdict=%v why=%q, want watchConfirmed", verdict, why)
	}
	waitLong(t, "the released process stops again", func() bool { st, _ := proc.Status(); return st == host.StateStopped })
}

// A startup-type extension abnormally stopped must not be confirmed by the on-call rule.
func TestWatchUpgradeStartupStoppedWithoutHealthCheckKeepsWaiting(t *testing.T) {
	h, _, _, _, _, _ := upgradeHub(t)
	ps := h.extensions
	installStoppedProc(t, h, false)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan int, 1)
	go func() {
		v, _ := ps.watchUpgrade(ctx, ps.reg.SnapshotExact("example-ui"), ps.runtimeAt("example-ui"), nil, false)
		done <- v
	}()
	select {
	case v := <-done:
		t.Fatalf("startup-type stopped extension confirmed early: verdict=%v", v)
	case <-time.After(150 * time.Millisecond):
	}
	cancel()
	<-done
}

// A held on-call program that exits at startup rolls back like a startup failure.
func TestWatchUpgradeOnCallStartFailureRollsBack(t *testing.T) {
	h, _, _, mk, dir, mid := upgradeHub(t)
	autoUpgradeTo(t, h, mk, dir, mid, "1.1.0")
	ps := h.extensions
	ps.mu.Lock()
	old := ps.byID["example-ui"]
	delete(ps.byID, "example-ui")
	ps.mu.Unlock()
	if old != nil && old.proc != nil {
		old.proc.Stop()
	}
	p := host.Start(t.Context(), host.Spec{ID: "example-ui", Name: "example-ui", Command: "/bin/sh", Args: []string{"-c", "exit 3"}, OnCall: true})
	t.Cleanup(p.Stop)
	hp := &hubExtension{id: "example-ui", proc: p}
	ps.mu.Lock()
	ps.byID["example-ui"] = hp
	ps.mu.Unlock()
	verdict, why := ps.watchUpgrade(t.Context(), ps.reg.SnapshotExact("example-ui"), hp, nil, true)
	if verdict != watchRolledBack || !strings.Contains(why, "exit status 3") || installedVersion(h) != "1.0.0" {
		t.Fatalf("verdict=%d why=%q version=%s, want rollback to 1.0.0", verdict, why, installedVersion(h))
	}
}

// A startup failure rolls back to the previous package even when that package's stored manifest still declares the
// withdrawn host_integrations key: the rollback reads it with ParseStored.
func TestWatchUpgradeStartFailureRollsBackStoredWithdrawnManifest(t *testing.T) {
	h, _, _, mk, dir, mid := upgradeHub(t)
	autoUpgradeTo(t, h, mk, dir, mid, "1.1.0")

	// The previous package's manifest still carries the withdrawn key (an older release installed it).
	oldDir := filepath.Join(h.extensions.root, "installed", "example-ui", "1.0.0")
	manifestPath := extension.ManifestPath(oldDir)
	raw, err := os.ReadFile(manifestPath)
	if err != nil {
		t.Fatal(err)
	}
	var manifest map[string]any
	if err := json.Unmarshal(raw, &manifest); err != nil {
		t.Fatal(err)
	}
	manifest["host_integrations"] = map[string]any{}
	if err := os.WriteFile(manifestPath, mustJSON(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	// The test market is unsigned; use the legacy no-fingerprint allowance so the rollback reaches manifest parsing.
	store := h.store.(extension.Store)
	rows, err := store.Extensions(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for i := range rows {
		if rows[i].ID == "example-ui" {
			rows[i].PreviousPackageDigest = ""
			if err := store.PutExtension(t.Context(), rows[i]); err != nil {
				t.Fatal(err)
			}
		}
	}
	reg := extension.NewRegistry(h.extensions.root, store, nil, h.build.Number)
	reg.OnChange = h.extensions.changed
	if err := reg.Load(t.Context()); err != nil {
		t.Fatal(err)
	}
	ps := h.extensions
	ps.mu.Lock()
	ps.reg = reg
	old := ps.byID["example-ui"]
	delete(ps.byID, "example-ui")
	ps.mu.Unlock()
	if old != nil && old.proc != nil {
		old.proc.Stop()
	}
	p := host.Start(t.Context(), host.Spec{ID: "example-ui", Name: "example-ui", Command: "/bin/sh", Args: []string{"-c", "exit 3"}, OnCall: true})
	t.Cleanup(p.Stop)
	hp := &hubExtension{id: "example-ui", proc: p}
	ps.mu.Lock()
	ps.byID["example-ui"] = hp
	ps.mu.Unlock()
	verdict, why := ps.watchUpgrade(t.Context(), reg.SnapshotExact("example-ui"), hp, nil, true)
	if verdict != watchRolledBack || installedVersion(h) != "1.0.0" {
		t.Fatalf("verdict=%d why=%q version=%s, want rollback to 1.0.0", verdict, why, installedVersion(h))
	}
}

// Switched-off, setup-pending and declarations-only extensions have no process to start.
func TestWatchUpgradeWithoutProcessDoesNotStart(t *testing.T) {
	h, _, _, _, _, _ := upgradeHub(t)
	ps := h.extensions
	p := ps.reg.SnapshotExact("example-ui")
	for _, st := range []string{extensionDisabled, extensionNeedsSetup} {
		if v, _ := ps.watchUpgrade(t.Context(), p, &hubExtension{id: "example-ui", status: st}, nil, false); v != watchConfirmed {
			t.Fatalf("status=%q verdict=%d, want watchConfirmed", st, v)
		}
	}
	only := &extension.Extension{Record: extension.Record{ID: "example-ui"}, Manifest: &extension.Manifest{}}
	if v, _ := ps.watchUpgrade(t.Context(), only, &hubExtension{id: "example-ui", status: host.StateRunning}, nil, false); v != watchConfirmed {
		t.Fatalf("declarations-only verdict=%d, want watchConfirmed", v)
	}
}

// A runtime replacement while the watch holds the program supersedes it and releases the hold.
func TestWatchUpgradeSupersededReleasesHold(t *testing.T) {
	h, _, _, _, _, _ := upgradeHub(t)
	ps := h.extensions
	p := ps.reg.SnapshotExact("example-ui")
	proc := installStoppedProc(t, h, true)
	done := make(chan int, 1)
	go func() { v, _ := ps.watchUpgrade(t.Context(), p, ps.runtimeAt("example-ui"), nil, false); done <- v }()
	waitLong(t, "the hold starts the program", func() bool { st, _ := proc.Status(); return st != host.StateStopped })
	ps.mu.Lock()
	ps.byID["example-ui"] = &hubExtension{id: "example-ui"}
	ps.mu.Unlock()
	if v := <-done; v != watchSuperseded {
		t.Fatalf("verdict=%d, want watchSuperseded", v)
	}
	waitLong(t, "the released hold stops the program again", func() bool { st, _ := proc.Status(); return st == host.StateStopped })
}

// The hold/ready predicates cover every state × call-started × health_check combination.
func TestRapidUpgradeWatchDecision(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		state := rapid.SampledFrom([]string{host.StateStopped, host.StateStarting, host.StateRunning, host.StateError, "other"}).Draw(rt, "state")
		onCall, checks := rapid.Bool().Draw(rt, "on_call"), rapid.Bool().Draw(rt, "health_check")
		if got := upgradeWatchHolds(onCall, checks); got != (onCall && !checks) {
			rt.Fatalf("holds=%v onCall=%v checks=%v", got, onCall, checks)
		}
		want := state == host.StateRunning || state == host.StateStopped && onCall && checks
		if got := upgradeWatchReady(state, onCall, checks); got != want {
			rt.Fatalf("ready=%v state=%q onCall=%v checks=%v want=%v", got, state, onCall, checks, want)
		}
	})
}
