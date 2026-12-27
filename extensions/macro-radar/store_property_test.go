package main

import (
	"encoding/json"
	"errors"
	"math/rand"
	"os"
	"testing"
)

var errWriteInjected = errors.New("injected write failure")

func marshalStoreData(d Data) ([]byte, error) {
	b, err := json.MarshalIndent(d, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(b, '\n'), nil
}

// TestStorePersistenceProperty runs a bounded sequence of interleaved writes
// and injected disk failures for many deterministic seeds. The invariant is
// that after every operation the in-memory state serializes to exactly the
// bytes the last successful writer durably stored: a failed write must roll
// memory back, never leave a divergence.
func TestStorePersistenceProperty(t *testing.T) {
	const seeds = 20 // >= 12 required
	const stepsPerSeed = 60

	var totalOK, totalFail, totalMutations int

	for seed := int64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewSource(seed*7919 + 13))
		dir := t.TempDir()
		st, err := openStore(dir, hardeningLoc(), fixedClock)
		if err != nil {
			t.Fatalf("seed %d open: %v", seed, err)
		}
		lastGood, err := os.ReadFile(st.path)
		if err != nil {
			t.Fatal(err)
		}
		failNext := false
		st.writeFn = func(_ string, data []byte) error {
			if failNext {
				return errWriteInjected
			}
			if err := os.WriteFile(st.path, data, 0o600); err != nil {
				return err
			}
			lastGood = append([]byte(nil), data...)
			return nil
		}

		for step := 0; step < stepsPerSeed; step++ {
			failNext = rng.Float64() < 0.4
			op := rng.Intn(4)
			totalMutations++

			switch op {
			case 0:
				_, err = st.UpsertEvent(CustomEventInput{
					Title: "prop-" + itoa(seed) + "-" + itoa(int64(step)),
					Date:  "2026-12-20", Region: "US", Kind: kindData,
				})
				assertWriteOutcome(t, seed, int64(step), err, &lastGood, st, &totalOK, &totalFail)
			case 1:
				snap := st.Snapshot()
				if len(snap.Events) > 0 {
					id := snap.Events[rng.Intn(len(snap.Events))].ID
					_, err = st.MutateEvent(id, func(e *Event) { e.Pinned = !e.Pinned })
					assertWriteOutcome(t, seed, int64(step), err, &lastGood, st, &totalOK, &totalFail)
				}
			case 2:
				id := "prop_rule_" + itoa(seed) + "_" + itoa(int64(step))
				_, err = st.UpsertRecurring(RecurringRule{
					ID: id, Title: "prop rule", Region: "CN", DayOfMonth: 1 + rng.Intn(28),
					Hour: 9, Minute: 0, Enabled: true,
				})
				assertWriteOutcome(t, seed, int64(step), err, &lastGood, st, &totalOK, &totalFail)
			case 3:
				ev := Event{
					ID:    "prop_merged_" + itoa(seed) + "_" + itoa(int64(step)),
					Title: "merged", Region: "US", Kind: kindData, Importance: 3,
					ScheduledAt: "2026-12-15T10:00:00+08:00", Date: "2026-12-15",
				}
				_, _, err = st.MergeSynced([]Event{ev}, nil, map[string]SourceSync{
					sourceWSCN: {ItemCount: 1, LastSuccess: "2026-12-02T00:00:00+08:00"},
				})
				assertWriteOutcome(t, seed, int64(step), err, &lastGood, st, &totalOK, &totalFail)
			}
		}

		reloaded, err := openStore(dir, hardeningLoc(), fixedClock)
		if err != nil {
			t.Fatalf("seed %d reload: %v", seed, err)
		}
		if len(reloaded.Snapshot().Events) == 0 {
			t.Fatalf("seed %d lost all events", seed)
		}
	}

	// Anti-vacuity gate: the property must actually exercise successful and
	// failed persistence paths, otherwise the rollback invariant is untested.
	if totalMutations < seeds*stepsPerSeed/2 {
		t.Fatalf("too few mutations exercised: %d", totalMutations)
	}
	if totalOK == 0 {
		t.Fatal("property never observed a successful write")
	}
	if totalFail < 20 {
		t.Fatalf("rollback path exercised only %d times; need >=20 injected failures", totalFail)
	}
}

func assertWriteOutcome(t *testing.T, seed, step int64, err error, lastGood *[]byte, st *Store, okCount, failCount *int) {
	t.Helper()
	if err != nil {
		*failCount++
		current, mErr := marshalStoreData(st.data)
		if mErr != nil {
			t.Fatalf("seed %d step %d marshal: %v", seed, step, mErr)
		}
		if string(current) != string(*lastGood) {
			t.Fatalf("seed %d step %d: memory diverged after failed write (err=%v)", seed, step, err)
		}
		disk, rErr := os.ReadFile(st.path)
		if rErr != nil {
			t.Fatal(rErr)
		}
		if string(disk) != string(*lastGood) {
			t.Fatalf("seed %d step %d: disk changed despite failed write", seed, step)
		}
		return
	}
	*okCount++
	current, mErr := marshalStoreData(st.data)
	if mErr != nil {
		t.Fatal(mErr)
	}
	if string(current) != string(*lastGood) {
		t.Fatalf("seed %d step %d: successful writer bytes do not match memory", seed, step)
	}
}

func itoa(v int64) string {
	if v == 0 {
		return "0"
	}
	neg := v < 0
	if neg {
		v = -v
	}
	var b [20]byte
	i := len(b)
	for v > 0 {
		i--
		b[i] = byte('0' + v%10)
		v /= 10
	}
	if neg {
		i--
		b[i] = '-'
	}
	return string(b[i:])
}
