package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type oracleEntry struct {
	canonicalKey string
	legacyKey    string
	status       string // "pending" or "done"
	text         string
}

// TestWriteStoreStateMachineProperty runs a bounded seeded model-based property
// test over writeStore covering writes, preflight/mutate/persist failures,
// panic recovery, rollbacks via injected write failures (root-safe), canonical
// and legacy replays, parameter mismatches, restart reloads, and capacity
// enforcement, with explicit anti-vacuity counters.
func TestWriteStoreStateMachineProperty(t *testing.T) {
	const (
		seeds = 5
		steps = 160
	)
	var (
		cSuccess          int
		cReplayDone       int
		cReplayLegacy     int
		cReplayPending    int
		cMismatch         int
		cPreflightFail    int
		cMutateFail       int
		cMutatePanic      int
		cPersistFailRB    int
		cRestart          int
		cCapacityRejected int
	)

	for seed := range uint64(seeds) {
		rng := rand.New(rand.NewPCG(0xA5A4A001+seed, 0x9E3779B97F4A7C15^seed))
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d: openWriteStore: %v", seed, err)
		}
		oracle := make(map[string]oracleEntry)
		const idPool = 24

		assertMatchesDisk := func(step int) {
			t.Helper()
			reloaded, err := openWriteStore(dir)
			if err != nil {
				t.Fatalf("seed %d step %d: reload failed: %v", seed, step, err)
			}
			if len(reloaded.entries) != len(oracle) {
				t.Fatalf("seed %d step %d: disk entries=%d oracle=%d", seed, step, len(reloaded.entries), len(oracle))
			}
			store.mu.Lock()
			memLen := len(store.entries)
			inflightLen := len(store.inflight)
			store.mu.Unlock()
			if inflightLen != 0 {
				t.Fatalf("seed %d step %d: leaked inflight=%d", seed, step, inflightLen)
			}
			if memLen != len(oracle) {
				t.Fatalf("seed %d step %d: mem entries=%d oracle=%d", seed, step, memLen, len(oracle))
			}
			for id, want := range oracle {
				got, ok := reloaded.entries[id]
				if !ok {
					t.Fatalf("seed %d step %d: missing %q on disk", seed, step, id)
				}
				if got.Status != want.status || got.Text != want.text || !receiptKeyMatches(got.Key, want.canonicalKey, want.legacyKey) {
					t.Fatalf("seed %d step %d: id %q disk=%+v want=%+v", seed, step, id, got, want)
				}
			}
		}

		for step := range steps {
			op := rng.IntN(100)
			if op < 10 {
				reloaded, err := openWriteStore(dir)
				if err != nil {
					t.Fatalf("seed %d step %d: restart openWriteStore: %v", seed, step, err)
				}
				store = reloaded
				cRestart++
				assertMatchesDisk(step)
				continue
			}

			id := fmt.Sprintf("req-%d", rng.IntN(idPool))
			payloadNum := rng.IntN(3)
			existing, exists := oracle[id]

			var canonicalKey, legacyKey string
			useMatching := exists && rng.IntN(10) < 7
			if useMatching {
				canonicalKey, legacyKey = existing.canonicalKey, existing.legacyKey
			} else {
				legacyKey = fmt.Sprintf(`asana_create_task:{"workspace_gid":"ws-1","name":"t-%d","notes":"n-%d"}`, payloadNum, step%5)
				canonicalKey = fmt.Sprintf("asana_create_task:sha256:%016x", uint64(payloadNum*100+step%5))
				if exists && (canonicalKey == existing.canonicalKey || legacyKey == existing.legacyKey) {
					canonicalKey += "-diff"
					legacyKey += "-diff"
				}
			}

			// Occasionally seed a legacy-keyed entry directly on disk when absent.
			if !exists && rng.IntN(25) == 0 && len(oracle) < maxWriteReceipts {
				store.mu.Lock()
				store.entries[id] = writeReceipt{Key: legacyKey, Status: "done", StartedAt: time.Now().UTC(), Text: "legacy-ok-" + id}
				if err := store.write(); err != nil {
					store.mu.Unlock()
					t.Fatalf("seed %d step %d: write legacy fixture: %v", seed, step, err)
				}
				store.mu.Unlock()
				oracle[id] = oracleEntry{canonicalKey: canonicalKey, legacyKey: legacyKey, status: "done", text: "legacy-ok-" + id}
				got, executed, err := store.commit(t.Context(), id, canonicalKey, legacyKey, nil, func(context.Context) (string, error) {
					t.Fatalf("seed %d step %d: legacy replay executed mutate", seed, step)
					return "", nil
				})
				if err != nil || executed || got != "legacy-ok-"+id {
					t.Fatalf("seed %d step %d: legacy replay got=%q executed=%v err=%v", seed, step, got, executed, err)
				}
				cReplayLegacy++
				assertMatchesDisk(step)
				continue
			}

			// 0=ok, 1=preflight-fail, 2=mutate-fail, 3=final-persist-fail, 4=mutate-panic
			outcomeKind := rng.IntN(5)
			var mutateCalled atomic.Bool
			var failNextWrite atomic.Bool

			store.mu.Lock()
			store.writeFn = func(path string, data []byte) error {
				if failNextWrite.Swap(false) {
					return errors.New("injected persist error")
				}
				return os.WriteFile(path, data, 0o600)
			}
			store.mu.Unlock()

			preflight := func(context.Context) error {
				if outcomeKind == 1 {
					return errors.New("synthetic preflight rejection")
				}
				return nil
			}
			mutate := func(context.Context) (string, error) {
				mutateCalled.Store(true)
				switch outcomeKind {
				case 2:
					return "", errors.New("synthetic remote failure")
				case 3:
					failNextWrite.Store(true)
				case 4:
					panic("synthetic mutate panic")
				}
				return "done-" + id, nil
			}

			got, executed, err := store.commit(t.Context(), id, canonicalKey, legacyKey, preflight, mutate)

			store.mu.Lock()
			store.writeFn = nil
			store.mu.Unlock()

			if exists {
				if mutateCalled.Load() {
					t.Fatalf("seed %d step %d: existing receipt %q re-executed mutate", seed, step, id)
				}
				if !receiptKeyMatches(existing.canonicalKey, canonicalKey, legacyKey) && !receiptKeyMatches(existing.legacyKey, canonicalKey, legacyKey) {
					if err == nil {
						t.Fatalf("seed %d step %d: mismatch on %q unexpectedly succeeded", seed, step, id)
					}
					cMismatch++
				} else if existing.status == "done" {
					if err != nil || executed || got != existing.text {
						t.Fatalf("seed %d step %d: done replay %q got=%q executed=%v err=%v", seed, step, id, got, executed, err)
					}
					cReplayDone++
				} else {
					if err == nil || !strings.Contains(err.Error(), "unknown outcome") {
						t.Fatalf("seed %d step %d: pending replay %q got err=%v", seed, step, id, err)
					}
					cReplayPending++
				}
				assertMatchesDisk(step)
				continue
			}

			switch outcomeKind {
			case 0:
				if err != nil || !executed || got != "done-"+id {
					t.Fatalf("seed %d step %d: success path got=%q executed=%v err=%v", seed, step, got, executed, err)
				}
				oracle[id] = oracleEntry{canonicalKey: canonicalKey, legacyKey: legacyKey, status: "done", text: "done-" + id}
				cSuccess++
			case 1:
				if err == nil || mutateCalled.Load() {
					t.Fatalf("seed %d step %d: preflight fail err=%v mutate=%v", seed, step, err, mutateCalled.Load())
				}
				cPreflightFail++
			case 2:
				if err == nil || !mutateCalled.Load() {
					t.Fatalf("seed %d step %d: mutate fail err=%v mutate=%v", seed, step, err, mutateCalled.Load())
				}
				oracle[id] = oracleEntry{canonicalKey: canonicalKey, legacyKey: legacyKey, status: "pending"}
				cMutateFail++
			case 3:
				if err == nil || !mutateCalled.Load() {
					t.Fatalf("seed %d step %d: final persist fail err=%v mutate=%v", seed, step, err, mutateCalled.Load())
				}
				store.mu.Lock()
				rolled, ok := store.entries[id]
				store.mu.Unlock()
				if !ok || rolled.Status != "pending" || rolled.Text != "" {
					t.Fatalf("seed %d step %d: memory did not roll back to pending: %+v ok=%v", seed, step, rolled, ok)
				}
				oracle[id] = oracleEntry{canonicalKey: canonicalKey, legacyKey: legacyKey, status: "pending"}
				cPersistFailRB++
			case 4:
				if err == nil || !mutateCalled.Load() || !strings.Contains(err.Error(), "aborted unexpectedly") {
					t.Fatalf("seed %d step %d: mutate panic err=%v mutate=%v", seed, step, err, mutateCalled.Load())
				}
				oracle[id] = oracleEntry{canonicalKey: canonicalKey, legacyKey: legacyKey, status: "pending"}
				cMutatePanic++
			}
			assertMatchesDisk(step)
		}
	}

	// Capacity boundary check at maxWriteReceipts (256).
	capDir := t.TempDir()
	capStore, err := openWriteStore(capDir)
	if err != nil {
		t.Fatal(err)
	}
	for i := range maxWriteReceipts {
		id := fmt.Sprintf("cap-%03d", i)
		if _, _, err := capStore.commit(t.Context(), id, "k-"+id, "", nil, func(context.Context) (string, error) {
			return "ok", nil
		}); err != nil {
			t.Fatalf("cap write %d failed: %v", i, err)
		}
	}
	if _, _, err := capStore.commit(t.Context(), "cap-overflow", "k-over", "", nil, func(context.Context) (string, error) {
		t.Fatal("overflow write executed mutate")
		return "", nil
	}); err == nil {
		t.Fatal("257th receipt unexpectedly succeeded")
	} else {
		cCapacityRejected++
	}

	// Anti-vacuity assertions: every state-machine branch MUST have executed.
	for name, count := range map[string]int{
		"success":          cSuccess,
		"replayDone":       cReplayDone,
		"replayLegacy":     cReplayLegacy,
		"replayPending":    cReplayPending,
		"mismatch":         cMismatch,
		"preflightFail":    cPreflightFail,
		"mutateFail":       cMutateFail,
		"mutatePanic":      cMutatePanic,
		"persistFailRB":    cPersistFailRB,
		"restart":          cRestart,
		"capacityRejected": cCapacityRejected,
	} {
		if count == 0 {
			t.Fatalf("anti-vacuity failure: state machine branch %q was never exercised", name)
		}
	}
}

