package travel

import (
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"testing"

	"github.com/nwverse/persona-extensions/pluginkit/spaces/kernel"
)

func cloneBase(t *testing.T, b *kernel.Base) *kernel.Base {
	t.Helper()
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	var out kernel.Base
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatal(err)
	}
	if err := out.Check(); err != nil {
		t.Fatal(err)
	}
	return &out
}

func baseDigest(t *testing.T, b *kernel.Base) string {
	t.Helper()
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func TestApplyImportReopensFromBaseAndFencesStaleTripHandle(t *testing.T) {
	in := Import{
		Calendar: "OwnerCal",
		Locale:   "en",
		Data:     "BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:u-fence-1\r\nSUMMARY:Hotel Checkin\r\nDTSTART;VALUE=DATE:20260308\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n",
	}
	pick := []Selection{{Row: 1, Decision: Accept}}

	t.Run("nil_base_fails_closed", func(t *testing.T) {
		f := makeTrip(t, "Europe/Paris")
		tr := f.open(t)
		prev, err := tr.PreviewImport(in)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tr.ApplyImport(nil, fixed, in, prev.Token, pick); !errors.Is(err, ErrStale) {
			t.Fatalf("ApplyImport(nil) err = %v, want ErrStale", err)
		}
	})

	t.Run("retained_handle_commits_into_transaction_base", func(t *testing.T) {
		f := makeTrip(t, "Europe/Paris")
		staleHandle := f.open(t)
		prev, err := staleHandle.PreviewImport(in)
		if err != nil {
			t.Fatal(err)
		}
		// Simulate a fresh Storage.Update transaction decoding a separate *kernel.Base copy.
		txBase := cloneBase(t, f.b)
		res, err := staleHandle.ApplyImport(txBase, fixed, in, prev.Token, pick)
		if err != nil {
			t.Fatalf("ApplyImport on matching txBase failed: %v", err)
		}
		if len(res.Changed) != 1 {
			t.Fatalf("changed = %v, want 1", res.Changed)
		}
		if _, _, err := txBase.Find(res.Changed[0].PlanID); err != nil {
			t.Fatalf("imported plan %s missing from transaction base: %v", res.Changed[0].PlanID, err)
		}
	})

	t.Run("concurrent_edit_in_transaction_base_fences_stale_handle", func(t *testing.T) {
		f := makeTrip(t, "Europe/Paris")
		staleHandle := f.open(t)
		prev, err := staleHandle.PreviewImport(in)
		if err != nil {
			t.Fatal(err)
		}
		txBase := cloneBase(t, f.b)
		// Another writer updates the trip title in txBase before ApplyImport runs.
		newTitle := "Updated Trip Title"
		if _, err := txBase.Spaces[0].PutEntity(txBase, kernel.EntityInput{ID: f.id, Title: &newTitle}, fixed); err != nil {
			t.Fatal(err)
		}
		before := baseDigest(t, txBase)
		if _, err := staleHandle.ApplyImport(txBase, fixed, in, prev.Token, pick); !errors.Is(err, ErrStale) {
			t.Fatalf("ApplyImport on concurrently edited txBase err = %v, want ErrStale", err)
		}
		if got := baseDigest(t, txBase); got != before {
			t.Fatal("stale ApplyImport mutated txBase or Seq")
		}
	})

	t.Run("deleted_trip_in_transaction_base_fences_stale_handle", func(t *testing.T) {
		f := makeTrip(t, "Europe/Paris")
		staleHandle := f.open(t)
		prev, err := staleHandle.PreviewImport(in)
		if err != nil {
			t.Fatal(err)
		}
		txBase := cloneBase(t, f.b)
		if _, err := txBase.Spaces[0].Drop(f.id); err != nil {
			t.Fatal(err)
		}
		before := baseDigest(t, txBase)
		if _, err := staleHandle.ApplyImport(txBase, fixed, in, prev.Token, pick); !errors.Is(err, ErrStale) {
			t.Fatalf("ApplyImport after trip deletion err = %v, want ErrStale", err)
		}
		if got := baseDigest(t, txBase); got != before {
			t.Fatal("ApplyImport after trip deletion mutated txBase or Seq")
		}
	})
}

// TestApplyImportSnapshotFencingModel runs deterministic multi-seed schedules
// mixing fresh-handle imports, retained-handle imports across cloned
// transaction bases, concurrent edits, and deletions to verify ApplyImport
// never drops writes or bypasses ErrStale.
func TestApplyImportSnapshotFencingModel(t *testing.T) {
	const (
		seeds = 20
		steps = 30
	)
	coverage := map[string]int{}

	for seed := uint64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed^0xa5a5a5a55a5a5a5a))
		f := makeTrip(t, "Europe/Paris")
		live := cloneBase(t, f.b)
		tripID := f.id
		expectedPlans := map[string]bool{}
		uidSeq := 0
		titleSeq := 0

		makeImport := func(uid, summary string) Import {
			return Import{
				Calendar: "OwnerCal",
				Locale:   "en",
				Data: fmt.Sprintf("BEGIN:VCALENDAR\r\nVERSION:2.0\r\nBEGIN:VEVENT\r\nUID:%s\r\nSUMMARY:%s\r\nDTSTART;VALUE=DATE:20260308\r\nEND:VEVENT\r\nEND:VCALENDAR\r\n",
					uid, summary),
			}
		}

		openSnapshot := func(b *kernel.Base) *Trip {
			snap := cloneBase(t, b)
			tr, err := Open(snap.Spaces[0], tripID)
			if err != nil {
				t.Fatalf("seed=%d Open snapshot: %v", seed, err)
			}
			return tr
		}

		assertPlans := func(step int, op string) {
			t.Helper()
			sp := live.Spaces[0]
			got := map[string]bool{}
			for _, e := range sp.Entities {
				if e.Type == "plan" {
					got[e.ID] = true
				}
			}
			if len(got) != len(expectedPlans) {
				t.Fatalf("seed=%d step=%d op=%s: plan count=%d want %d", seed, step, op, len(got), len(expectedPlans))
			}
			for id := range expectedPlans {
				if !got[id] {
					t.Fatalf("seed=%d step=%d op=%s: missing expected plan %s", seed, step, op, id)
				}
			}
		}

		for step := 0; step < steps; step++ {
			switch rng.IntN(4) {
			case 0:
				// Preview on detached snapshot, then apply directly into a fresh transaction clone of live.
				uidSeq++
				in := makeImport(fmt.Sprintf("uid-%d-%d", seed, uidSeq), fmt.Sprintf("Stop %d", uidSeq))
				handle := openSnapshot(live)
				prev, err := handle.PreviewImport(in)
				if err != nil {
					t.Fatalf("seed=%d step=%d preview: %v", seed, step, err)
				}
				tx := cloneBase(t, live)
				res, err := handle.ApplyImport(tx, fixed, in, prev.Token, []Selection{{Row: 1, Decision: Accept}})
				if err != nil {
					t.Fatalf("seed=%d step=%d apply via retained handle: %v", seed, step, err)
				}
				live = tx
				expectedPlans[res.Changed[0].PlanID] = true
				coverage["retained_handle_commit"]++
				assertPlans(step, "retained_handle_commit")

			case 1:
				// Preview on snapshot, mutate live concurrently, then try stale handle against live clone.
				uidSeq++
				titleSeq++
				in := makeImport(fmt.Sprintf("uid-stale-%d-%d", seed, uidSeq), "StaleStop")
				handle := openSnapshot(live)
				prev, err := handle.PreviewImport(in)
				if err != nil {
					t.Fatalf("seed=%d step=%d preview: %v", seed, step, err)
				}
				newTitle := fmt.Sprintf("TripRev-%d-%d", seed, titleSeq)
				if _, err := live.Spaces[0].PutEntity(live, kernel.EntityInput{ID: tripID, Title: &newTitle}, fixed); err != nil {
					t.Fatal(err)
				}
				tx := cloneBase(t, live)
				before := baseDigest(t, tx)
				if _, err := handle.ApplyImport(tx, fixed, in, prev.Token, []Selection{{Row: 1, Decision: Accept}}); !errors.Is(err, ErrStale) {
					t.Fatalf("seed=%d step=%d stale handle err=%v want ErrStale", seed, step, err)
				}
				if got := baseDigest(t, tx); got != before {
					t.Fatalf("seed=%d step=%d stale handle mutated tx", seed, step)
				}
				coverage["stale_handle_fenced"]++
				assertPlans(step, "stale_handle_fenced")

			case 2:
				// Preview on snapshot, delete trip in a separate tx clone, verify stale handle fails closed.
				uidSeq++
				in := makeImport(fmt.Sprintf("uid-del-%d-%d", seed, uidSeq), "DeletedTripStop")
				handle := openSnapshot(live)
				prev, err := handle.PreviewImport(in)
				if err != nil {
					t.Fatalf("seed=%d step=%d preview: %v", seed, step, err)
				}
				tx := cloneBase(t, live)
				if _, err := tx.Spaces[0].Drop(tripID); err != nil {
					t.Fatal(err)
				}
				before := baseDigest(t, tx)
				if _, err := handle.ApplyImport(tx, fixed, in, prev.Token, []Selection{{Row: 1, Decision: Accept}}); !errors.Is(err, ErrStale) {
					t.Fatalf("seed=%d step=%d deleted trip err=%v want ErrStale", seed, step, err)
				}
				if got := baseDigest(t, tx); got != before {
					t.Fatalf("seed=%d step=%d deleted trip mutated tx", seed, step)
				}
				coverage["deleted_trip_fenced"]++
				assertPlans(step, "deleted_trip_fenced")

			default:
				// Standard fresh-handle preview + apply on the same base.
				uidSeq++
				in := makeImport(fmt.Sprintf("uid-fresh-%d-%d", seed, uidSeq), fmt.Sprintf("Fresh %d", uidSeq))
				tr, err := Open(live.Spaces[0], tripID)
				if err != nil {
					t.Fatal(err)
				}
				prev, err := tr.PreviewImport(in)
				if err != nil {
					t.Fatal(err)
				}
				res, err := tr.ApplyImport(live, fixed, in, prev.Token, []Selection{{Row: 1, Decision: Accept}})
				if err != nil {
					t.Fatal(err)
				}
				expectedPlans[res.Changed[0].PlanID] = true
				coverage["fresh_handle_commit"]++
				assertPlans(step, "fresh_handle_commit")
			}
		}
	}

	for _, key := range []string{
		"retained_handle_commit",
		"stale_handle_fenced",
		"deleted_trip_fenced",
		"fresh_handle_commit",
	} {
		if coverage[key] == 0 {
			t.Fatalf("vacuous ApplyImport model coverage for %q: %v", key, coverage)
		}
	}
	t.Logf("import fencing model seeds=%d steps=%d coverage=%v", seeds, steps, coverage)
}
