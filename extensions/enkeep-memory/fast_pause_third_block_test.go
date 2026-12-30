package main

import (
	"context"
	"encoding/json"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/curate"
	"github.com/nwverse/persona-extensions/extensions/enkeep-memory/internal/store"
)

func TestFastRunsWhileBackgroundPausedOnlyWhenItsOwnSwitchIsOn(t *testing.T) {
	for _, tc := range []struct {
		name        string
		fastMinutes int
		wantCalls   int32
	}{
		{name: "fast on", fastMinutes: 10, wantCalls: 1},
		{name: "fast off", fastMinutes: 0, wantCalls: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st, err := store.Open(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			now := time.Date(2026, 12, 20, 4, 0, 0, 0, time.UTC)
			cfg := curate.Defaults()
			cfg.PauseBackground = true
			cfg.FastMinutes = tc.fastMinutes
			cfg.BackfillDays = 0
			a := newApp()
			a.c = &curate.Curator{St: st, Cfg: cfg, Loc: time.UTC, Now: func() time.Time { return now }, Live: &curate.Live{}}
			a.fastStartupDelay = time.Millisecond
			a.fastRunTimeout = 5 * time.Second
			var calls atomic.Int32
			a.fastRun = func(context.Context) error {
				calls.Add(1)
				return nil
			}
			t.Cleanup(a.Close)

			a.tick(context.Background())
			done := make(chan struct{})
			go func() {
				a.fastWG.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(15 * time.Second):
				t.Fatal("fastWG did not finish")
			}
			if got := calls.Load(); got != tc.wantCalls {
				t.Fatalf("fast calls = %d, want %d", got, tc.wantCalls)
			}
		})
	}
}

func TestFastEnableWatermarkOnlyOnZeroToPositiveTransition(t *testing.T) {
	if got := curate.Defaults().FastMinutes; got != 0 {
		t.Fatalf("default fast_minutes = %d, want 0", got)
	}
	cfg := curate.Defaults()
	cfg.FastMinutes = 10
	a := &app{c: &curate.Curator{Cfg: cfg}}
	apply := func(minutes int) {
		t.Helper()
		raw, _ := json.Marshal(map[string]int{"fast_minutes": minutes})
		if err := a.UpdateConfig(raw); err != nil {
			t.Fatal(err)
		}
	}

	apply(10) // positive -> positive: a restart/reload must not arm.
	if a.c.FastArmPending() {
		t.Fatal("unchanged enabled switch armed the no-backfill watermark")
	}
	apply(0)
	if a.c.FastArmPending() {
		t.Fatal("switching off armed the watermark")
	}
	apply(10)
	if !a.c.FastArmPending() {
		t.Fatal("0 -> enabled did not arm the no-backfill watermark")
	}
}
