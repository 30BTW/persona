package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type receiptModelEntry struct {
	key       string
	legacyKey string
	status    string
	text      string
}

type propertyStats struct {
	doneCommits           int
	replays               int
	keyMismatches         int
	pendingRefusals       int
	preflightRejects      int
	cancelRejects         int
	reserveDiskFailures   int
	fnFailures            int
	completeDiskFailures  int
	legacyDoneReplays     int
	legacyPendingRefusals int
	reloads               int
	capacityRejects       int
	clippedTexts          int
}

func assertStoreMatchesModel(t *testing.T, dir string, store *writeStore, model map[string]receiptModelEntry, executed map[string]int) {
	t.Helper()

	store.mu.Lock()
	memCopy := make(map[string]writeReceipt, len(store.entries))
	for k, v := range store.entries {
		memCopy[k] = v
	}
	inFlightCount := len(store.inFlight)
	store.mu.Unlock()

	if inFlightCount != 0 {
		t.Fatalf("expected 0 active in-flight entries at quiescent check, got %d", inFlightCount)
	}
	if len(memCopy) > maxReceiptEntries {
		t.Fatalf("in-memory receipt count %d exceeds cap %d", len(memCopy), maxReceiptEntries)
	}
	if len(memCopy) != len(model) {
		t.Fatalf("in-memory count = %d, model count = %d", len(memCopy), len(model))
	}
	for id, want := range model {
		got, ok := memCopy[id]
		if !ok {
			t.Fatalf("missing receipt %q in memory", id)
		}
		if got.Status != want.status || got.Text != want.text {
			t.Fatalf("receipt %q in memory = (%q, %q), want (%q, %q)", id, got.Status, got.Text, want.status, want.text)
		}
		if got.Key != want.key && (want.legacyKey == "" || got.Key != want.legacyKey) {
			t.Fatalf("receipt %q key = %q, want %q (or legacy %q)", id, got.Key, want.key, want.legacyKey)
		}
		if utf8.RuneCountInString(got.Text) > maxReceiptTextRunes {
			t.Fatalf("receipt %q text length %d exceeds cap %d", id, utf8.RuneCountInString(got.Text), maxReceiptTextRunes)
		}
	}
	for id, count := range executed {
		if count > 1 {
			t.Fatalf("at-most-once violation: request %q executed remote fn %d times", id, count)
		}
	}

	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("reload store failed: %v", err)
	}
	if len(reloaded.entries) != len(memCopy) {
		t.Fatalf("disk count = %d, memory count = %d (state divergence)", len(reloaded.entries), len(memCopy))
	}
	for id, mem := range memCopy {
		disk, ok := reloaded.entries[id]
		if !ok {
			t.Fatalf("receipt %q in memory missing from disk", id)
		}
		if disk.Status != mem.Status || disk.Key != mem.Key || disk.Text != mem.Text {
			t.Fatalf("receipt %q diverged: memory=%+v disk=%+v", id, mem, disk)
		}
	}
}