// TestWriteStoreConcurrentSingleflightProperty runs a bounded seeded concurrent
// property test exercising overlapping same-ID coalescing, parameter mismatches,
// waiter cancellations, panic recovery, and unrelated concurrent writes with
// anti-vacuity gates.
func TestWriteStoreConcurrentSingleflightProperty(t *testing.T) {
	const rounds = 6
	var (
		cCoalesced atomic.Int64
		cMismatch  atomic.Int64
		cCanceled  atomic.Int64
		cDistinct  atomic.Int64
		cPanics    atomic.Int64
	)

	for seed := range uint64(rounds) {
		rng := rand.New(rand.NewPCG(0x51A9F110+seed, 0xD1B54A32D192ED03^seed))
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}

		const idCount = 6
		gates := make([]chan struct{}, idCount)
		entered := make([]chan struct{}, idCount)
		var execCounts [idCount]atomic.Int32
		for i := range idCount {
			gates[i] = make(chan struct{})
			entered[i] = make(chan struct{})
		}

		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()

		waitCh := make(chan int, 64)
		store.onWait = func(id string) {
			idx, _ := strconv.Atoi(strings.TrimPrefix(id, "sf-"))
			waitCh <- idx
		}

		modes := make([]int, idCount) // 0=ok, 1=fail, 2=panic
		for i := range idCount {
			modes[i] = rng.IntN(3)
		}
		// Guarantee at least one panic across the rounds.
		modes[int(seed)%idCount] = 2

		var wg sync.WaitGroup
		for i := range idCount {
			id := fmt.Sprintf("sf-%d", i)
			key := fmt.Sprintf("asana_create_task:sha256:k-%d", i)
			mode := modes[i]
			wg.Add(1)
			go func(idx int, reqID, k string, outcome int) {
				defer wg.Done()
				text, executed, err := store.commit(ctx, reqID, k, "", nil, func(context.Context) (string, error) {
					if execCounts[idx].Add(1) == 1 {
						close(entered[idx])
					}
					select {
					case <-gates[idx]:
					case <-ctx.Done():
						return "", ctx.Err()
					}
					switch outcome {
					case 1:
						return "", errors.New("synthetic concurrent remote fail")
					case 2:
						cPanics.Add(1)
						panic("synthetic concurrent panic")
					default:
						return "res-" + reqID, nil
					}
				})
				switch outcome {
				case 0:
					if err != nil || !executed || text != "res-"+reqID {
						t.Errorf("seed %d id %s: got text=%q executed=%v err=%v", seed, reqID, text, executed, err)
					}
				case 1, 2:
					if err == nil {
						t.Errorf("seed %d id %s (mode %d): expected error", seed, reqID, outcome)
					}
				}
			}(i, id, key, mode)
		}

		// Wait until ALL distinct leaders enter mutate concurrently (proves no global lock across I/O).
		for i := range idCount {
			select {
			case <-entered[i]:
				cDistinct.Add(1)
			case <-ctx.Done():
				for j := range idCount {
					close(gates[j])
				}
				t.Fatalf("seed %d: leader %d blocked behind unrelated request_id", seed, i)
			}
		}

		for i := range idCount {
			id := fmt.Sprintf("sf-%d", i)
			key := fmt.Sprintf("asana_create_task:sha256:k-%d", i)

			// 1. Immediate mismatch while active.
			if _, _, err := store.commit(ctx, id, key+"-mismatch", "", nil, func(context.Context) (string, error) {
				t.Errorf("seed %d id %s: mismatch executed mutate", seed, id)
				return "", nil
			}); err == nil {
				t.Errorf("seed %d id %s: mismatch unexpectedly succeeded", seed, id)
			} else {
				cMismatch.Add(1)
			}

			// 2. Canceled waiter.
			wCtx, wCancel := context.WithCancel(ctx)
			wCancel()
			if _, _, err := store.commit(wCtx, id, key, "", nil, func(context.Context) (string, error) {
				return "", nil
			}); !errors.Is(err, context.Canceled) {
				t.Errorf("seed %d id %s: canceled waiter err=%v", seed, id, err)
			} else {
				cCanceled.Add(1)
			}

			// 3. Matching coalescing waiter.
			outcome := modes[i]
			wg.Add(1)
			go func(idx int, reqID, k string, wantOutcome int) {
				defer wg.Done()
				text, executed, err := store.commit(ctx, reqID, k, "", nil, func(context.Context) (string, error) {
					execCounts[idx].Add(1)
					return "should-not-run", nil
				})
				if executed {
					t.Errorf("seed %d id %s: coalesced waiter reported executed=true", seed, reqID)
				}
				if wantOutcome == 0 && (err != nil || text != "res-"+reqID) {
					t.Errorf("seed %d id %s: coalesced waiter got text=%q err=%v", seed, reqID, text, err)
				}
				if wantOutcome != 0 && err == nil {
					t.Errorf("seed %d id %s: coalesced waiter expected failure", seed, reqID)
				}
				cCoalesced.Add(1)
			}(i, id, key, outcome)
		}

		// Wait until every matching + canceled waiter reached onWait (2 per id).
		for range idCount * 2 {
			select {
			case <-waitCh:
			case <-ctx.Done():
				for j := range idCount {
					close(gates[j])
				}
				t.Fatalf("seed %d: waiters did not reach active.done", seed)
			}
		}

		for _, idx := range rng.Perm(idCount) {
			close(gates[idx])
		}
		wg.Wait()

		for i := range idCount {
			if got := execCounts[i].Load(); got != 1 {
				t.Fatalf("seed %d id sf-%d: execCount=%d, want 1", seed, i, got)
			}
		}
		reloaded, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d: reload failed: %v", seed, err)
		}
		store.mu.Lock()
		memEntries := len(store.entries)
		inflightLeft := len(store.inflight)
		store.mu.Unlock()
		if inflightLeft != 0 {
			t.Fatalf("seed %d: leaked inflight=%d", seed, inflightLeft)
		}
		if len(reloaded.entries) != memEntries || memEntries != idCount {
			t.Fatalf("seed %d: disk=%d mem=%d want=%d", seed, len(reloaded.entries), memEntries, idCount)
		}
	}

	if cCoalesced.Load() == 0 || cMismatch.Load() == 0 || cCanceled.Load() == 0 || cDistinct.Load() == 0 || cPanics.Load() == 0 {
		t.Fatalf("anti-vacuity failure: coalesced=%d mismatch=%d canceled=%d distinct=%d panics=%d",
			cCoalesced.Load(), cMismatch.Load(), cCanceled.Load(), cDistinct.Load(), cPanics.Load())
	}
}

