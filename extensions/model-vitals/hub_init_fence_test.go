package main

import (
	"context"
	"encoding/json"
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