func TestWriteStoreTwoPhaseModelProperty(t *testing.T) {
	var stats propertyStats
	seeds := []uint64{1, 7, 42, 99, 1337, 20261227, 9001, 314159}

	for _, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		dir := t.TempDir()

		makeKeys := func(idx, variant int) (string, string) {
			k, leg, err := hashNoteReceiptKey("nextcloud_create_note", createArgs{
				Path: fmt.Sprintf("Notes/note-%d-%d.md", idx, variant%5),
				Text: fmt.Sprintf("body-%d-%d", idx, variant),
			})
			if err != nil {
				t.Fatal(err)
			}
			return k, leg
		}

		// Seed two legacy plaintext receipts on disk (one done, one pending) to verify
		// rolling-upgrade compatibility with pre-hash write-receipts.json files.
		legacyDoneKey, legacyDonePlain := makeKeys(0, 100)
		legacyPendingKey, legacyPendingPlain := makeKeys(1, 200)
		legacyDoneID := fmt.Sprintf("legacy-done-%d", seed)
		legacyPendingID := fmt.Sprintf("legacy-pending-%d", seed)
		initialDisk := map[string]writeReceipt{
			legacyDoneID: {
				Key:       legacyDonePlain,
				Status:    "done",
				StartedAt: time.Now().UTC(),
				Text:      "Created legacy note",
			},
			legacyPendingID: {
				Key:       legacyPendingPlain,
				Status:    "pending",
				StartedAt: time.Now().UTC(),
			},
		}
		rawInitial, err := json.Marshal(initialDisk)
		if err != nil {
			t.Fatal(err)
		}
		if err := pluginkit.WriteFileAtomic(filepath.Join(dir, "write-receipts.json"), rawInitial, 0o600); err != nil {
			t.Fatal(err)
		}

		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d: openWriteStore: %v", seed, err)
		}
		var failNextWrite atomic.Bool
		installHook := func(s *writeStore) {
			s.writeFn = func(path string, data []byte) error {
				if failNextWrite.Swap(false) {
					return errors.New("injected disk write failure")
				}
				return pluginkit.WriteFileAtomic(path, data, 0o600)
			}
		}
		installHook(store)

		model := map[string]receiptModelEntry{
			legacyDoneID:    {key: legacyDoneKey, legacyKey: legacyDonePlain, status: "done", text: "Created legacy note"},
			legacyPendingID: {key: legacyPendingKey, legacyKey: legacyPendingPlain, status: "pending"},
		}
		executed := map[string]int{}
		knownIDs := []string{legacyDoneID, legacyPendingID}
		nextFresh := 0

		for step := range 160 {
			op := rng.IntN(100)
			if op < 8 {
				// Reload store from disk and confirm exact parity.
				reloaded, err := openWriteStore(dir)
				if err != nil {
					t.Fatalf("seed %d step %d reload: %v", seed, step, err)
				}
				store = reloaded
				installHook(store)
				stats.reloads++
				assertStoreMatchesModel(t, dir, store, model, executed)
				continue
			}

			var id, key, legacyKey string
			if op < 45 && len(knownIDs) > 0 {
				id = knownIDs[rng.IntN(len(knownIDs))]
				ent := model[id]
				if rng.IntN(3) == 0 {
					key, legacyKey = makeKeys(step+1000, rng.IntN(97)+1)
				} else {
					key, legacyKey = ent.key, ent.legacyKey
				}
			} else {
				id = fmt.Sprintf("req-%d-%d", seed, nextFresh)
				nextFresh++
				key, legacyKey = makeKeys(step, rng.IntN(7))
			}

			var preflight func() error
			preflightShouldFail := rng.IntN(12) == 0
			if preflightShouldFail {
				preflight = func() error { return errors.New("injected preflight failure") }
			}
			ctx := t.Context()
			ctxCancelled := false
			if rng.IntN(12) == 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithCancel(ctx)
				cancel()
				ctxCancelled = true
			}

			existing, hasExisting := model[id]
			injectReserveDiskFail := false
			injectFnFail := false
			injectCompleteDiskFail := false
			wantText := fmt.Sprintf("Created note %s", id)
			clipped := false
			if rng.IntN(10) == 0 {
				wantText = strings.Repeat("x", maxReceiptTextRunes+40)
				clipped = true
			}

			if !hasExisting && !preflightShouldFail && !ctxCancelled && len(model) < maxReceiptEntries {
				switch rng.IntN(10) {
				case 0:
					injectReserveDiskFail = true
					failNextWrite.Store(true)
				case 1, 2:
					injectFnFail = true
				case 3:
					injectCompleteDiskFail = true
				}
			}

			ran := false
			gotText, replayed, err := store.commitWithKeys(ctx, id, key, legacyKey, preflight, func() (string, error) {
				ran = true
				executed[id]++
				if injectFnFail {
					return "", errors.New("injected remote failure")
				}
				if injectCompleteDiskFail {
					failNextWrite.Store(true)
				}
				return wantText, nil
			})
			failNextWrite.Store(false)

			switch {
			case hasExisting:
				if ran {
					t.Fatalf("seed %d step %d: existing id %q executed fn", seed, step, id)
				}
				matches := existing.key == key || (existing.legacyKey != "" && (existing.legacyKey == key || existing.legacyKey == legacyKey))
				if !matches {
					if err == nil || !strings.Contains(err.Error(), "different") {
						t.Fatalf("seed %d step %d: mismatch err = %v", seed, step, err)
					}
					stats.keyMismatches++
				} else if existing.status == "done" {
					if err != nil || !replayed || gotText != existing.text {
						t.Fatalf("seed %d step %d: replay = (%q, %v, %v), want (%q, true, nil)", seed, step, gotText, replayed, err, existing.text)
					}
					stats.replays++
					if id == legacyDoneID {
						stats.legacyDoneReplays++
					}
				} else {
					if err == nil || !strings.Contains(err.Error(), "unknown outcome") {
						t.Fatalf("seed %d step %d: pending refusal = %v", seed, step, err)
					}
					stats.pendingRefusals++
					if id == legacyPendingID {
						stats.legacyPendingRefusals++
					}
				}

			case len(model) >= maxReceiptEntries:
				if ran || err == nil || !strings.Contains(err.Error(), "full") {
					t.Fatalf("seed %d step %d: full store ran=%v err=%v", seed, step, ran, err)
				}
				stats.capacityRejects++

			case preflightShouldFail:
				if ran || err == nil {
					t.Fatalf("seed %d step %d: preflight fail ran=%v err=%v", seed, step, ran, err)
				}
				stats.preflightRejects++

			case ctxCancelled:
				if ran || !errors.Is(err, context.Canceled) {
					t.Fatalf("seed %d step %d: cancel ran=%v err=%v", seed, step, ran, err)
				}
				stats.cancelRejects++

			case injectReserveDiskFail:
				if ran || err == nil {
					t.Fatalf("seed %d step %d: reserve disk fail ran=%v err=%v", seed, step, ran, err)
				}
				stats.reserveDiskFailures++

			case injectFnFail:
				if !ran || err == nil {
					t.Fatalf("seed %d step %d: fn fail ran=%v err=%v", seed, step, ran, err)
				}
				model[id] = receiptModelEntry{key: key, legacyKey: legacyKey, status: "pending"}
				knownIDs = append(knownIDs, id)
				stats.fnFailures++

			case injectCompleteDiskFail:
				if !ran || err == nil {
					t.Fatalf("seed %d step %d: complete disk fail ran=%v err=%v", seed, step, ran, err)
				}
				model[id] = receiptModelEntry{key: key, legacyKey: legacyKey, status: "pending"}
				knownIDs = append(knownIDs, id)
				stats.completeDiskFailures++

			default:
				expectedText := clipText(wantText, maxReceiptTextRunes)
				if !ran || err != nil || replayed || gotText != expectedText {
					t.Fatalf("seed %d step %d: commit = (%q, %v, %v), want (%q, false, nil)", seed, step, gotText, replayed, err, expectedText)
				}
				model[id] = receiptModelEntry{key: key, legacyKey: legacyKey, status: "done", text: expectedText}
				knownIDs = append(knownIDs, id)
				stats.doneCommits++
				if clipped {
					stats.clippedTexts++
				}
			}
		}

		// Explicitly exercise the 256-entry capacity boundary on seed 1 so capacity refusal
		// and replay-at-capacity invariants are always verified.
		if seed == 1 {
			for len(model) < maxReceiptEntries {
				id := fmt.Sprintf("cap-%d", len(model))
				key, leg := makeKeys(len(model)+5000, 1)
				text, replayed, err := store.commitWithKeys(t.Context(), id, key, leg, nil, func() (string, error) {
					executed[id]++
					return "cap-ok", nil
				})
				if err != nil || replayed || text != "cap-ok" {
					t.Fatalf("fill capacity %s: (%q, %v, %v)", id, text, replayed, err)
				}
				model[id] = receiptModelEntry{key: key, legacyKey: leg, status: "done", text: "cap-ok"}
			}
			// New ID must be refused at capacity.
			newKey, newLeg := makeKeys(9999, 1)
			if _, _, err := store.commitWithKeys(t.Context(), "over-cap-id", newKey, newLeg, nil, func() (string, error) {
				t.Fatal("over-cap fn executed")
				return "", nil
			}); err == nil || !strings.Contains(err.Error(), "full") {
				t.Fatalf("over-cap err = %v, want full", err)
			}
			stats.capacityRejects++
			// Existing legacy done ID must STILL replay cleanly at full capacity.
			if text, replayed, err := store.commitWithKeys(t.Context(), legacyDoneID, legacyDoneKey, legacyDonePlain, nil, func() (string, error) {
				t.Fatal("replay at cap executed fn")
				return "", nil
			}); err != nil || !replayed || text != "Created legacy note" {
				t.Fatalf("replay at cap = (%q, %v, %v)", text, replayed, err)
			}
			stats.legacyDoneReplays++
		}

		assertStoreMatchesModel(t, dir, store, model, executed)
	}

	// Anti-vacuity assertions: fail if any state transition or fault path went unexercised.
	checks := []struct {
		name  string
		count int
	}{
		{"doneCommits", stats.doneCommits},
		{"replays", stats.replays},
		{"keyMismatches", stats.keyMismatches},
		{"pendingRefusals", stats.pendingRefusals},
		{"preflightRejects", stats.preflightRejects},
		{"cancelRejects", stats.cancelRejects},
		{"reserveDiskFailures", stats.reserveDiskFailures},
		{"fnFailures", stats.fnFailures},
		{"completeDiskFailures", stats.completeDiskFailures},
		{"legacyDoneReplays", stats.legacyDoneReplays},
		{"legacyPendingRefusals", stats.legacyPendingRefusals},
		{"reloads", stats.reloads},
		{"capacityRejects", stats.capacityRejects},
		{"clippedTexts", stats.clippedTexts},
	}
	for _, c := range checks {
		if c.count == 0 {
			t.Fatalf("anti-vacuity failure: %s was never exercised", c.name)
		}
	}
}

