package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type modelEntry struct {
	key       string
	legacyKey string
	status    string
	text      string
}

// TestWriteStoreStateMachineProperty runs bounded seeded command sequences against writeStore
// and cross-checks every transition against an independent reference model, including disk
// reload parity, legacy plaintext compatibility, persistence failure rollbacks, and capacity
// boundaries, with explicit anti-vacuity coverage assertions.
func TestWriteStoreStateMachineProperty(t *testing.T) {
	const (
		numSeeds      = 24
		stepsPerSeed  = 160
		idPoolSize    = 18
		keyPoolSize   = 6
		capacitySeeds = 2
	)

	var (
		hitDone           int
		hitFnErr          int
		hitReserveErr     int
		hitCompleteErr    int
		hitPreflightErr   int
		hitCanceled       int
		hitReplayDone     int
		hitReplayLegacy   int
		hitReplayPending  int
		hitMismatch       int
		hitReload         int
		hitCapacityReject int
	)

	for seed := range uint64(numSeeds) {
		rng := rand.New(rand.NewPCG(seed+101, seed*7+17))
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d: openWriteStore: %v", seed, err)
		}

		model := make(map[string]modelEntry)
		execCount := make(map[string]int)

		// Seed one legacy plaintext receipt on disk for half the seeds to test migration compatibility.
		if seed%2 == 0 {
			legacyArgs := createArgs{SpaceID: "space-1", TypeKey: "page", Name: "Legacy", Body: "Body"}
			key, legacyKey, err := hashCreateReceiptKey("anytype_create_object", legacyArgs)
			if err != nil {
				t.Fatal(err)
			}
			store.entries["legacy-0"] = writeReceipt{Key: legacyKey, Status: "done", Text: "legacy-ok"}
			if err := store.write(); err != nil {
				t.Fatalf("seed %d: seed legacy write: %v", seed, err)
			}
			model["legacy-0"] = modelEntry{key: key, legacyKey: legacyKey, status: "done", text: "legacy-ok"}
			execCount["legacy-0"] = 1
		}

		var failNextWrite atomic.Bool
		var failSecondWrite atomic.Int32
		installWriteHook := func(s *writeStore) {
			s.writeFn = func(path string, data []byte) error {
				if failNextWrite.Swap(false) {
					return errors.New("injected reserve persistence failure")
				}
				if failSecondWrite.Load() > 0 {
					if failSecondWrite.Add(-1) == 0 {
						return errors.New("injected final persistence failure")
					}
				}
				return os.WriteFile(path, data, 0o600)
			}
		}
		installWriteHook(store)

		checkInvariants := func(step int) {
			t.Helper()
			if len(store.entries) > maxReceiptEntries {
				t.Fatalf("seed %d step %d: entries %d exceeded cap %d", seed, step, len(store.entries), maxReceiptEntries)
			}
			if len(store.inFlight) != 0 {
				t.Fatalf("seed %d step %d: quiescent store has %d lingering inFlight entries", seed, step, len(store.inFlight))
			}
			if len(store.entries) != len(model) {
				t.Fatalf("seed %d step %d: store entries=%d != model=%d", seed, step, len(store.entries), len(model))
			}
			for id, want := range model {
				got, ok := store.entries[id]
				if !ok {
					t.Fatalf("seed %d step %d: missing entry %q in store", seed, step, id)
				}
				if got.Status != want.status {
					t.Fatalf("seed %d step %d: entry %q status=%q want %q", seed, step, id, got.Status, want.status)
				}
				if want.status == "done" && got.Text != want.text {
					t.Fatalf("seed %d step %d: entry %q text=%q want %q", seed, step, id, got.Text, want.text)
				}
				if execCount[id] > 1 {
					t.Fatalf("seed %d step %d: request %q executed fn %d times (>1)", seed, step, id, execCount[id])
				}
			}
			if raw, err := os.ReadFile(filepath.Join(dir, "write-receipts.json")); err == nil {
				if len(raw) > maxReceiptStoreBytes {
					t.Fatalf("seed %d step %d: persisted store size %d exceeds %d", seed, step, len(raw), maxReceiptStoreBytes)
				}
			}
		}

		for step := range stepsPerSeed {
			op := rng.IntN(100)

			// Periodically test full-reload parity with disk.
			if op < 10 {
				reloaded, err := openWriteStore(dir)
				if err != nil {
					t.Fatalf("seed %d step %d: reload failed: %v", seed, step, err)
				}
				store = reloaded
				installWriteHook(store)
				hitReload++
				checkInvariants(step)
				continue
			}

			// Replay legacy entry directly.
			if op < 16 && seed%2 == 0 {
				want := model["legacy-0"]
				text, replayed, err := store.commitWithKeys(t.Context(), "legacy-0", want.key, want.legacyKey, nil, func() (string, error) {
					execCount["legacy-0"]++
					return "must-not-run", nil
				})
				if err != nil || !replayed || text != want.text {
					t.Fatalf("seed %d step %d: legacy replay = (%q, %v, %v), want (%q, true, nil)", seed, step, text, replayed, err, want.text)
				}
				hitReplayLegacy++
				checkInvariants(step)
				continue
			}

			id := fmt.Sprintf("req-%d", rng.IntN(idPoolSize))
			keyIdx := rng.IntN(keyPoolSize)
			key := fmt.Sprintf("anytype_create_object:sha256:k%d", keyIdx)
			legacyKey := fmt.Sprintf(`{"k":%d}`, keyIdx)

			// Force occasional matching/mismatching operations against existing IDs.
			if existing, ok := model[id]; ok {
				if op < 40 {
					key, legacyKey = existing.key, existing.legacyKey
				} else if op < 55 {
					key = existing.key + "-mismatch"
					legacyKey = ""
				}
			}

			ctx := t.Context()
			var preflight func() error
			var fnErr error
			if _, exists := model[id]; !exists {
				switch {
				case op >= 55 && op < 63:
					preflight = func() error { return errors.New("preflight failed") }
				case op >= 63 && op < 70:
					cctx, cancel := context.WithCancel(t.Context())
					cancel()
					ctx = cctx
				case op >= 70 && op < 78:
					failNextWrite.Store(true)
				case op >= 78 && op < 86:
					fnErr = errors.New("remote create failed")
				case op >= 86 && op < 94:
					failSecondWrite.Store(2)
				}
			}

			wantText := fmt.Sprintf("created-%s-%d", id, step)
			ran := false
			text, replayed, err := store.commitWithKeys(ctx, id, key, legacyKey, preflight, func() (string, error) {
				ran = true
				execCount[id]++
				if fnErr != nil {
					return "", fnErr
				}
				return wantText, nil
			})
			failNextWrite.Store(false)
			failSecondWrite.Store(0)

			if existing, ok := model[id]; ok {
				if ran {
					t.Fatalf("seed %d step %d: existing request %q re-executed fn", seed, step, id)
				}
				if existing.key != key && (existing.legacyKey == "" || existing.legacyKey != legacyKey) {
					if err == nil || !strings.Contains(err.Error(), "different") {
						t.Fatalf("seed %d step %d: mismatch on %q returned %v", seed, step, id, err)
					}
					hitMismatch++
				} else if existing.status == "done" {
					if err != nil || !replayed || text != existing.text {
						t.Fatalf("seed %d step %d: done replay on %q = (%q, %v, %v), want (%q, true, nil)", seed, step, id, text, replayed, err, existing.text)
					}
					hitReplayDone++
				} else {
					if err == nil || !strings.Contains(err.Error(), "unknown") {
						t.Fatalf("seed %d step %d: pending retry on %q returned %v", seed, step, id, err)
					}
					hitReplayPending++
				}
			} else {
				switch {
				case preflight != nil:
					if err == nil || ran {
						t.Fatalf("seed %d step %d: preflight error allowed commit (ran=%v err=%v)", seed, step, ran, err)
					}
					hitPreflightErr++
				case ctx.Err() != nil:
					if !errors.Is(err, context.Canceled) || ran {
						t.Fatalf("seed %d step %d: canceled ctx allowed commit (ran=%v err=%v)", seed, step, ran, err)
					}
					hitCanceled++
				case op >= 70 && op < 78:
					if err == nil || ran {
						t.Fatalf("seed %d step %d: reserve write error allowed fn (ran=%v err=%v)", seed, step, ran, err)
					}
					hitReserveErr++
				case fnErr != nil:
					if err == nil || !ran {
						t.Fatalf("seed %d step %d: fn error unexpected outcome (ran=%v err=%v)", seed, step, ran, err)
					}
					model[id] = modelEntry{key: key, legacyKey: legacyKey, status: "pending"}
					hitFnErr++
				case op >= 86 && op < 94:
					if err == nil || !ran {
						t.Fatalf("seed %d step %d: final write error unexpected outcome (ran=%v err=%v)", seed, step, ran, err)
					}
					// Final write failed -> rolled back in memory to pending, matching disk.
					model[id] = modelEntry{key: key, legacyKey: legacyKey, status: "pending"}
					hitCompleteErr++
				default:
					if err != nil || replayed || !ran || text != wantText {
						t.Fatalf("seed %d step %d: fresh commit = (%q, %v, %v, ran=%v), want (%q, false, nil, true)", seed, step, text, replayed, err, ran, wantText)
					}
					model[id] = modelEntry{key: key, legacyKey: legacyKey, status: "done", text: wantText}
					hitDone++
				}
			}
			checkInvariants(step)
		}
	}

	// Capacity boundary verification across seeded runs.
	for seed := range uint64(capacitySeeds) {
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		for i := range maxReceiptEntries {
			id := fmt.Sprintf("cap-%d-%d", seed, i)
			if _, err := store.commit(id, fmt.Sprintf("k-%d", i), func() (string, error) { return "ok", nil }); err != nil {
				t.Fatalf("capacity fill %d failed: %v", i, err)
			}
		}
		if _, err := store.commit("cap-overflow", "k-over", func() (string, error) { return "must-not-run", nil }); err == nil || !strings.Contains(err.Error(), "full") {
			t.Fatalf("capacity overflow returned %v, want full error", err)
		}
		hitCapacityReject++
		if _, err := openWriteStore(dir); err != nil {
			t.Fatalf("reload at exact maxReceiptEntries failed: %v", err)
		}
	}

	// Anti-vacuity assertions: prove every protocol branch was genuinely exercised.
	counts := map[string]int{
		"done":           hitDone,
		"fnErr":          hitFnErr,
		"reserveErr":     hitReserveErr,
		"completeErr":    hitCompleteErr,
		"preflightErr":   hitPreflightErr,
		"canceled":       hitCanceled,
		"replayDone":     hitReplayDone,
		"replayLegacy":   hitReplayLegacy,
		"replayPending":  hitReplayPending,
		"mismatch":       hitMismatch,
		"reload":         hitReload,
		"capacityReject": hitCapacityReject,
	}
	for name, n := range counts {
		if n == 0 {
			t.Fatalf("anti-vacuity failure: branch %q was never exercised", name)
		}
	}
}

