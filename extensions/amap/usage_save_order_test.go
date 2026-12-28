package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func readPersistedUsage(t *testing.T, path string) usage {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read usage file: %v", err)
	}
	var got usage
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("unmarshal usage file: %v", err)
	}
	return got
}

func TestUsageSaveNeverOverwritesNewerSnapshot(t *testing.T) {
	const (
		rounds     = 6
		concurrent = 24
	)
	for round := range rounds {
		dir := filepath.Join(t.TempDir(), "data")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		clock := newClock()
		c := newClient(testKey, dir, func(string, ...any) {})
		c.now = clock.now
		c.load()

		until := nextMidnight(clock.now())
		start := make(chan struct{})
		var wg sync.WaitGroup
		for i := range concurrent {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				<-start
				c.count(groupSearch)
				if idx == concurrent/2 {
					c.block(groupSearch, until, "DAILY_QUERY_OVER_LIMIT")
				}
			}(i)
		}
		close(start)
		wg.Wait()

		got := readPersistedUsage(t, c.file)
		if got.Counts[groupSearch] != concurrent {
			t.Fatalf("round %d: persisted search count = %d, want %d (older snapshot overwrote newer write)",
				round, got.Counts[groupSearch], concurrent)
		}
		if gotUntil, ok := got.Blocked[groupSearch]; !ok || !gotUntil.Equal(until) {
			t.Fatalf("round %d: persisted search quota block = (%v, %v), want %v",
				round, gotUntil, ok, until)
		}
	}
}

func TestUsageSaveOlderGenerationCannotClobberNewerClient(t *testing.T) {
	const rounds = 6
	keyA := strings.Repeat("a", 32)
	keyB := strings.Repeat("b", 32)

	for round := range rounds {
		dir := filepath.Join(t.TempDir(), "data")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		clock := newClock()
		a := newApp()
		a.probe = false
		a.logf = func(string, ...any) {}
		a.tune = func(c *client) {
			c.now = clock.now
		}
		initWith := func(key string) *client {
			in := &ext.Init{InitializeParams: wire.InitializeParams{
				Secrets: map[string]string{keySecret: key},
				Config:  json.RawMessage(`{}`),
				Extension: &wire.ExtensionInfo{
					DataDir: dir,
				},
			}}
			if _, err := a.init(context.Background(), in, nil); err != nil {
				t.Fatalf("round %d init: %v", round, err)
			}
			cl, _ := a.snapshot()
			return cl
		}

		oldCl := initWith(keyA)
		const oldWriters = 12
		start := make(chan struct{})
		var oldWG sync.WaitGroup
		for range oldWriters {
			oldWG.Add(1)
			go func() {
				defer oldWG.Done()
				<-start
				oldCl.count(groupSearch)
			}()
		}

		close(start)
		newCl := initWith(keyB)
		newCl.count(groupLBS)
		oldWG.Wait()

		got := readPersistedUsage(t, newCl.file)
		if got.Key != fingerprint(keyB) {
			t.Fatalf("round %d: persisted usage key = %q, want new generation %q (old generation clobbered disk)",
				round, got.Key, fingerprint(keyB))
		}
		if got.Counts[groupLBS] != 1 {
			t.Fatalf("round %d: persisted lbs count = %d, want 1", round, got.Counts[groupLBS])
		}
	}
}

func TestUsageSaveWithNilLogfDoesNotPanicOnError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root bypasses directory write permissions")
	}
	dir := filepath.Join(t.TempDir(), "locked")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	c := &client{
		file: filepath.Join(dir, "usage.json"),
		logf: nil,
		now:  time.Now,
		usage: usage{
			Month:  "2026-12",
			Key:    "fingerprint",
			Counts: map[group]int{groupSearch: 1},
		},
	}
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	c.save()
}

