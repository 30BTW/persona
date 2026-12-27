package main

import (
	"context"
	"encoding/json"
	"errors"
	"math/rand"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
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
			_, gen := a.snapshot()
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
				if err := initCfg(`{"tags":["bad\u202etag"]}`); err == nil {
					t.Fatalf("seed %d invalid BiDi config accepted", seed)
				}
				if got := a.config(); !slices.Equal(got.Tags, before.Tags) || got.MinReactions != before.MinReactions {
					t.Fatalf("seed %d invalid init mutated config: %+v -> %+v", seed, before, got)
				}
				branches[2]++
			case 3:
				a.record(gen, nil)
				branches[3]++
			case 4:
				a.record(gen, errUnavailable)
				branches[4]++
			case 5:
				a.record(gen, context.Canceled)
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
		_, gen := a.snapshot()
		a.record(gen, nil)
		a.record(gen, errUnavailable)
		a.record(gen, context.Canceled)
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

type idleCloseTransport struct{ closes atomic.Int32 }

func (t *idleCloseTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("unused")
}

func (t *idleCloseTransport) CloseIdleConnections() { t.closes.Add(1) }

func TestRecordIgnoresStaleGenerationAndInitClosesIdle(t *testing.T) {
	a := newApp()
	rt := &idleCloseTransport{}
	a.client.http.Transport = rt

	_, gen0 := a.snapshot()
	if gen0 != 0 {
		t.Fatalf("initial generation = %d, want 0", gen0)
	}
	if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
		Config: json.RawMessage(`{"tags":["go"]}`),
	}}, nil); err != nil {
		t.Fatal(err)
	}
	if rt.closes.Load() != 1 {
		t.Fatalf("init closed idle connections %d times, want 1", rt.closes.Load())
	}
	_, gen1 := a.snapshot()
	if gen1 != gen0+1 {
		t.Fatalf("generation = %d, want %d", gen1, gen0+1)
	}

	// A late failure from the pre-init request must not overwrite reset state.
	a.record(gen0, errUnavailable)
	if _, present := a.status()["error"]; present {
		t.Fatalf("stale generation polluted status: %v", a.status())
	}
	if !a.lastOK.IsZero() {
		t.Fatal("stale generation wrote lastOK")
	}

	// The current generation still records normally.
	a.record(gen1, errUnavailable)
	if _, present := a.status()["error"]; !present {
		t.Fatal("current-generation error was ignored")
	}

	// A failed validation is not a lifecycle change: generation and pool stay.
	before := gen1
	if _, err := a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
		Config: json.RawMessage(`{"tags":["bad\u202etag"]}`),
	}}, nil); err == nil {
		t.Fatal("invalid config accepted")
	}
	_, gen2 := a.snapshot()
	if gen2 != before {
		t.Fatalf("invalid init bumped generation %d -> %d", before, gen2)
	}
}

func TestConcurrentInitAndGenerationRecordNoRace(t *testing.T) {
	f := newFakeDEV(t)
	a := f.app()

	const goroutines = 6
	const steps = 60
	var wg sync.WaitGroup
	for g := range goroutines {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range steps {
				if i%7 == 0 {
					raw := `{"tags":["programming"],"min_reactions":0}`
					if id%2 == 0 {
						raw = `{"tags":["go"],"min_reactions":3}`
					}
					_, _ = a.init(t.Context(), &ext.Init{InitializeParams: wire.InitializeParams{
						Config: json.RawMessage(raw),
					}}, nil)
				}
				c, gen := a.snapshot()
				_, _ = c.articles(t.Context(), "", 1)
				a.record(gen, errUnavailable)
				_ = a.status()
			}
		}(g)
	}
	wg.Wait()
	v, err := a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{})
	if err != nil {
		t.Fatalf("page after concurrent init: %v", err)
	}
	if err := wire.CheckView(v); err != nil {
		t.Fatalf("final view invalid: %v", err)
	}
}