// TestWriteStoreConcurrentSingleflightProperty drives concurrent seeded schedules across
// overlapping same-ID retries, mismatching retries, cancelled waiters, panicking primaries,
// and distinct concurrent request IDs without fixed sleeps, with explicit anti-vacuity checks.
func TestWriteStoreConcurrentSingleflightProperty(t *testing.T) {
	const numSeeds = 12

	var (
		hitCoalesced    atomic.Int32
		hitMismatch     atomic.Int32
		hitWaitCanceled atomic.Int32
		hitPanicWake    atomic.Int32
		hitDistinct     atomic.Int32
		hitCompleted    atomic.Int32
	)

	for seed := range uint64(numSeeds) {
		rng := rand.New(rand.NewPCG(seed+9001, seed*13+3))
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}

		const rounds = 6
		for round := range rounds {
			idA := fmt.Sprintf("sf-%d-%d-a", seed, round)
			idB := fmt.Sprintf("sf-%d-%d-b", seed, round)
			keyA := fmt.Sprintf("key-%d-%d-a", seed, round)
			keyB := fmt.Sprintf("key-%d-%d-b", seed, round)

			// Deterministic mode selection covering success, fn error, and primary panic.
			mode := (int(seed) + round) % 3 // 0=ok, 1=fnErr, 2=panic
			startedA := make(chan struct{})
			releaseA := make(chan struct{})
			waiterReady := make(chan struct{}, 4)

			store.mu.Lock()
			store.onWait = func() {
				select {
				case waiterReady <- struct{}{}:
				default:
				}
			}
			store.mu.Unlock()

			var execA atomic.Int32
			var execB atomic.Int32
			wantA := fmt.Sprintf("ok-%s", idA)

			type callRes struct {
				text     string
				replayed bool
				err      error
				panicked bool
			}

			primaryCh := make(chan callRes, 1)
			go func() {
				var res callRes
				defer func() {
					if r := recover(); r != nil {
						res.panicked = true
					}
					primaryCh <- res
				}()
				res.text, res.replayed, res.err = store.commitWithKeys(t.Context(), idA, keyA, "", nil, func() (string, error) {
					execA.Add(1)
					close(startedA)
					<-releaseA
					switch mode {
					case 1:
						return "", errors.New("synthetic remote error")
					case 2:
						panic("synthetic remote panic")
					default:
						return wantA, nil
					}
				})
			}()
			<-startedA

			// Launch matching coalesced waiter + cancelling waiter + mismatching caller + distinct ID B.
			waiter1Ch := make(chan callRes, 1)
			go func() {
				text, replayed, err := store.commitWithKeys(t.Context(), idA, keyA, "", nil, func() (string, error) {
					execA.Add(1)
					return "must-not-run", nil
				})
				waiter1Ch <- callRes{text: text, replayed: replayed, err: err}
			}()

			cancelCtx, cancelWaiter := context.WithCancel(t.Context())
			waiter2Ch := make(chan callRes, 1)
			go func() {
				text, replayed, err := store.commitWithKeys(cancelCtx, idA, keyA, "", nil, func() (string, error) {
					execA.Add(1)
					return "must-not-run", nil
				})
				waiter2Ch <- callRes{text: text, replayed: replayed, err: err}
			}()

			// Wait deterministically for both waiters to park on flight.done.
			<-waiterReady
			<-waiterReady

			// Mismatching same-ID call must reject immediately while primary is still blocked.
			if _, _, err := store.commitWithKeys(t.Context(), idA, keyA+"-other", "", nil, func() (string, error) {
				execA.Add(1)
				return "must-not-run", nil
			}); err == nil || !strings.Contains(err.Error(), "different") {
				close(releaseA)
				t.Fatalf("seed %d round %d: mismatch returned %v", seed, round, err)
			}
			hitMismatch.Add(1)

			// Distinct request_id B must complete while A is still blocked!
			textB, replayedB, errB := store.commitWithKeys(t.Context(), idB, keyB, "", nil, func() (string, error) {
				execB.Add(1)
				return fmt.Sprintf("ok-%s-%d", idB, rng.IntN(1000)), nil
			})
			if errB != nil || replayedB || textB == "" {
				close(releaseA)
				t.Fatalf("seed %d round %d: distinct write B failed while A blocked: (%q, %v, %v)", seed, round, textB, replayedB, errB)
			}
			hitDistinct.Add(1)

			// Cancel waiter 2 before releasing A.
			cancelWaiter()
			resW2 := <-waiter2Ch
			if !errors.Is(resW2.err, context.Canceled) {
				close(releaseA)
				t.Fatalf("seed %d round %d: cancelled waiter got %v, want context.Canceled", seed, round, resW2.err)
			}
			hitWaitCanceled.Add(1)

			// Release primary A and verify outcomes.
			close(releaseA)
			resP := <-primaryCh
			resW1 := <-waiter1Ch

			if got := execA.Load(); got != 1 {
				t.Fatalf("seed %d round %d: idA executed %d times, want 1", seed, round, got)
			}
			if got := execB.Load(); got != 1 {
				t.Fatalf("seed %d round %d: idB executed %d times, want 1", seed, round, got)
			}

			switch mode {
			case 0:
				if resP.err != nil || resP.text != wantA || resW1.err != nil || resW1.text != wantA || !resW1.replayed {
					t.Fatalf("seed %d round %d: ok coalescing mismatch: P=%+v W1=%+v", seed, round, resP, resW1)
				}
				hitCompleted.Add(1)
				hitCoalesced.Add(1)
			case 1:
				if resP.err == nil || resW1.err == nil || resP.err.Error() != resW1.err.Error() {
					t.Fatalf("seed %d round %d: error coalescing mismatch: P=%+v W1=%+v", seed, round, resP, resW1)
				}
				hitCoalesced.Add(1)
			case 2:
				if !resP.panicked || resW1.err == nil || !strings.Contains(resW1.err.Error(), "unknown") {
					t.Fatalf("seed %d round %d: panic recovery mismatch: P=%+v W1=%+v", seed, round, resP, resW1)
				}
				hitPanicWake.Add(1)
			}
		}

		store.mu.Lock()
		lingering := len(store.inFlight)
		store.mu.Unlock()
		if lingering != 0 {
			t.Fatalf("seed %d: lingering inFlight entries = %d", seed, lingering)
		}
		if _, err := openWriteStore(dir); err != nil {
			t.Fatalf("seed %d: reload after concurrent stress failed: %v", seed, err)
		}
	}

	if hitCoalesced.Load() == 0 || hitMismatch.Load() == 0 || hitWaitCanceled.Load() == 0 || hitPanicWake.Load() == 0 || hitDistinct.Load() == 0 || hitCompleted.Load() == 0 {
		t.Fatalf("anti-vacuity failure: coalesced=%d mismatch=%d canceled=%d panic=%d distinct=%d completed=%d",
			hitCoalesced.Load(), hitMismatch.Load(), hitWaitCanceled.Load(), hitPanicWake.Load(), hitDistinct.Load(), hitCompleted.Load())
	}
}