// TestUIStateMachineProperty exercises seeded random navigation, pagination
// (more/previous), editor, review, confirm, complete, and adversarial UI
// actions across locales and UI versions, asserting wire.CheckView,
// wire.StateMost, readState round-trip, DraftID limits, and anti-vacuity.
func TestUIStateMachineProperty(t *testing.T) {
	f := newFakeAsana(t)
	a := f.app()
	store, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	a.receipts = store

	localesList := []string{"en", "ja", "zh-Hans"}
	uiVersions := []int{1, 3, 6}
	allActions := []string{
		"workspaces", "workspace", "more", "previous", "detail",
		"create", "review-create", "confirm-create", "complete", "back", "unknown",
	}

	seenModes := map[string]int{}
	var validViews, rejectedActions, confirmedWrites, moreSteps, prevSteps int

	const (
		seeds = 4
		steps = 120
	)
	for seed := range uint64(seeds) {
		rng := rand.New(rand.NewPCG(0x0157A7E+seed, 0xA24BAED4963EE407^seed))
		curState := ""
		curMode := ""
		for step := range steps {
			var act string
			if rng.IntN(10) < 7 {
				switch curMode {
				case "":
					choices := []string{"workspace", "more", "previous", "workspaces"}
					act = choices[rng.IntN(len(choices))]
				case "tasks":
					choices := []string{"detail", "create", "more", "previous", "workspaces"}
					act = choices[rng.IntN(len(choices))]
				case "detail":
					choices := []string{"complete", "back", "workspaces"}
					act = choices[rng.IntN(len(choices))]
				case "create":
					choices := []string{"review-create", "back"}
					act = choices[rng.IntN(len(choices))]
				case "review-create":
					choices := []string{"confirm-create", "create", "back"}
					act = choices[rng.IntN(len(choices))]
				default:
					act = allActions[rng.IntN(len(allActions))]
				}
			} else {
				act = allActions[rng.IntN(len(allActions))]
			}
			locale := localesList[rng.IntN(len(localesList))]
			uiVer := uiVersions[rng.IntN(len(uiVersions))]

			vals := map[string]string{}
			switch act {
			case "workspace":
				switch rng.IntN(4) {
				case 0:
					vals = map[string]string{"gid": "../evil", "name": "Bad"}
				case 1:
					vals = map[string]string{"gid": "workspace-1", "name": "Spoof\u202eWS"}
				default:
					vals = map[string]string{"gid": "workspace-1", "name": "Personal"}
				}
			case "detail":
				if rng.IntN(4) == 0 {
					vals = map[string]string{"gid": ".."}
				} else {
					vals = map[string]string{"gid": "task-1"}
				}
			case "more":
				if rng.IntN(4) == 0 {
					vals = map[string]string{"offset": "bad\noffset"}
				} else {
					vals = map[string]string{"offset": fmt.Sprintf("off-%d-%d", seed, step)}
				}
			case "review-create":
				switch rng.IntN(4) {
				case 0:
					vals = map[string]string{"name": fmt.Sprintf("Task %d", step), "notes": fmt.Sprintf("Notes %d", step), "project_gid": "project-1", "due_on": "2026-11-30"}
				case 1:
					vals = map[string]string{"name": fmt.Sprintf("Simple %d", step), "notes": "", "project_gid": "", "due_on": ""}
				case 2:
					vals = map[string]string{"name": "Spoof\u2028Line", "notes": "Body"}
				case 3:
					vals = map[string]string{"name": "Huge", "notes": strings.Repeat("注", 6000)}
				}
			}

			req := &ext.UIRequest{UIParams: wire.UIParams{
				Locale:    locale,
				UIVersion: uiVer,
				Action:    act,
				State:     curState,
				Values:    vals,
			}}
			res, err := a.action(t.Context(), req)
			if err != nil {
				rejectedActions++
				continue
			}
			if res == nil {
				t.Fatalf("seed %d step %d act %s: nil ActionResult without error", seed, step, act)
			}
			if res.Pop {
				confirmedWrites++
				curState = ""
				curMode = ""
				continue
			}
			if res.View == nil {
				t.Fatalf("seed %d step %d act %s: nil View and Pop=false", seed, step, act)
			}
			if err := wire.CheckView(res.View); err != nil {
				t.Fatalf("seed %d step %d act %s: CheckView failed: %v", seed, step, act, err)
			}
			if len(res.View.State) > wire.StateMost {
				t.Fatalf("seed %d step %d act %s: state length %d > %d", seed, step, act, len(res.View.State), wire.StateMost)
			}
			decoded, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: res.View.State}})
			if err != nil {
				t.Fatalf("seed %d step %d act %s: emitted state failed readState: %v", seed, step, act, err)
			}
			if decoded.DraftID != "" && !validDraftID(decoded.DraftID) {
				t.Fatalf("seed %d step %d act %s: emitted invalid DraftID %q", seed, step, act, decoded.DraftID)
			}
			if act == "more" {
				moreSteps++
			}
			if act == "previous" {
				prevSteps++
			}
			seenModes[decoded.Mode]++
			validViews++
			curState = res.View.State
			curMode = decoded.Mode
		}
	}

	if _, err := openWriteStore(filepath.Dir(store.path)); err != nil {
		t.Fatalf("write store after UI property test failed reload: %v", err)
	}

	if validViews < 20 || rejectedActions < 20 || confirmedWrites == 0 || moreSteps == 0 || prevSteps == 0 {
		t.Fatalf("anti-vacuity failure: validViews=%d rejectedActions=%d confirmedWrites=%d more=%d prev=%d",
			validViews, rejectedActions, confirmedWrites, moreSteps, prevSteps)
	}
	for _, mode := range []string{"", "tasks", "detail", "create", "review-create"} {
		if seenModes[mode] == 0 {
			t.Fatalf("anti-vacuity failure: UI mode %q was never reached (seen=%v)", mode, seenModes)
		}
	}
}