func TestWriteStoreConcurrentSingleflightProperty(t *testing.T) {
	var coalescedSuccess atomic.Int32
	var coalescedError atomic.Int32
	var mismatchRejected atomic.Int32
	var waiterCanceled atomic.Int32
	var panicRecovered atomic.Int32

	for _, seed := range []uint64{11, 29, 73, 199} {
		rng := rand.New(rand.NewPCG(seed, seed^0xa5a5a5a5))
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}

		for wave := range 12 {
			id := fmt.Sprintf("w-%d-%d", seed, wave)
			key := fmt.Sprintf("k-%d-%d", seed, wave)
			outcomeKind := wave % 4 // 0=ok, 1=error, 2=cancel-waiter+ok, 3=panic

			entered := make(chan struct{})
			release := make(chan struct{})
			waiterReady := make(chan struct{}, 8)
			store.mu.Lock()
			store.onWait = func() { waiterReady <- struct{}{} }
			store.mu.Unlock()

			var executions atomic.Int32
			var wg sync.WaitGroup
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer func() {
					if r := recover(); r != nil {
						panicRecovered.Add(1)
					}
				}()
				_, _, _ = store.commitWithKeys(t.Context(), id, key, "", nil, func() (string, error) {
					executions.Add(1)
					close(entered)
					<-release
					switch outcomeKind {
					case 1:
						return "", errors.New("remote boom")
					case 3:
						panic("leader boom")
					default:
						return "ok-" + id, nil
					}
				})
			}()
			<-entered

			// Launch matching waiters, one cancelling waiter, and one mismatching caller.
			matchingWaiters := 2 + rng.IntN(2)
			for i := range matchingWaiters {
				wg.Add(1)
				go func(idx int) {
					defer wg.Done()
					text, replayed, err := store.commitWithKeys(t.Context(), id, key, "", nil, func() (string, error) {
						executions.Add(1)
						return "wrong", nil
					})
					switch outcomeKind {
					case 0, 2:
						if err == nil && replayed && text == "ok-"+id {
							coalescedSuccess.Add(1)
						} else {
							t.Errorf("seed %d wave %d waiter %d: got (%q, %v, %v)", seed, wave, idx, text, replayed, err)
						}
					case 1, 3:
						if err != nil {
							coalescedError.Add(1)
						} else {
							t.Errorf("seed %d wave %d waiter %d: expected error", seed, wave, idx)
						}
					}
				}(i)
			}

			var cancelWaiter context.CancelFunc
			expectedWaits := matchingWaiters
			if outcomeKind == 2 {
				expectedWaits++
				var wctx context.Context
				wctx, cancelWaiter = context.WithCancel(t.Context())
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, _, err := store.commitWithKeys(wctx, id, key, "", nil, func() (string, error) {
						executions.Add(1)
						return "wrong", nil
					})
					if errors.Is(err, context.Canceled) {
						waiterCanceled.Add(1)
					} else {
						t.Errorf("seed %d wave %d canceled waiter err = %v", seed, wave, err)
					}
				}()
			}

			// Mismatch caller fails immediately without joining waiterReady.
			if _, _, err := store.commitWithKeys(t.Context(), id, key+"-mismatch", "", nil, func() (string, error) {
				executions.Add(1)
				return "wrong", nil
			}); err != nil && strings.Contains(err.Error(), "different") {
				mismatchRejected.Add(1)
			} else {
				t.Errorf("seed %d wave %d mismatch err = %v", seed, wave, err)
			}

			for range expectedWaits {
				<-waiterReady
			}
			if cancelWaiter != nil {
				cancelWaiter()
			}
			close(release)
			wg.Wait()

			if got := executions.Load(); got != 1 {
				t.Fatalf("seed %d wave %d: fn executed %d times, want 1", seed, wave, got)
			}
		}

		// Verify reloaded disk matches memory with 0 leftover in-flight records.
		store.mu.Lock()
		inFlight := len(store.inFlight)
		memLen := len(store.entries)
		store.mu.Unlock()
		if inFlight != 0 {
			t.Fatalf("seed %d: leftover inFlight = %d", seed, inFlight)
		}
		reloaded, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d reload: %v", seed, err)
		}
		if len(reloaded.entries) != memLen {
			t.Fatalf("seed %d: disk entries %d != mem %d", seed, len(reloaded.entries), memLen)
		}
	}

	if coalescedSuccess.Load() == 0 || coalescedError.Load() == 0 || mismatchRejected.Load() == 0 || waiterCanceled.Load() == 0 || panicRecovered.Load() == 0 {
		t.Fatalf("anti-vacuity failure: success=%d err=%d mismatch=%d cancel=%d panic=%d",
			coalescedSuccess.Load(), coalescedError.Load(), mismatchRejected.Load(), waiterCanceled.Load(), panicRecovered.Load())
	}
}

