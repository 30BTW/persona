package main

import (
	"context"
	"encoding/json"
	"math/rand"
	"slices"
	"sync"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestConfigLifecycleProperty drives the configuration/status lifecycle with
// bounded seeded sequences while readers run concurrently. The per-branch
// counters plus an explicit forced branch pass are an anti-vacuity gate: a
// run that never exercises a lifecycle branch fails instead of passing vacuously.
func TestConfigLifecycleProperty(t *testing.T) {
	const seeds = 12
	for seed := range seeds {
		rng := rand.New(rand.NewSource(int64(seed*7919 + 101)))
		f := newFakeDEV(t)
		a := f.app()

		stop := make(chan struct{})
		var wg sync.WaitGroup
		for range 4 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for {
					select {
					case <-stop:
						return
					default:
					}
					_ = a.config()
					_ = a.status()
					_, _ = a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}})
				}
			}()
		}

		var branches [6]int
		initCfg := func(raw string) error {
			_, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
				Config: json.RawMessage(raw),
			}}, nil)
			return err
		}
		for range 40 {
			switch rng.Intn(6) {
			case 0:
				if err := initCfg(`{"tags":["programming"],"min_reactions":0}`); err != nil {
					t.Fatalf("seed %d valid init A: %v", seed, err)
				}
				branches[0]++
			case 1:
				if err := initCfg(`{"tags":["go","webdev"],"min_reactions":5}`); err != nil {
					t.Fatalf("seed %d valid init B: %v", seed, err)
				}
				branches[1]++
			case 2:
				before := a.config()
				if err := initCfg(`{"tags":["bad‮tag"]}`); err == nil {
					t.Fatalf("seed %d invalid BiDi config accepted", seed)
				}
				if got := a.config(); !slices.Equal(got.Tags, before.Tags) || got.MinReactions != before.MinReactions {
					t.Fatalf("seed %d invalid init mutated config: %+v -> %+v", seed, before, got)
				}
				branches[2]++
			case 3:
				a.record(nil)
				branches[3]++
			case 4:
				a.record(errUnavailable)
				branches[4]++
			case 5:
				a.record(context.Canceled)
				branches[5]++
			}
			if st := a.status(); st["state"] == "error" {
				if _, ok := st["error"].(string); !ok {
					t.Fatalf("seed %d status error not a string: %+v", seed, st)
				}
			}
		}

		// Anti-vacuity: force every lifecycle branch once per seed regardless of draws.
		if err := initCfg(`{"tags":["rust"]}`); err != nil {
			t.Fatal(err)
		}
		a.record(nil)
		a.record(errUnavailable)
		a.record(context.Canceled)
		if err := initCfg(`{"tags":["bad\u0000"]}`); err == nil {
			t.Fatal("control-character config accepted")
		}
		close(stop)
		wg.Wait()

		for i, n := range branches {
			if n == 0 {
				t.Fatalf("seed %d never exercised branch %d", seed, i)
			}
		}
	}
}