// TestUIStateMachineProperty runs bounded seeded UI action/render walks and verifies that every
// reachable view satisfies wire.CheckView, state byte bounds, DraftID bounds, offset bounds,
// and single-create idempotency per draft, with anti-vacuity assertions over all modes.
func TestUIStateMachineProperty(t *testing.T) {
	const (
		numSeeds     = 10
		stepsPerSeed = 60
	)

	seenModes := map[string]int{}
	var (
		hitConfirmOK        int
		hitDuplicateConfirm int
		hitRejected         int
		hitMoreOK           int
	)

	for seed := range uint64(numSeeds) {
		rng := rand.New(rand.NewPCG(seed+4242, seed*19+5))
		f := newFakeAnytype(t)
		a := f.app()
		curState := ""
		createdByDraft := map[string]int{}

		for step := range stepsPerSeed {
			stBefore, _ := readState(&ext.UIRequest{UIParams: wire.UIParams{State: curState}})

			var action string
			values := map[string]string{}
			pick := rng.IntN(12)
			// Bias mode-specific forward transitions so multi-step flows (space -> create -> review-create -> confirm-create)
			// and duplicate-confirm idempotency are thoroughly explored alongside arbitrary jumps and adversarial inputs.
			switch {
			case stBefore.Mode == "create" && pick < 5:
				action = "review-create"
				values["type_key"] = "page"
				values["name"] = fmt.Sprintf("Prop Note %d", step)
				values["body"] = "Markdown content line 1\nline 2"
			case stBefore.Mode == "review-create" && pick < 6:
				action = "confirm-create"
			case stBefore.Mode == "objects" && pick < 4:
				action = "create"
			default:
				switch pick {
				case 0:
					action = "spaces"
				case 1:
					action = "space"
					values["id"] = "space-1"
					values["name"] = "Personal"
				case 2:
					action = "search"
					if rng.IntN(4) == 0 {
						values["q"] = "   "
					} else {
						values["q"] = "context"
					}
				case 3:
					action = "detail"
					values["id"] = "object-1"
					values["space"] = "space-1"
				case 4:
					action = "create"
				case 5:
					action = "review-create"
					values["type_key"] = "note"
					values["name"] = fmt.Sprintf("Prop Note %d", step)
					values["body"] = "Markdown content line 1\nline 2"
				case 6:
					action = "confirm-create"
				case 7:
					action = "back"
				case 8:
					action = "more"
				case 9:
					// Adversarial invalid inputs must fail closed cleanly.
					action = "space"
					values["id"] = "../escape"
					values["name"] = "Bad\u202e"
				case 10:
					action = "review-create"
					values["type_key"] = "page"
					values["name"] = "Spoof\u2028Line"
					values["body"] = "Body"
				default:
					action = "detail"
					values["id"] = ".."
					values["space"] = "space-1"
				}
			}

			beforeCreates := len(f.creates)

			res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale:    "en",
				UIVersion: 6,
				Action:    action,
				State:     curState,
				Values:    values,
			}})
			if err != nil {
				hitRejected++
				continue
			}

			if action == "confirm-create" {
				if !res.Pop {
					t.Fatalf("seed %d step %d: confirm-create did not pop", seed, step)
				}
				hitConfirmOK++
				createdByDraft[stBefore.DraftID]++
				delta := len(f.creates) - beforeCreates
				if createdByDraft[stBefore.DraftID] > 1 {
					hitDuplicateConfirm++
					if delta != 0 {
						t.Fatalf("seed %d step %d: duplicate confirm for draft %q caused extra create", seed, step, stBefore.DraftID)
					}
				}
				continue
			}
			if res.View == nil {
				t.Fatalf("seed %d step %d: action %q returned nil view without error", seed, step, action)
			}
			if err := wire.CheckView(res.View); err != nil {
				t.Fatalf("seed %d step %d: action %q produced invalid view: %v", seed, step, action, err)
			}
			if len(res.View.State) > wire.StateMost {
				t.Fatalf("seed %d step %d: state length %d > %d", seed, step, len(res.View.State), wire.StateMost)
			}
			stAfter, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: res.View.State}})
			if err != nil {
				t.Fatalf("seed %d step %d: emitted state failed readState: %v", seed, step, err)
			}
			if len(stAfter.DraftID) > maxDraftIDBytes {
				t.Fatalf("seed %d step %d: DraftID length %d > %d", seed, step, len(stAfter.DraftID), maxDraftIDBytes)
			}
			if stAfter.Offset < 0 || stAfter.Offset > maxOffset {
				t.Fatalf("seed %d step %d: Offset %d out of bounds", seed, step, stAfter.Offset)
			}
			seenModes[stAfter.Mode]++
			if action == "more" {
				hitMoreOK++
			}
			curState = res.View.State

			// Render round-trip must also satisfy wire.CheckView.
			rv, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale:    "en",
				UIVersion: 6,
				State:     curState,
			}})
			if err != nil || wire.CheckView(rv) != nil {
				t.Fatalf("seed %d step %d: render round-trip failed: err=%v check=%v", seed, step, err, wire.CheckView(rv))
			}
		}
	}

	for _, mode := range []string{"", "objects", "detail", "search", "create", "review-create"} {
		if seenModes[mode] == 0 {
			t.Fatalf("anti-vacuity failure: UI mode %q was never reached", mode)
		}
	}
	if hitConfirmOK == 0 || hitDuplicateConfirm == 0 || hitRejected == 0 || hitMoreOK == 0 {
		t.Fatalf("anti-vacuity failure: confirmOK=%d dupConfirm=%d rejected=%d moreOK=%d", hitConfirmOK, hitDuplicateConfirm, hitRejected, hitMoreOK)
	}
}
