package main

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"
)

// propertySeeds is the number of deterministic seeds the bounded state-machine
// property tests run.
const propertySeeds = 12

// TestStoreStatePropertySeeds drives the alerts persistence state machine with
// seeded add/remove/read sequences. Every mutation is read back from disk and
// compared with the in-memory model, so a save that loses, reorders or corrupts
// state fails. Per-seed and global anti-vacuity counters prove the random walk
// actually mutates and verifies state rather than skipping everything.
func TestStoreStatePropertySeeds(t *testing.T) {
	const iterations = 40
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	var totalAdds, totalRemoves, totalReads int

	for seed := 1; seed <= propertySeeds; seed++ {
		t.Run(fmt.Sprintf("seed-%02d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewSource(int64(seed)*7919 + 1))
			dir := t.TempDir()
			as := &alerts{path: filepath.Join(dir, "alerts.json")}
			var model []Alert
			adds, removes, reads := 0, 0, 0

			for i := 0; i < iterations; i++ {
				a := Alert{
					ID:      fmt.Sprintf("s%d-%d", seed, i),
					Ref:     fmt.Sprintf("okx:P%d-%d", seed, i),
					Kind:    "above",
					Value:   100 + float64(i),
					Created: created,
				}
				if err := as.add(a); err != nil {
					t.Fatalf("seed %d add %d failed: %v", seed, i, err)
				}
				model = append(model, a)
				adds++

				// A deterministic every-third removal plus a seeded random one
				// keeps the model well under alertsMost while exercising deletes.
				if i%3 == 0 || rng.Intn(2) == 0 {
					if idx := rng.Intn(len(model)); idx >= 0 {
						id := model[idx].ID
						if _, ok, err := as.remove(id); err != nil || !ok {
							t.Fatalf("seed %d remove %s: ok=%v err=%v", seed, id, ok, err)
						}
						model = append(model[:idx], model[idx+1:]...)
						removes++
					}
				}

				got, ok := readState[[]Alert](as.path, noopLog)
				if !ok {
					t.Fatalf("seed %d step %d: state unreadable after mutation", seed, i)
				}
				if !reflect.DeepEqual(got, model) {
					t.Fatalf("seed %d step %d: disk state diverged from memory\nwant=%+v\ngot=%+v", seed, i, model, got)
				}
				reads++

				entries, err := os.ReadDir(dir)
				if err != nil {
					t.Fatal(err)
				}
				for _, e := range entries {
					if filepath.Ext(e.Name()) == ".tmp" {
						t.Fatalf("temporary file left behind: %s", e.Name())
					}
				}
			}

			if info, err := os.Stat(as.path); err != nil || info.Mode().Perm() != 0o600 {
				t.Fatalf("state file mode = %v err=%v, want 0600", info.Mode(), err)
			}
			if adds != iterations {
				t.Fatalf("seed %d: only %d adds", seed, adds)
			}
			if removes < iterations/3 {
				t.Fatalf("seed %d: only %d removals, anti-vacuity failed", seed, removes)
			}
			if reads != iterations {
				t.Fatalf("seed %d: only %d read-backs", seed, reads)
			}
			totalAdds += adds
			totalRemoves += removes
			totalReads += reads
		})
	}

	if totalAdds != propertySeeds*iterations {
		t.Fatalf("global anti-vacuity: %d adds", totalAdds)
	}
	if totalReads != propertySeeds*iterations {
		t.Fatalf("global anti-vacuity: %d reads", totalReads)
	}
	if totalRemoves < propertySeeds*(iterations/3) {
		t.Fatalf("global anti-vacuity: only %d removals", totalRemoves)
	}
}

// TestReadRefsCapPropertySeeds feeds more than watchMost seeded, partly invalid
// references and asserts every result is valid, unique and bounded.
func TestReadRefsCapPropertySeeds(t *testing.T) {
	fx := newFakeOKX(t)
	p := newPlugin(t.Logf)
	p.srcs = sources{newOKX(fx.srv.URL)}

	for seed := 1; seed <= propertySeeds; seed++ {
		t.Run(fmt.Sprintf("seed-%02d", seed), func(t *testing.T) {
			rng := rand.New(rand.NewSource(int64(seed)*104729 + 7))
			n := watchMost + 5 + rng.Intn(200)
			list := make([]string, 0, n)
			for i := 0; i < n; i++ {
				if rng.Intn(5) == 0 {
					list = append(list, "not a code")
				} else {
					list = append(list, fmt.Sprintf("C%d-%d", seed, i))
				}
			}
			got := p.readRefs(list)
			if len(got) != watchMost {
				t.Fatalf("seed %d: %d refs, want cap %d (input %d)", seed, len(got), watchMost, n)
			}
			seen := map[Ref]struct{}{}
			for _, r := range got {
				if _, dup := seen[r]; dup {
					t.Fatalf("seed %d: duplicate ref %v", seed, r)
				}
				seen[r] = struct{}{}
				if r.Source != "okx" || r.Symbol == "" {
					t.Fatalf("seed %d: invalid ref %v", seed, r)
				}
			}
		})
	}
}

// TestStoreConcurrentAddRemoveRace hammers the alert store from several
// goroutines; it is run under -race and proves disk and memory agree afterwards.
func TestStoreConcurrentAddRemoveRace(t *testing.T) {
	dir := t.TempDir()
	as := &alerts{path: filepath.Join(dir, "alerts.json")}
	created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

	const goroutines, per = 8, 40
	var wg sync.WaitGroup
	for g := 0; g < goroutines; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < per; i++ {
				id := fmt.Sprintf("g%d-%d", g, i)
				a := Alert{
					ID:      id,
					Ref:     fmt.Sprintf("okx:G%d-%d", g, i),
					Kind:    "above",
					Value:   100 + float64(i),
					Created: created,
				}
				_ = as.add(a)
				if i%4 == 0 {
					_, _, _ = as.remove(id)
				}
				_ = as.all()
			}
		}(g)
	}
	wg.Wait()

	got, ok := readState[[]Alert](as.path, noopLog)
	if !ok {
		t.Fatal("state unreadable after concurrent operations")
	}
	mem := as.all()
	if !reflect.DeepEqual(got, mem) {
		t.Fatalf("disk and memory diverged: disk=%d mem=%d", len(got), len(mem))
	}
}
