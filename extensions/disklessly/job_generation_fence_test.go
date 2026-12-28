package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func closeAppWatcher(t *testing.T, a *app) {
	t.Helper()
	t.Cleanup(func() {
		a.mu.Lock()
		if a.stop != nil {
			close(a.stop)
			a.stop = nil
		}
		a.mu.Unlock()
	})
}

// clearStoreHomeDir keeps a test store isolated from the real host ~/.ssh/config after init swaps it.
func clearStoreHomeDir(a *app) {
	a.mu.Lock()
	a.store.homeDir = ""
	a.mu.Unlock()
}

func TestJobDropsResultAfterMachineConnectionChanges(t *testing.T) {
	a := newTestApp(t)
	if err := a.db().update(func(st *State, now time.Time) error {
		st.Machines = append(st.Machines, &Machine{ID: "box", Host: "box", Name: "box", Enabled: true})
		st.setCold("box", &ColdCatalog{MachineID: "box", State: ColdNoCLI, Total: 2})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	ok, _, err := a.startJob("box", jobRefresh, "test", func(ctx context.Context, sc *scratch, now time.Time) (string, error) {
		close(started)
		<-release
		sc.m.Reachable = true
		sc.m.Platform = "linux-amd64"
		sc.st.setCold("box", &ColdCatalog{MachineID: "box", State: ColdReady, Total: 42})
		return "检查完了", nil
	})
	if err != nil || !ok {
		t.Fatalf("startJob: ok=%v err=%v", ok, err)
	}
	<-started
	if err := a.db().update(func(st *State, _ time.Time) error {
		m := st.machine("box")
		m.Host = "new-box"
		m.Hostname = "new-box.example"
		m.User = "ops"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	close(release)
	a.waitJobs()

	if err := a.db().read(func(st *State) {
		m := st.machine("box")
		if m.Host != "new-box" || m.Hostname != "new-box.example" || m.User != "ops" {
			t.Fatalf("connection settings changed: %+v", m)
		}
		cat := st.cold("box")
		if cat == nil || cat.Total != 2 || cat.State != ColdNoCLI {
			t.Fatalf("stale job result was applied after the connection changed: %+v", cat)
		}
		if m.Platform == "linux-amd64" {
			t.Fatalf("stale platform was applied: %+v", m)
		}
	}); err != nil {
		t.Fatal(err)
	}
	job := a.jobSnapshot()["box"]
	if job.Err == "" || strings.Contains(job.Err, a.store.dir) {
		t.Fatalf("stale job error = %q, want a path-free explanation", job.Err)
	}
}

func TestJobDropsResultAfterDataDirChanges(t *testing.T) {
	a := newTestApp(t)
	closeAppWatcher(t, a)
	if err := a.db().update(func(st *State, now time.Time) error {
		st.Machines = append(st.Machines, &Machine{ID: "box", Host: "box", Name: "box", Enabled: true})
		st.setCold("box", &ColdCatalog{MachineID: "box", State: ColdNoCLI, Total: 2})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	ok, _, err := a.startJob("box", jobRefresh, "test", func(ctx context.Context, sc *scratch, now time.Time) (string, error) {
		close(started)
		<-release
		sc.st.setCold("box", &ColdCatalog{MachineID: "box", State: ColdReady, Total: 42})
		return "检查完了", nil
	})
	if err != nil || !ok {
		t.Fatalf("startJob: ok=%v err=%v", ok, err)
	}
	<-started

	dirB := t.TempDir()
	sB := newStore(dirB)
	sB.homeDir = ""
	sB.now = func() time.Time { return t0 }
	if err := sB.update(func(st *State, _ time.Time) error {
		st.Machines = append(st.Machines, &Machine{ID: "box", Host: "box", Name: "box", Enabled: true})
		st.setCold("box", &ColdCatalog{MachineID: "box", State: ColdNoCLI, Total: 9})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{
		Extension: &wire.ExtensionInfo{ID: "disklessly", DataDir: dirB},
	}}, nil); err != nil {
		t.Fatal(err)
	}
	clearStoreHomeDir(a)
	close(release)
	a.waitJobs()

	if err := a.db().read(func(st *State) {
		cat := st.cold("box")
		if cat == nil || cat.Total != 9 || cat.State != ColdNoCLI {
			t.Fatalf("stale job result from the old data directory was applied: %+v", cat)
		}
	}); err != nil {
		t.Fatal(err)
	}
	job := a.jobSnapshot()["box"]
	if job.Kind != "" || job.Err != "" || strings.Contains(job.Err, dirB) || strings.Contains(job.Err, a.store.dir) {
		t.Fatalf("old data directory job row remained after the switch: %+v", job)
	}
}

func TestJobDropsResultAfterDeleteAndReAdd(t *testing.T) {
	a := newTestApp(t)
	if err := a.db().update(func(st *State, now time.Time) error {
		st.Machines = append(st.Machines, &Machine{ID: "box", Host: "box", Name: "box", Enabled: true, Revision: "orig"})
		st.setCold("box", &ColdCatalog{MachineID: "box", State: ColdNoCLI, Total: 2})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	ok, _, err := a.startJob("box", jobRefresh, "test", func(ctx context.Context, sc *scratch, now time.Time) (string, error) {
		close(started)
		<-release
		sc.st.setCold("box", &ColdCatalog{MachineID: "box", State: ColdReady, Total: 42})
		return "检查完了", nil
	})
	if err != nil || !ok {
		t.Fatalf("startJob: ok=%v err=%v", ok, err)
	}
	<-started
	if err := a.db().update(func(st *State, now time.Time) error {
		if err := st.deleteMachine("box"); err != nil {
			return err
		}
		m, err := st.upsertMachine(MachineInput{ID: "box", Host: "box", Name: "box", Source: "manual"}, now)
		if err != nil {
			return err
		}
		m.Revision = "readded"
		st.setCold("box", &ColdCatalog{MachineID: "box", State: ColdNoCLI, Total: 3})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	close(release)
	a.waitJobs()
	if err := a.db().read(func(st *State) {
		cat := st.cold("box")
		if cat == nil || cat.Total != 3 || cat.State != ColdNoCLI {
			t.Fatalf("stale job result merged onto the re-added machine: %+v", cat)
		}
	}); err != nil {
		t.Fatal(err)
	}
}

func TestJobMergePreservesConcurrentFieldChanges(t *testing.T) {
	a := newTestApp(t)
	if err := a.db().update(func(st *State, now time.Time) error {
		st.Machines = append(st.Machines, &Machine{ID: "box", Host: "box", Name: "box", Enabled: true, Revision: "rev"})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	started, release := make(chan struct{}), make(chan struct{})
	ok, _, err := a.startJob("box", jobRefresh, "test", func(ctx context.Context, sc *scratch, now time.Time) (string, error) {
		close(started)
		<-release
		sc.m.Reachable = true
		sc.m.Platform = "linux-amd64"
		return "检查完了", nil
	})
	if err != nil || !ok {
		t.Fatalf("startJob: ok=%v err=%v", ok, err)
	}
	<-started
	if err := a.db().update(func(st *State, _ time.Time) error {
		m := st.machine("box")
		m.LastError = "concurrent error"
		m.ScanMode = "builtin-sh"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	close(release)
	a.waitJobs()
	if err := a.db().read(func(st *State) {
		m := st.machine("box")
		if m.Platform != "linux-amd64" || !m.Reachable {
			t.Fatalf("job's own changed fields not merged: %+v", m)
		}
		if m.LastError != "concurrent error" || m.ScanMode != "builtin-sh" {
			t.Fatalf("concurrent field changes were clobbered: %+v", m)
		}
	}); err != nil {
		t.Fatal(err)
	}
}

func TestDataDirChangeResetsOffloadCaches(t *testing.T) {
	box := newFakeBox()
	a := offloadApp(t, box)
	closeAppWatcher(t, a)
	probes := 0
	inner := box.run
	a.runner = func(ctx context.Context, m *Machine, script string, d time.Duration) (string, error) {
		if strings.Contains(script, "@@SECTION:INV_STATUS") {
			probes++
		}
		return inner(ctx, m, script, d)
	}
	call(t, a, "inventory", params(nil))
	if probes != 1 {
		t.Fatalf("first inventory probes = %d, want 1", probes)
	}
	dirB := t.TempDir()
	sB := newStore(dirB)
	sB.homeDir = ""
	sB.now = func() time.Time { return t0 }
	if err := sB.update(func(st *State, _ time.Time) error {
		st.Machines = append(st.Machines, &Machine{ID: "studio", Host: "studio", Name: "studio", Enabled: true, Platform: "darwin-arm64", Revision: "new"})
		st.setCold("studio", &ColdCatalog{MachineID: "studio", State: ColdReady, RefreshedAt: t0})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{
		Extension: &wire.ExtensionInfo{ID: "disklessly", DataDir: dirB},
	}}, nil); err != nil {
		t.Fatal(err)
	}
	clearStoreHomeDir(a)
	call(t, a, "inventory", params(nil))
	if probes != 2 {
		t.Fatalf("inventory after data directory change came from the old cache: probes = %d, want 2", probes)
	}
	if err := a.db().update(func(st *State, _ time.Time) error {
		st.machine("studio").Revision = "newer"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before := probes
	call(t, a, "run", params(map[string]any{"action": "restore", "items": []string{"file:f1"}, "dry_run": true}))
	if probes != before+1 {
		t.Fatalf("restore after machine instance change used the old inventory: probes %d -> %d", before, probes)
	}
}

func TestOffloadInventoryCacheInvalidatedOnConnectionChange(t *testing.T) {
	box := newFakeBox()
	a := offloadApp(t, box)
	probes := 0
	inner := box.run
	a.runner = func(ctx context.Context, m *Machine, script string, d time.Duration) (string, error) {
		if strings.Contains(script, "@@SECTION:INV_STATUS") {
			probes++
		}
		return inner(ctx, m, script, d)
	}
	call(t, a, "inventory", params(nil))
	if probes != 1 {
		t.Fatalf("first inventory probes = %d, want 1", probes)
	}
	call(t, a, "inventory", params(nil))
	if probes != 1 {
		t.Fatalf("cached inventory re-probed: probes = %d, want 1", probes)
	}
	if err := a.db().update(func(st *State, _ time.Time) error {
		m := st.machine("studio")
		m.Host = "studio-new"
		m.Hostname = "studio-new.example"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	call(t, a, "inventory", params(nil))
	if probes != 2 {
		t.Fatalf("inventory after connection change came from the stale cache: probes = %d, want 2", probes)
	}

	if err := a.db().update(func(st *State, _ time.Time) error {
		m := st.machine("studio")
		m.Host = "studio-restore"
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	before := probes
	call(t, a, "run", params(map[string]any{"action": "restore", "items": []string{"file:f1"}, "dry_run": true}))
	if probes != before+1 {
		t.Fatalf("restore used an inventory from the previous connection: probes %d -> %d", before, probes)
	}
}

// TestJobGenerationFenceProperty drives the background job state machine across deterministic
// seeds: each seed starts a job and then either leaves the machine alone, edits its connection
// settings, deletes it, swaps the data directory, or changes its cold index concurrently while the
// job is in flight. Only the unchanged case may merge the job's result; every stale generation
// must be fenced.
func TestJobGenerationFenceProperty(t *testing.T) {
	const seeds = 20
	var (
		applied, staleConfig, staleDeleted, staleStore, staleCold, jobsStarted int
	)
	for seed := 0; seed < seeds; seed++ {
		a := newTestApp(t)
		closeAppWatcher(t, a)
		if err := a.db().update(func(st *State, _ time.Time) error {
			st.Machines = append(st.Machines, &Machine{ID: "box", Host: "box", Name: "box", Enabled: true})
			st.setCold("box", &ColdCatalog{MachineID: "box", State: ColdNoCLI, Total: 2})
			return nil
		}); err != nil {
			t.Fatalf("seed %d: seed state: %v", seed, err)
		}
		started, release := make(chan struct{}), make(chan struct{})
		ok, _, err := a.startJob("box", jobRefresh, "test", func(ctx context.Context, sc *scratch, now time.Time) (string, error) {
			close(started)
			<-release
			sc.m.Reachable = true
			sc.m.Platform = "linux-amd64"
			sc.st.setCold("box", &ColdCatalog{MachineID: "box", State: ColdReady, Total: 42})
			return "检查完了", nil
		})
		if err != nil || !ok {
			t.Fatalf("seed %d: startJob ok=%v err=%v", seed, ok, err)
		}
		jobsStarted++
		<-started
		branch := seed % 5
		var dirB string
		switch branch {
		case 1:
			if err := a.db().update(func(st *State, _ time.Time) error {
				m := st.machine("box")
				m.Host = "changed-host"
				m.User = "changed-user"
				return nil
			}); err != nil {
				t.Fatalf("seed %d: edit connection: %v", seed, err)
			}
		case 2:
			if err := a.db().update(func(st *State, _ time.Time) error {
				return st.deleteMachine("box")
			}); err != nil {
				t.Fatalf("seed %d: delete machine: %v", seed, err)
			}
		case 3:
			dirB = t.TempDir()
			sB := newStore(dirB)
			sB.homeDir = ""
			sB.now = func() time.Time { return t0 }
			if err := sB.update(func(st *State, _ time.Time) error {
				st.Machines = append(st.Machines, &Machine{ID: "box", Host: "box", Name: "box", Enabled: true})
				st.setCold("box", &ColdCatalog{MachineID: "box", State: ColdNoCLI, Total: 9})
				return nil
			}); err != nil {
				t.Fatalf("seed %d: seed second store: %v", seed, err)
			}
			if _, err := a.init(context.Background(), &ext.Init{InitializeParams: wire.InitializeParams{
				Extension: &wire.ExtensionInfo{ID: "disklessly", DataDir: dirB},
			}}, nil); err != nil {
				t.Fatalf("seed %d: re-init: %v", seed, err)
			}
			clearStoreHomeDir(a)
		case 4:
			if err := a.db().update(func(st *State, now time.Time) error {
				st.setCold("box", &ColdCatalog{MachineID: "box", State: ColdReady, Total: 7, RefreshedAt: now})
				return nil
			}); err != nil {
				t.Fatalf("seed %d: concurrent cold change: %v", seed, err)
			}
		}
		close(release)
		a.waitJobs()
		job := a.jobSnapshot()["box"]
		if err := a.db().read(func(st *State) {
			m := st.machine("box")
			cat := st.cold("box")
			switch branch {
			case 0:
				if m == nil || cat == nil || cat.Total != 42 || cat.State != ColdReady || m.Platform != "linux-amd64" {
					t.Fatalf("seed %d: unchanged job result not applied: machine=%+v cold=%+v", seed, m, cat)
				}
				if job.Err != "" || job.Note != "检查完了" {
					t.Fatalf("seed %d: applied job outcome = err %q note %q", seed, job.Err, job.Note)
				}
				applied++
			case 1:
				if m == nil || m.Host != "changed-host" || m.User != "changed-user" {
					t.Fatalf("seed %d: changed connection overwritten: %+v", seed, m)
				}
				if cat == nil || cat.Total != 2 || cat.State != ColdNoCLI {
					t.Fatalf("seed %d: stale result applied after connection change: %+v", seed, cat)
				}
				if job.Err == "" {
					t.Fatalf("seed %d: stale connection change not reported", seed)
				}
				staleConfig++
			case 2:
				if m != nil {
					t.Fatalf("seed %d: deleted machine reappeared: %+v", seed, m)
				}
				if cat != nil {
					t.Fatalf("seed %d: deleted machine cold index reappeared: %+v", seed, cat)
				}
				if job.Err == "" {
					t.Fatalf("seed %d: deleted machine stale result not reported", seed)
				}
				staleDeleted++
			case 3:
				if cat == nil || cat.Total != 9 || cat.State != ColdNoCLI {
					t.Fatalf("seed %d: stale result crossed into the new data directory: %+v", seed, cat)
				}
				if m == nil || m.Platform == "linux-amd64" {
					t.Fatalf("seed %d: stale machine fields crossed into the new data directory: %+v", seed, m)
				}
				if job.Kind != "" {
					t.Fatalf("seed %d: old data directory job row remained: %+v", seed, job)
				}
				staleStore++
			case 4:
				if cat == nil || cat.Total != 7 || cat.State != ColdReady {
					t.Fatalf("seed %d: stale cold result overwrote the concurrent cold change: %+v", seed, cat)
				}
				if job.Err == "" {
					t.Fatalf("seed %d: concurrent cold conflict not reported", seed)
				}
				staleCold++
			}
		}); err != nil {
			t.Fatalf("seed %d: read final state: %v", seed, err)
		}
		if job.Err != "" && strings.Contains(job.Err, a.store.dir) {
			t.Fatalf("seed %d: stale job error leaked a path: %q", seed, job.Err)
		}
	}
	if jobsStarted != seeds {
		t.Fatalf("anti-vacuity: jobsStarted=%d seeds=%d", jobsStarted, seeds)
	}
	want := seeds / 5
	if applied != want || staleConfig != want || staleDeleted != want || staleStore != want || staleCold != want {
		t.Fatalf("anti-vacuity: applied=%d staleConfig=%d staleDeleted=%d staleStore=%d staleCold=%d want each %d",
			applied, staleConfig, staleDeleted, staleStore, staleCold, want)
	}
}