func TestUsageSaveInvariantsRapid(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		dir := filepath.Join(t.TempDir(), "data")
		if err := os.MkdirAll(dir, 0o700); err != nil {
			rt.Fatal(err)
		}
		clock := newClock()
		a := newApp()
		a.probe = false
		a.logf = func(string, ...any) {}
		a.tune = func(c *client) {
			c.now = clock.now
		}

		initKey := func(idx int) *client {
			key := fmt.Sprintf("rapid-key-%022d", idx)
			in := &ext.Init{InitializeParams: wire.InitializeParams{
				Secrets: map[string]string{keySecret: key},
				Config:  json.RawMessage(`{}`),
				Extension: &wire.ExtensionInfo{
					DataDir: dir,
				},
			}}
			if _, err := a.init(context.Background(), in, nil); err != nil {
				rt.Fatalf("init failed: %v", err)
			}
			cl, _ := a.snapshot()
			return cl
		}

		keyIdx := 0
		cur := initKey(keyIdx)
		steps := rapid.IntRange(2, 8).Draw(rt, "steps")
		for step := range steps {
			op := rapid.IntRange(0, 2).Draw(rt, fmt.Sprintf("op_%d", step))
			switch op {
			case 0:
				// Concurrent count and block updates on the current client.
				workers := rapid.IntRange(2, 6).Draw(rt, fmt.Sprintf("workers_%d", step))
				chosen := make([]group, workers)
				blockIdx := rapid.IntRange(-1, workers-1).Draw(rt, fmt.Sprintf("block_idx_%d", step))
				for i := range workers {
					chosen[i] = groups[rapid.IntRange(0, len(groups)-1).Draw(rt, fmt.Sprintf("g_%d_%d", step, i))]
				}
				until := nextMidnight(clock.now())
				start := make(chan struct{})
				var wg sync.WaitGroup
				for i := range workers {
					wg.Add(1)
					go func(i int) {
						defer wg.Done()
						<-start
						cur.count(chosen[i])
						if i == blockIdx {
							cur.block(chosen[i], until, "DAILY_QUERY_OVER_LIMIT")
						}
					}(i)
				}
				close(start)
				wg.Wait()
			case 1:
				// Rotate client while retired generation attempts late saves, then persist from the new client.
				retired := cur
				keyIdx++
				retiredWorkers := rapid.IntRange(1, 4).Draw(rt, fmt.Sprintf("retired_%d", step))
				start := make(chan struct{})
				var wg sync.WaitGroup
				for range retiredWorkers {
					wg.Add(1)
					go func() {
						defer wg.Done()
						<-start
						retired.count(groupSearch)
					}()
				}
				close(start)
				cur = initKey(keyIdx)
				cur.count(groups[rapid.IntRange(0, len(groups)-1).Draw(rt, fmt.Sprintf("new_g_%d", step))])
				wg.Wait()
			case 2:
				// Advance into the next month and record a new count.
				clock.advance(35 * 24 * time.Hour)
				cur.count(groups[rapid.IntRange(0, len(groups)-1).Draw(rt, fmt.Sprintf("roll_g_%d", step))])
			}

			// Invariant: after each synchronized wave, usage.json on disk must match the active client's
			// in-memory state (no lost counts, no lost active blocks, no stale generation fingerprint).
			_, _, mem := cur.state()
			raw, err := os.ReadFile(cur.file)
			if err != nil {
				rt.Fatalf("step %d read usage: %v", step, err)
			}
			var disk usage
			if err := json.Unmarshal(raw, &disk); err != nil {
				rt.Fatalf("step %d unmarshal usage: %v", step, err)
			}
			if disk.Key != mem.Key {
				rt.Fatalf("step %d disk key = %q, want %q", step, disk.Key, mem.Key)
			}
			if disk.Month != mem.Month {
				rt.Fatalf("step %d disk month = %q, want %q", step, disk.Month, mem.Month)
			}
			for _, g := range groups {
				if disk.Counts[g] != mem.Counts[g] {
					rt.Fatalf("step %d group %s disk count = %d, want %d", step, g, disk.Counts[g], mem.Counts[g])
				}
				memUntil, memBlocked := mem.Blocked[g]
				diskUntil, diskBlocked := disk.Blocked[g]
				if memBlocked != (diskBlocked && diskUntil.After(clock.now())) {
					rt.Fatalf("step %d group %s disk blocked = (%v, %v), want (%v, %v)",
						step, g, diskBlocked, diskUntil, memBlocked, memUntil)
				}
				if memBlocked && !diskUntil.Equal(memUntil) {
					rt.Fatalf("step %d group %s disk block until = %v, want %v", step, g, diskUntil, memUntil)
				}
			}
		}
	})
}
