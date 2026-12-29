package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type barrierLister struct {
	entered  chan struct{}
	release  chan struct{}
	machines []hubMachine
}

func (b *barrierLister) Machines(context.Context) ([]hubMachine, error) {
	select {
	case b.entered <- struct{}{}:
	default:
	}
	<-b.release
	return b.machines, nil
}

func hubInitParams(dir string, machines []string, tz string) *ext.Init {
	cfg, _ := json.Marshal(configSpec{Machines: machines, Timezone: tz})
	return &ext.Init{InitializeParams: wire.InitializeParams{
		Config:    cfg,
		Extension: &wire.ExtensionInfo{DataDir: dir},
	}}
}

func TestHubInitConcurrentReinitNoDataRace(t *testing.T) {
	dir := t.TempDir()
	a := newApp(dir)
	t.Cleanup(func() {
		a.mu.Lock()
		if a.stop != nil {
			close(a.stop)
			a.stop = nil
		}
		a.mu.Unlock()
	})

	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				var hub *ext.Hub
				if (i+id)%2 == 0 {
					hub = &ext.Hub{}
				}
				_, _ = a.init(context.Background(), hubInitParams(dir, []string{"m-1"}, "UTC"), hub)
			}
		}(g)
	}
	wg.Wait()
}

func TestHubFetchKnownMachinesFencesStaleLister(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	oldLister := &barrierLister{
		entered:  make(chan struct{}, 1),
		release:  make(chan struct{}),
		machines: []hubMachine{{ID: "m-stale", Name: "Stale Box", Online: true}},
	}
	a := newApp(dir)
	a.now = func() time.Time { return now }
	a.lister = oldLister

	done := make(chan []hubMachine, 1)
	go func() {
		done <- a.fetchKnownMachines(context.Background())
	}()
	<-oldLister.entered

	// Re-init clears cached machines and replaces the lister while oldLister is in flight.
	if _, err := a.init(context.Background(), hubInitParams(dir, []string{"m-new"}, "UTC"), nil); err != nil {
		close(oldLister.release)
		t.Fatal(err)
	}
	close(oldLister.release)
	<-done

	a.mu.Lock()
	gotKnown := append([]hubMachine(nil), a.known...)
	gotKnownAt := a.knownAt
	a.mu.Unlock()

	if len(gotKnown) != 0 || !gotKnownAt.IsZero() {
		t.Fatalf("stale lister overwrote post-init known cache: known=%+v knownAt=%v", gotKnown, gotKnownAt)
	}
}

func TestHubSyncAllFencesTimezoneChangeDuringRPC(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	caller := &barrierNodeCaller{
		entered: make(chan struct{}),
		release: make(chan struct{}),
		snap: Snapshot{
			Version:     1,
			GeneratedAt: now.Format(time.RFC3339),
			Today:       "2026-12-27",
			Zone:        "UTC",
			Days:        RetentionDays,
			Rows: []AggRow{
				{Date: "2026-12-27", Runtime: RuntimeCodex, Model: "utc-model", Effort: "high", Counters: Counters{Steps: 3}},
			},
		},
	}

	a := newApp(t.TempDir())
	a.now = func() time.Time { return now }
	a.cfg = configSpec{Machines: []string{"m-1"}, Timezone: "UTC"}
	a.nodes = caller
	a.lister = &fakeLister{machines: []hubMachine{{ID: "m-1", Name: "Workstation", Online: true}}}

	done := make(chan bool, 1)
	go func() {
		done <- a.syncAll(context.Background(), 2*time.Second)
	}()

	<-caller.entered
	// Switch timezone while the UTC-bucketed RPC is still in flight.
	a.mu.Lock()
	a.cfg.Timezone = "Asia/Tokyo"
	a.lastSyncAt = time.Time{}
	a.mu.Unlock()
	close(caller.release)

	if changed := <-done; changed {
		t.Fatalf("syncAll must discard snapshot fetched for superseded timezone")
	}
	a.mu.Lock()
	_, exists := a.state.Machines["m-1"]
	lastSync := a.lastSyncAt
	a.mu.Unlock()
	if exists {
		t.Fatalf("stale UTC snapshot was stored after timezone switched to Asia/Tokyo")
	}
	if !lastSync.IsZero() {
		t.Fatalf("lastSyncAt was updated by discarded stale-timezone sync: %v", lastSync)
	}
}

