package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// TestStorePersistenceStateMachineProperty runs deterministic bounded state-machine transitions
// over the state file, the per-machine cold indexes and their cache: machine upserts, cold index
// writes and drops, history inserts and reloads, legacy null-slice inputs, bounded reads and
// symlink refusal. Invariants are checked after every step and anti-vacuity counters require every
// branch to have actually run.
func TestStorePersistenceStateMachineProperty(t *testing.T) {
	const (
		seeds = 20
		steps = 20
	)
	var (
		legacyLoaded     int
		reads            int
		upserts          int
		coldWrites       int
		coldDrops        int
		coldFilesDeleted int
		historyWrites    int
		boundedRejects   int
		symlinkRejected  int
	)
	symlinkAvailable := symlinksAvailable(t)
	allColdIDs := []string{"m0", "m1", "m2"}

	for seed := 0; seed < seeds; seed++ {
		dir := t.TempDir()
		s := newStore(dir)
		s.homeDir = ""
		s.now = func() time.Time { return t0 }
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		legacyState := `{"machines":null,"scans":null,"history":null,"deleted_machines":null}`
		if err := os.WriteFile(s.path(), []byte(legacyState), 0o600); err != nil {
			t.Fatal(err)
		}
		coldRoot := filepath.Join(dir, coldDir)
		if err := os.MkdirAll(coldRoot, 0o700); err != nil {
			t.Fatal(err)
		}
		legacyCold := `{"machine_id":"m0","entries":null,"missing":null,"unchecked":null,"total":0}`
		if err := os.WriteFile(filepath.Join(coldRoot, "m0.json"), []byte(legacyCold), 0o600); err != nil {
			t.Fatal(err)
		}
		var legacyOK bool
		if err := s.read(func(st *State) {
			legacyOK = len(st.Machines) == 1 && st.Machines[0].ID == "local" && st.Scans != nil && st.History != nil
		}); err != nil || !legacyOK {
			t.Fatalf("seed %d: legacy state with null slices rejected: %v", seed, err)
		}
		legacyLoaded++

		wantCold := map[string]bool{"m0": true}
		wantMachines := map[string]bool{"local": true}
		for step := 0; step < steps; step++ {
			id := fmt.Sprintf("m%d", (seed+step)%3)
			switch (step + seed) % 5 {
			case 0:
				if err := s.update(func(st *State, now time.Time) error {
					_, err := st.upsertMachine(MachineInput{ID: id, Host: id, Name: id, Source: "manual"}, now)
					return err
				}); err != nil {
					t.Fatalf("seed %d step %d: upsert %s: %v", seed, step, id, err)
				}
				wantMachines[id] = true
				upserts++
			case 1:
				cat := &ColdCatalog{
					MachineID: id, State: ColdReady, Total: step + 1, RefreshedAt: t0, CheckedAt: t0,
					Entries: []ColdEntry{{
						ID: fmt.Sprintf("%s-e%d", id, step), Title: "title " + strings.Repeat("t", 3),
						State: "archived", Local: true,
					}},
				}
				if err := s.update(func(st *State, _ time.Time) error {
					st.setCold(id, cat)
					return nil
				}); err != nil {
					t.Fatalf("seed %d step %d: set cold %s: %v", seed, step, id, err)
				}
				wantCold[id] = true
				coldWrites++
			case 2:
				if wantCold[id] {
					coldFilesDeleted++
				}
				if err := s.update(func(st *State, _ time.Time) error {
					st.dropCold(id)
					return nil
				}); err != nil {
					t.Fatalf("seed %d step %d: drop cold %s: %v", seed, step, id, err)
				}
				delete(wantCold, id)
				coldDrops++
			case 3:
				if err := s.update(func(st *State, now time.Time) error {
					st.History = slices.Insert(st.History, 0, &CleanRecord{
						ID: fmt.Sprintf("h-%d-%d", seed, step), Summary: "cleaned", CreatedAt: now,
					})
					if len(st.History) > maxHistoryItems {
						st.History = st.History[:maxHistoryItems]
					}
					return nil
				}); err != nil {
					t.Fatalf("seed %d step %d: history: %v", seed, step, err)
				}
				historyWrites++
			case 4:
				if err := s.read(func(st *State) {
					if len(st.Machines) == 0 || len(st.Machines) > maxMachines {
						t.Fatalf("seed %d step %d: machine count %d", seed, step, len(st.Machines))
					}
					for mid := range wantMachines {
						if st.machine(mid) == nil {
							t.Fatalf("seed %d step %d: machine %s missing", seed, step, mid)
						}
					}
					for _, cid := range allColdIDs {
						cat := st.cold(cid)
						if wantCold[cid] && cat == nil {
							t.Fatalf("seed %d step %d: cold %s missing", seed, step, cid)
						}
						if !wantCold[cid] && cat != nil {
							t.Fatalf("seed %d step %d: dropped cold %s came back: %+v", seed, step, cid, cat)
						}
					}
					if st.History == nil || len(st.History) > maxHistoryItems {
						t.Fatalf("seed %d step %d: history len %d", seed, step, len(st.History))
					}
				}); err != nil {
					t.Fatalf("seed %d step %d: read: %v", seed, step, err)
				}
				reads++
			}

			if left := tempFilesIn(t, dir); len(left) != 0 {
				t.Fatalf("seed %d step %d: temporary files left in data dir: %v", seed, step, left)
			}
			if left := tempFilesIn(t, coldRoot); len(left) != 0 {
				t.Fatalf("seed %d step %d: temporary files left in cold dir: %v", seed, step, left)
			}
			fi, err := os.Stat(s.path())
			if err != nil {
				t.Fatalf("seed %d step %d: state file missing: %v", seed, step, err)
			}
			if fi.Mode().Perm() != 0o600 {
				t.Fatalf("seed %d step %d: state file mode = %o", seed, step, fi.Mode().Perm())
			}
			for _, cid := range allColdIDs {
				path, err := s.coldPath(cid)
				if err != nil {
					t.Fatalf("seed %d step %d: coldPath %s: %v", seed, step, cid, err)
				}
				if wantCold[cid] {
					cfi, err := os.Stat(path)
					if err != nil {
						t.Fatalf("seed %d step %d: cold %s file missing: %v", seed, step, cid, err)
					}
					if cfi.Mode().Perm() != 0o600 {
						t.Fatalf("seed %d step %d: cold %s mode = %o", seed, step, cid, cfi.Mode().Perm())
					}
					if cat := s.loadCold(cid); cat == nil {
						t.Fatalf("seed %d step %d: cold %s unreadable", seed, step, cid)
					}
					cached, ok := s.coldCache[cid]
					if !ok || cached.at != (stamp{cfi.ModTime(), cfi.Size()}) {
						t.Fatalf("seed %d step %d: cold %s cache stamp = %+v, file = %+v", seed, step, cid, cached.at, stamp{cfi.ModTime(), cfi.Size()})
					}
				} else if _, err := os.Stat(path); !os.IsNotExist(err) {
					t.Fatalf("seed %d step %d: dropped cold %s still on disk: %v", seed, step, cid, err)
				}
			}
			if err := s.read(func(st *State) {}); err != nil {
				t.Fatalf("seed %d step %d: state unreadable after step: %v", seed, step, err)
			}
		}

		sfi, err := os.Stat(s.path())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := readRegularFileBounded(s.path(), sfi.Size()-1); err == nil {
			t.Fatalf("seed %d: bounded read accepted the state file above its limit", seed)
		}
		if _, err := readRegularFileBounded(s.path(), maxStateFileBytes); err != nil {
			t.Fatalf("seed %d: bounded read refused the state file: %v", seed, err)
		}
		boundedRejects++
		for _, cid := range allColdIDs {
			if !wantCold[cid] {
				continue
			}
			path, err := s.coldPath(cid)
			if err != nil {
				t.Fatal(err)
			}
			cfi, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := readRegularFileBounded(path, cfi.Size()-1); err == nil {
				t.Fatalf("seed %d: bounded read accepted cold %s above its limit", seed, cid)
			}
			if _, err := readRegularFileBounded(path, maxColdFileBytes); err != nil {
				t.Fatalf("seed %d: bounded read refused cold %s: %v", seed, cid, err)
			}
			boundedRejects++
		}
		if symlinkAvailable {
			link := filepath.Join(t.TempDir(), "state-link.json")
			if createSymlink(t, s.path(), link) {
				if _, err := readRegularFileBounded(link, maxStateFileBytes); err == nil {
					t.Fatalf("seed %d: bounded read followed a symlink", seed)
				}
				symlinkRejected++
			} else {
				symlinkAvailable = false
			}
		}
	}

	minimums := map[string]int{
		"legacyLoaded":     seeds,
		"reads":            seeds * (steps / 5),
		"upserts":          seeds * (steps / 5),
		"coldWrites":       seeds * (steps / 5),
		"coldDrops":        seeds * (steps / 5),
		"coldFilesDeleted": seeds,
		"historyWrites":    seeds * (steps / 5),
		"boundedRejects":   seeds,
	}
	if symlinkAvailable {
		minimums["symlinkRejected"] = seeds
	}
	actuals := map[string]int{
		"legacyLoaded":     legacyLoaded,
		"reads":            reads,
		"upserts":          upserts,
		"coldWrites":       coldWrites,
		"coldDrops":        coldDrops,
		"coldFilesDeleted": coldFilesDeleted,
		"historyWrites":    historyWrites,
		"boundedRejects":   boundedRejects,
		"symlinkRejected":  symlinkRejected,
	}
	for name, want := range minimums {
		if got := actuals[name]; got < want {
			t.Fatalf("anti-vacuity: %s = %d, want at least %d", name, got, want)
		}
	}
}
