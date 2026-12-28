package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"
)

// TestStoreConcurrentReadsUpdatesAndColdAccess exercises the store under the race detector with
// concurrent renders, state updates, cold index writes and cold loads.
func TestStoreConcurrentReadsUpdatesAndColdAccess(t *testing.T) {
	dir := t.TempDir()
	s := newStore(dir)
	s.homeDir = ""
	s.now = func() time.Time { return t0 }
	if err := s.update(func(st *State, now time.Time) error {
		if _, err := st.upsertMachine(MachineInput{ID: "m0", Host: "m0", Name: "m0", Source: "manual"}, now); err != nil {
			return err
		}
		st.setCold("m0", &ColdCatalog{MachineID: "m0", State: ColdReady, Total: 1,
			Entries: []ColdEntry{{ID: "e0", Title: "t", State: "archived", Local: true}}})
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	const workers = 8
	const iters = 12
	var wg sync.WaitGroup
	errs := make(chan error, workers*iters)
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func(w int) {
			defer wg.Done()
			for i := 0; i < iters; i++ {
				switch (w + i) % 4 {
				case 0:
					if err := s.read(func(st *State) {
						_ = st.machine("m0")
						_ = st.cold("m0")
						_ = st.statuses()
					}); err != nil {
						errs <- err
					}
				case 1:
					if err := s.update(func(st *State, now time.Time) error {
						st.History = slices.Insert(st.History, 0, &CleanRecord{
							ID: fmt.Sprintf("h-%d-%d", w, i), Summary: "ok", CreatedAt: now,
						})
						if len(st.History) > maxHistoryItems {
							st.History = st.History[:maxHistoryItems]
						}
						return nil
					}); err != nil {
						errs <- err
					}
				case 2:
					if err := s.update(func(st *State, now time.Time) error {
						st.setCold("m0", &ColdCatalog{
							MachineID: "m0", State: ColdReady, Total: i + 1, RefreshedAt: now,
							Entries: []ColdEntry{{ID: fmt.Sprintf("e-%d-%d", w, i), Title: "t", State: "archived", Local: true}},
						})
						return nil
					}); err != nil {
						errs <- err
					}
				case 3:
					if err := s.read(func(st *State) {
						if st.cold("m0") == nil {
							errs <- errors.New("cold index missing during concurrent reads")
						}
					}); err != nil {
						errs <- err
					}
				}
			}
		}(w)
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent store op: %v", err)
	}
	if err := s.read(func(st *State) {
		if len(st.History) > maxHistoryItems {
			t.Fatalf("history grew past its cap: %d", len(st.History))
		}
		if st.cold("m0") == nil {
			t.Fatal("cold index lost after concurrent access")
		}
	}); err != nil {
		t.Fatal(err)
	}
	if left := tempFilesIn(t, dir); len(left) != 0 {
		t.Fatalf("temporary files left behind: %v", left)
	}
}

// TestOffloadJobStatusAndCancelConcurrent polls a running offload job and cancels it while its
// item is in flight, under the race detector.
func TestOffloadJobStatusAndCancelConcurrent(t *testing.T) {
	box := newFakeBox()
	box.gate = make(chan struct{})
	box.started = make(chan string, 4)
	a := offloadApp(t, box)
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(box.gate) }) }
	t.Cleanup(release)

	res := call(t, a, "run", params(map[string]any{
		"action": "offload",
		"paths":  []string{fakeHome + "/Movies/Big.mov"},
	}))
	if res["status"] != "started" {
		t.Fatalf("run status = %v", res)
	}
	jobID, _ := res["job"].(string)
	if jobID == "" {
		t.Fatalf("run returned no job: %v", res)
	}
	<-box.started
	rawJob, _ := json.Marshal(params(map[string]any{"job": jobID}))

	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for range 4 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 8 {
				out, err := a.offload(context.Background(), "job", rawJob)
				if err != nil {
					errs <- err
					continue
				}
				m, ok := out.(map[string]any)
				if !ok || m["state"] == nil {
					errs <- fmt.Errorf("unexpected job status %#v", out)
				}
			}
		}()
	}
	for range 2 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := a.offload(context.Background(), "cancel", rawJob); err != nil {
				errs <- err
			}
		}()
	}
	release()
	a.waitJobs()
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent offload call: %v", err)
	}
	out, err := a.offload(context.Background(), "job", rawJob)
	if err != nil {
		t.Fatal(err)
	}
	m := out.(map[string]any)
	if state := m["state"]; state != ojDone && state != ojCanceled {
		t.Fatalf("final job state = %v, want done or canceled", state)
	}
}