func TestHubInitFailedConfigPreservesActiveLoop(t *testing.T) {
	dir := t.TempDir()
	a := newApp(dir)
	if _, err := a.init(context.Background(), hubInitParams(dir, []string{"m-1"}, "UTC"), nil); err != nil {
		t.Fatalf("initial init: %v", err)
	}
	a.mu.Lock()
	activeStop := a.stop
	activeGen := a.initGen
	a.mu.Unlock()
	if activeStop == nil {
		t.Fatalf("expected non-nil stop channel after init")
	}
	t.Cleanup(func() {
		a.mu.Lock()
		if a.stop != nil {
			close(a.stop)
			a.stop = nil
		}
		a.mu.Unlock()
	})

	badInit := &ext.Init{InitializeParams: wire.InitializeParams{
		Config:    json.RawMessage(`{"machines": "not-an-array"}`),
		Extension: &wire.ExtensionInfo{DataDir: dir},
	}}
	if _, err := a.init(context.Background(), badInit, nil); err == nil {
		t.Fatalf("expected config decode error on malformed settings")
	}

	select {
	case <-activeStop:
		t.Fatalf("failed re-init closed the active sync loop stop channel")
	default:
	}
	a.mu.Lock()
	gotGen := a.initGen
	gotStop := a.stop
	a.mu.Unlock()
	if gotGen != activeGen || gotStop != activeStop {
		t.Fatalf("failed re-init mutated active generation/stop: gen=%d want %d", gotGen, activeGen)
	}
}

type twoPhaseNodes struct {
	fastSnap  Snapshot
	m2Entered chan struct{}
	m2Release chan struct{}
	m2Snap    Snapshot
}

func (n *twoPhaseNodes) Call(_ context.Context, machine, _ string, _ any, out any) error {
	var src Snapshot
	switch machine {
	case "m-1":
		src = n.fastSnap
	case "m-2":
		close(n.m2Entered)
		<-n.m2Release
		src = n.m2Snap
	default:
		return errors.New("unknown machine")
	}
	b, err := json.Marshal(src)
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func TestHubSyncAllFencesStaleReturnAndSnapshotWriteOnReinit(t *testing.T) {
	now := time.Date(2026, 12, 27, 14, 0, 0, 0, time.UTC)
	dir1 := t.TempDir()
	dir2 := t.TempDir()
	snap := Snapshot{
		Version:     1,
		GeneratedAt: now.Format(time.RFC3339),
		Today:       "2026-12-27",
		Zone:        "UTC",
		Days:        RetentionDays,
		Rows: []AggRow{
			{Date: "2026-12-27", Runtime: RuntimeCodex, Model: "gpt-fence", Effort: "high", Counters: Counters{Steps: 2}},
		},
	}
	nodes := &twoPhaseNodes{
		fastSnap:  snap,
		m2Entered: make(chan struct{}),
		m2Release: make(chan struct{}),
		m2Snap:    snap,
	}

	a := newApp(dir1)
	a.now = func() time.Time { return now }
	a.cfg = configSpec{Machines: []string{"m-1", "m-2"}, Timezone: "UTC"}
	a.nodes = nodes
	a.lister = &fakeLister{machines: []hubMachine{
		{ID: "m-1", Name: "Box 1", Online: true},
		{ID: "m-2", Name: "Box 2", Online: true},
	}}

	done := make(chan bool, 1)
	go func() {
		done <- a.syncAll(context.Background(), 2*time.Second)
	}()

	<-nodes.m2Entered
	deadline := time.Now().Add(2 * time.Second)
	for {
		a.mu.Lock()
		_, hasM1 := a.state.Machines["m-1"]
		a.mu.Unlock()
		if hasM1 {
			break
		}
		if time.Now().After(deadline) {
			close(nodes.m2Release)
			t.Fatalf("timed out waiting for m-1 to finish")
		}
		time.Sleep(5 * time.Millisecond)
	}

	if _, err := a.init(context.Background(), hubInitParams(dir2, []string{"m-other"}, "UTC"), nil); err != nil {
		close(nodes.m2Release)
		t.Fatalf("re-init: %v", err)
	}
	close(nodes.m2Release)

	if changed := <-done; changed {
		t.Fatalf("superseded syncAll returned changed=true after initGen advanced")
	}
	if _, err := os.Stat(filepath.Join(dir1, hubSnapshotFileName)); !os.IsNotExist(err) {
		t.Fatalf("superseded syncAll wrote snapshot.json into old dir1: err=%v", err)
	}
	if _, err := os.Stat(filepath.Join(dir2, hubSnapshotFileName)); !os.IsNotExist(err) {
		t.Fatalf("superseded syncAll wrote snapshot.json into new dir2: err=%v", err)
	}
}

func TestHubSyncLoopExitsOnContextCancel(t *testing.T) {
	a := newApp(t.TempDir())
	ctx, cancel := context.WithCancel(context.Background())
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		a.syncLoop(ctx, stop, 1)
	}()

	cancel()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		close(stop)
		t.Fatalf("syncLoop did not exit promptly after parent context cancellation")
	}
}