func TestPageStateMachineProperty(t *testing.T) {
	f := newFakeNextcloud(t)
	a := f.app()

	var searchOK, detailOK, createOK, reviewOK, confirmOK, backOK, errorsRejected int
	rng := rand.New(rand.NewPCG(20261227, 424242))
	state := ""

	for step := range 120 {
		locale := []string{"en", "ja", "zh-Hans"}[step%3]
		var act string
		vals := map[string]string{}
		switch step % 8 {
		case 0:
			act = "search"
			if rng.IntN(3) == 0 {
				vals["q"] = "bad%wildcard"
			} else {
				vals["q"] = "reading"
			}
		case 1:
			act = "detail"
			if rng.IntN(3) == 0 {
				vals["path"] = "../escape.md"
			} else {
				vals["path"] = "Notes/reading.md"
			}
		case 2:
			act = "back"
		case 3:
			act = "create"
		case 4:
			act = "review-create"
			if rng.IntN(4) == 0 {
				vals["path"] = "Notes/bad\u202e.md"
				vals["text"] = "bad"
			} else {
				vals["path"] = "Notes/new-note.md"
				vals["text"] = fmt.Sprintf("Body step %d", step)
			}
		case 5:
			// Back from review-create to create, then re-review.
			act = "create"
		case 6:
			act = "review-create"
			vals["path"] = "Notes/new-note.md"
			vals["text"] = "Final note"
		case 7:
			act = "confirm-create"
		}

		res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
			Locale:    locale,
			UIVersion: 6,
			Action:    act,
			State:     state,
			Values:    vals,
		}})
		if err != nil {
			errorsRejected++
			continue
		}
		if res.View != nil {
			if err := wire.CheckView(res.View); err != nil {
				t.Fatalf("step %d action %q produced invalid view: %v", step, act, err)
			}
			if len(res.View.State) > wire.StateMost {
				t.Fatalf("step %d action %q state %d > StateMost", step, act, len(res.View.State))
			}
			state = res.View.State
			// Also verify direct render of the returned state succeeds and passes CheckView.
			rv, rerr := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale:    locale,
				UIVersion: 6,
				State:     state,
			}})
			if rerr != nil {
				t.Fatalf("step %d render after %q: %v", step, act, rerr)
			}
			if err := wire.CheckView(rv); err != nil {
				t.Fatalf("step %d render CheckView after %q: %v", step, act, err)
			}
		} else if res.Pop {
			state = ""
		}

		switch act {
		case "search":
			searchOK++
		case "detail":
			detailOK++
		case "create":
			createOK++
		case "review-create":
			reviewOK++
		case "confirm-create":
			confirmOK++
		case "back":
			backOK++
		}
	}

	for _, c := range []struct {
		name  string
		count int
	}{
		{"searchOK", searchOK},
		{"detailOK", detailOK},
		{"createOK", createOK},
		{"reviewOK", reviewOK},
		{"confirmOK", confirmOK},
		{"backOK", backOK},
		{"errorsRejected", errorsRejected},
	} {
		if c.count == 0 {
			t.Fatalf("anti-vacuity failure in UI state machine: %s == 0", c.name)
		}
	}
}
