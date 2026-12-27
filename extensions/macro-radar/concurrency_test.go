package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"
)

// TestStoreConcurrentWritersAndReaders hammers the store from many goroutines
// under -race; every operation must stay consistent and the file must reload.
func TestStoreConcurrentWritersAndReaders(t *testing.T) {
	a := hardeningApp(t)
	st := a.getStore()
	var wg sync.WaitGroup

	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 20; i++ {
				title := fmt.Sprintf("concurrent-%d-%d", g, i)
				ev, err := st.UpsertEvent(CustomEventInput{Title: title, Date: "2026-12-20"})
				if err != nil {
					t.Errorf("upsert %s: %v", title, err)
					return
				}
				if _, err := st.MutateEvent(ev.ID, func(e *Event) { e.Pinned = !e.Pinned }); err != nil {
					t.Errorf("mutate %s: %v", ev.ID, err)
					return
				}
				_ = st.Snapshot()
			}
		}(g)
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		for i := 0; i < 20; i++ {
			ev := Event{
				ID:          fmt.Sprintf("concurrent_merged_%d", i),
				Title:       "merged",
				Region:      "US",
				Kind:        kindData,
				Importance:  3,
				ScheduledAt: "2026-12-15T10:00:00+08:00",
				Date:        "2026-12-15",
			}
			if _, _, err := st.MergeSynced([]Event{ev}, nil, nil); err != nil {
				t.Errorf("merge: %v", err)
				return
			}
		}
	}()

	wg.Wait()

	reloaded, err := openStore(a.dataDir, hardeningLoc(), fixedClock)
	if err != nil {
		t.Fatalf("reload after concurrency: %v", err)
	}
	if len(reloaded.Snapshot().Events) == 0 {
		t.Fatal("events missing after concurrent writes")
	}
}

// TestGenerationGuardDiscardsStaleRefresh blocks a refresh in flight,
// re-initializes the app to a new store generation, then releases the refresh.
// The late result must be discarded; a following current-generation sync must
// still merge normally.
func TestGenerationGuardDiscardsStaleRefresh(t *testing.T) {
	loc := hardeningLoc()
	a := newTestApp(t)
	dir1 := t.TempDir()
	if err := a.setup(dir1, loc, defaultConfig(), nil); err != nil {
		t.Fatal(err)
	}
	gen1 := a.currentGeneration()

	started := make(chan struct{}, 1)
	release := make(chan struct{})
	payload := []byte(`{"code":20000,"data":{"items":[{
		"id":999,"public_date":1791000000,"country_id":"US","title":"Stale Generation Event",
		"importance":3,"calendar_key":"stale-gen","calendar_type":"FD"
	}]}}`)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		select {
		case started <- struct{}{}:
		default:
		}
		<-release
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	cfg := defaultConfig()
	no := false
	cfg.EnableFaireconomyFallback = &no
	cfg.EnableFedRSS = &no
	a.mu.Lock()
	a.cfg = cfg
	a.fetcher = &Fetcher{
		Client:         srv.Client(),
		WSCNBaseURL:    srv.URL + "/wscn",
		FaireconomyURL: srv.URL + "/ff",
		FedRSSURL:      srv.URL + "/fed",
		YahooBaseURL:   srv.URL + "/yahoo",
		UserAgent:      "generation-test",
	}
	a.mu.Unlock()

	done := make(chan int, 1)
	go func() {
		added, _, _ := a.syncNow(context.Background())
		done <- added
	}()

	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("background refresh never started")
	}

	dir2 := t.TempDir()
	if err := a.setup(dir2, loc, cfg, nil); err != nil {
		t.Fatal(err)
	}
	gen2 := a.currentGeneration()
	if gen2 == gen1 {
		t.Fatal("setup did not advance the generation")
	}

	close(release)
	select {
	case added := <-done:
		if added != 0 {
			t.Fatalf("stale-generation refresh merged %d events; want 0", added)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("stale refresh did not finish after release")
	}

	for _, ev := range a.getStore().Snapshot().Events {
		if ev.ID == "wscn_stale_gen" {
			t.Fatal("stale refresh wrote into the new generation store")
		}
	}

	// Positive control: the current generation still merges a fresh refresh.
	added, _, _ := a.syncNow(context.Background())
	if added == 0 {
		t.Fatal("current-generation sync should merge events")
	}
	found := false
	for _, ev := range a.getStore().Snapshot().Events {
		if ev.ID == "wscn_stale_gen" {
			found = true
		}
	}
	if !found {
		t.Fatal("current-generation event missing after fresh sync")
	}
}
