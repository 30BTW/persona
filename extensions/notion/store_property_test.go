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
	store.mu.Unlock()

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

		model := map[string]receiptModelEntry{}
		executed := map[string]int{}
		knownIDs := make([]string, 0, 64)
		nextFresh := 0

		makeKeys := func(actionIdx int, variant int) (string, string) {
			if actionIdx%2 == 0 {
				k, leg, err := hashReceiptKey(appendReceiptPayload{
					Action: "notion_append",
					Kind:   "paragraph",
					PageID: fmt.Sprintf("page-%d", variant%5),
					Text:   fmt.Sprintf("note-%d-%d", actionIdx, variant),
				})
				if err != nil {
					t.Fatal(err)
				}
				return k, leg
			}
			k, leg, err := hashReceiptKey(createReceiptPayload{
				Action:   "notion_create",
				Content:  fmt.Sprintf("body-%d", variant),
				ParentID: fmt.Sprintf("parent-%d", variant%5),
				Title:    fmt.Sprintf("title-%d-%d", actionIdx, variant),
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
			legacyDoneID:    {Key: legacyDonePlain, Status: "done", StartedAt: time.Now().UTC(), Text: "Legacy done result"},
			legacyPendingID: {Key: legacyPendingPlain, Status: "pending", StartedAt: time.Now().UTC()},
		}
		rawInit, err := json.Marshal(initialDisk)
		if err != nil {
			t.Fatal(err)
		}
		if err := pluginkit.WriteFileAtomic(filepath.Join(dir, "write-receipts.json"), rawInit, 0o600); err != nil {
			t.Fatal(err)
		}
		store, err = openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d: reload legacy receipts: %v", seed, err)
		}
		installHook(store)
		model[legacyDoneID] = receiptModelEntry{key: legacyDoneKey, legacyKey: legacyDonePlain, status: "done", text: "Legacy done result"}
		model[legacyPendingID] = receiptModelEntry{key: legacyPendingKey, legacyKey: legacyPendingPlain, status: "pending"}
		knownIDs = append(knownIDs, legacyDoneID, legacyPendingID)

		for step := range 220 {
			op := rng.IntN(100)

			switch {
			case op < 8:
				// Reload from disk and verify exact state preservation.
				reloaded, err := openWriteStore(dir)
				if err != nil {
					t.Fatalf("seed %d step %d: reload: %v", seed, step, err)
				}
				installHook(reloaded)
				store = reloaded
				stats.reloads++

			case op < 38 && len(knownIDs) > 0:
				// Exercise replay, pending refusal, or parameter mismatch on an existing ID.
				id := knownIDs[rng.IntN(len(knownIDs))]
				entry, exists := model[id]
				if !exists {
					continue
				}
				mismatch := rng.IntN(4) == 0
				key, legacyKey := entry.key, entry.legacyKey
				if mismatch {
					key, legacyKey = makeKeys(step, 9999+step)
				}
				preflightRan := false
				fnRan := false
				text, replayed, err := store.commitWithKeys(t.Context(), id, key, legacyKey,
					func() error { preflightRan = true; return nil },
					func() (string, error) { fnRan = true; executed[id]++; return "unexpected", nil },
				)
				if preflightRan || fnRan {
					t.Fatalf("seed %d step %d: existing receipt %q invoked preflight=%v fn=%v", seed, step, id, preflightRan, fnRan)
				}
				if mismatch {
					if err == nil {
						t.Fatalf("seed %d step %d: mismatch on %q unexpectedly succeeded", seed, step, id)
					}
					stats.keyMismatches++
				} else if entry.status == "done" {
					if err != nil || !replayed || text != entry.text {
						t.Fatalf("seed %d step %d: done replay %q got (%q, %v, %v), want (%q, true, nil)", seed, step, id, text, replayed, err, entry.text)
					}
					stats.replays++
					if id == legacyDoneID {
						stats.legacyDoneReplays++
					}
				} else {
					if err == nil || replayed {
						t.Fatalf("seed %d step %d: pending receipt %q got (%q, %v, %v), want error", seed, step, id, text, replayed, err)
					}
					stats.pendingRefusals++
					if id == legacyPendingID {
						stats.legacyPendingRefusals++
					}
				}

			default:
				// Fresh request ID exercising preflight, cancel, reserve failure, fn failure,
				// complete failure rollback, text clipping, and normal completion.
				id := fmt.Sprintf("req-%d-%d", seed, nextFresh)
				nextFresh++
				key, legacyKey := makeKeys(step, nextFresh)

				mode := rng.IntN(10)
				ctx := t.Context()
				var cancel context.CancelFunc
				var preflight func() error
				if mode == 0 {
					preflight = func() error { return errors.New("not configured") }
				} else if mode == 1 {
					ctx, cancel = context.WithCancel(t.Context())
					cancel()
				}
				if mode == 2 {
					failNextWrite.Store(true)
				}

				longText := mode == 3
				wantText := fmt.Sprintf("Committed %s", id)
				if longText {
					wantText = strings.Repeat("Z", maxReceiptTextRunes+250)
				}
				fnErr := mode == 4
				completeFail := mode == 5

				fnCalled := false
				text, replayed, err := store.commitWithKeys(ctx, id, key, legacyKey, preflight, func() (string, error) {
					fnCalled = true
					executed[id]++
					if fnErr {
						return "", errors.New("remote Notion error")
					}
					if completeFail {
						failNextWrite.Store(true)
					}
					return wantText, nil
				})
				if cancel != nil {
					cancel()
				}
				failNextWrite.Store(false)

				if replayed {
					t.Fatalf("seed %d step %d: fresh id %q reported replayed=true", seed, step, id)
				}
				switch {
				case len(model) >= maxReceiptEntries:
					if err == nil || fnCalled {
						t.Fatalf("seed %d step %d: over-capacity id %q got fnCalled=%v err=%v", seed, step, id, fnCalled, err)
					}
					stats.capacityRejects++
				case mode == 0:
					if err == nil || fnCalled {
						t.Fatalf("seed %d step %d: preflight failure got fnCalled=%v err=%v", seed, step, fnCalled, err)
					}
					stats.preflightRejects++
				case mode == 1:
					if !errors.Is(err, context.Canceled) || fnCalled {
						t.Fatalf("seed %d step %d: cancelled ctx got fnCalled=%v err=%v", seed, step, fnCalled, err)
					}
					stats.cancelRejects++
				case mode == 2:
					if err == nil || fnCalled {
						t.Fatalf("seed %d step %d: reserve disk failure got fnCalled=%v err=%v", seed, step, fnCalled, err)
					}
					stats.reserveDiskFailures++
				case mode == 4:
					if err == nil || !fnCalled {
						t.Fatalf("seed %d step %d: fn failure got fnCalled=%v err=%v", seed, step, fnCalled, err)
					}
					model[id] = receiptModelEntry{key: key, legacyKey: legacyKey, status: "pending"}
					knownIDs = append(knownIDs, id)
					stats.fnFailures++
				case mode == 5:
					if err == nil || !fnCalled {
						t.Fatalf("seed %d step %d: complete disk failure got fnCalled=%v err=%v", seed, step, fnCalled, err)
					}
					// Complete disk failure MUST roll back memory to pending, matching disk.
					model[id] = receiptModelEntry{key: key, legacyKey: legacyKey, status: "pending"}
					knownIDs = append(knownIDs, id)
					stats.completeDiskFailures++
				default:
					wantClipped := clipText(wantText, maxReceiptTextRunes)
					if err != nil || !fnCalled || text != wantClipped {
						t.Fatalf("seed %d step %d: commit %q got (%q, fnCalled=%v, err=%v), want (%q, true, nil)", seed, step, id, text, fnCalled, err, wantClipped)
					}
					model[id] = receiptModelEntry{key: key, legacyKey: legacyKey, status: "done", text: wantClipped}
					knownIDs = append(knownIDs, id)
					stats.doneCommits++
					if longText {
						stats.clippedTexts++
					}
				}
			}

			if step%10 == 0 {
				assertStoreMatchesModel(t, dir, store, model, executed)
			}
		}

		// Explicitly drive the store to the 256-entry capacity boundary on the first seed
		// and verify entry 257 is refused while existing replays still work.
		if seed == seeds[0] {
			for len(model) < maxReceiptEntries {
				id := fmt.Sprintf("cap-%d", len(model))
				key, legacyKey := makeKeys(len(model), len(model))
				got, replayed, err := store.commitWithKeys(t.Context(), id, key, legacyKey, nil, func() (string, error) {
					executed[id]++
					return "ok-" + id, nil
				})
				if err != nil || replayed || got != "ok-"+id {
					t.Fatalf("filling cap at %d failed: %v", len(model), err)
				}
				model[id] = receiptModelEntry{key: key, legacyKey: legacyKey, status: "done", text: "ok-" + id}
			}
			overKey, overLegacy := makeKeys(999, 999)
			overCalled := false
			if _, _, err := store.commitWithKeys(t.Context(), "cap-overflow", overKey, overLegacy, nil, func() (string, error) {
				overCalled = true
				return "nope", nil
			}); err == nil || overCalled {
				t.Fatalf("257th entry was not rejected: overCalled=%v err=%v", overCalled, err)
			}
			stats.capacityRejects++
			// Existing done receipt must still replay offline when full.
			got, replayed, err := store.commitWithKeys(t.Context(), legacyDoneID, legacyDoneKey, legacyDonePlain, nil, func() (string, error) {
				return "unexpected", nil
			})
			if err != nil || !replayed || got != "Legacy done result" {
				t.Fatalf("replay at full capacity failed: (%q, %v, %v)", got, replayed, err)
			}
			stats.legacyDoneReplays++
		}

		assertStoreMatchesModel(t, dir, store, model, executed)
	}

	// Anti-vacuity gates: every protocol branch must be exercised across the seeded run.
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
			t.Fatalf("anti-vacuity failure: %s was never exercised (count=0)", c.name)
		}
	}
}

func TestWriteStoreConcurrentSameIDAndDistinctIDRace(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}

	// 1. N goroutines racing on the SAME request_id: remote fn must run at most once.
	const contenders = 16
	var sameExecs atomic.Int32
	var successes atomic.Int32
	var wg sync.WaitGroup
	start := make(chan struct{})
	key, legacyKey, err := hashReceiptKey(appendReceiptPayload{
		Action: "notion_append", Kind: "todo", PageID: "page-1", Text: "contended",
	})
	if err != nil {
		t.Fatal(err)
	}
	wg.Add(contenders)
	for range contenders {
		go func() {
			defer wg.Done()
			<-start
			txt, _, err := store.commitWithKeys(t.Context(), "contended-id", key, legacyKey, nil, func() (string, error) {
				sameExecs.Add(1)
				return "done-contended", nil
			})
			if err == nil {
				if txt != "done-contended" {
					t.Errorf("unexpected text %q", txt)
				}
				successes.Add(1)
			}
		}()
	}
	close(start)
	wg.Wait()

	if got := sameExecs.Load(); got != 1 {
		t.Fatalf("same-ID contenders executed fn %d times, want exactly 1", got)
	}
	if got := successes.Load(); got != contenders {
		t.Fatalf("same-ID contenders succeeded = %d, want all %d to share first result", got, contenders)
	}
	store.mu.Lock()
	leakedInFlight := len(store.inFlight)
	store.mu.Unlock()
	if leakedInFlight != 0 {
		t.Fatalf("inFlight leaked %d entries, want 0", leakedInFlight)
	}

	// 2. M distinct concurrent writes mixing successes, remote failures, and replays.
	const distinctCount = 24
	var distinctExecs [distinctCount]atomic.Int32
	start2 := make(chan struct{})
	wg.Add(distinctCount)
	for i := range distinctCount {
		go func(idx int) {
			defer wg.Done()
			<-start2
			id := fmt.Sprintf("distinct-%d", idx)
			k, leg, err := hashReceiptKey(createReceiptPayload{
				Action: "notion_create", ParentID: "page-1", Title: fmt.Sprintf("Title %d", idx),
			})
			if err != nil {
				t.Errorf("hashReceiptKey: %v", err)
				return
			}
			_, _, err = store.commitWithKeys(t.Context(), id, k, leg, nil, func() (string, error) {
				distinctExecs[idx].Add(1)
				if idx%2 == 1 {
					return "", errors.New("simulated remote error")
				}
				return fmt.Sprintf("created-%d", idx), nil
			})
			if idx%2 == 0 && err != nil {
				t.Errorf("distinct-%d failed: %v", idx, err)
			}
			if idx%2 == 1 && err == nil {
				t.Errorf("distinct-%d succeeded unexpectedly", idx)
			}
		}(i)
	}
	close(start2)
	wg.Wait()

	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("reload after concurrent distinct writes: %v", err)
	}
	if reloaded.entries["contended-id"].Status != "done" {
		t.Fatalf("contended-id status = %q, want done", reloaded.entries["contended-id"].Status)
	}
	for i := range distinctCount {
		if got := distinctExecs[i].Load(); got != 1 {
			t.Fatalf("distinct-%d executed %d times, want 1", i, got)
		}
		wantStatus := "done"
		if i%2 == 1 {
			wantStatus = "pending"
		}
		id := fmt.Sprintf("distinct-%d", i)
		if got := reloaded.entries[id].Status; got != wantStatus {
			t.Fatalf("%s status = %q, want %q", id, got, wantStatus)
		}
	}
}

func TestUIStateMachineBoundedProperty(t *testing.T) {
	f := newFakeNotion(t)
	a := f.app()

	rng := rand.New(rand.NewPCG(20261227, 424242))
	state := ""
	actionCounts := map[string]int{}

	actions := []func(curState string) (*wire.ActionResult, error){
		func(cur string) (*wire.ActionResult, error) {
			actionCounts["search"]++
			return a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: "en", UIVersion: 6, State: cur, Action: "search",
				Values: map[string]string{"q": fmt.Sprintf("query-%d", rng.IntN(5))},
			}})
		},
		func(cur string) (*wire.ActionResult, error) {
			actionCounts["detail"]++
			return a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: "en", UIVersion: 6, State: cur, Action: "detail",
				Values: map[string]string{"id": "page-1"},
			}})
		},
		func(cur string) (*wire.ActionResult, error) {
			actionCounts["back"]++
			return a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: "en", UIVersion: 6, State: cur, Action: "back",
			}})
		},
		func(cur string) (*wire.ActionResult, error) {
			actionCounts["create"]++
			return a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: "en", UIVersion: 6, State: cur, Action: "create",
			}})
		},
		func(cur string) (*wire.ActionResult, error) {
			actionCounts["review-create"]++
			return a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: "en", UIVersion: 6, State: cur, Action: "review-create",
				Values: map[string]string{
					"parent_id": "page-1",
					"title":     fmt.Sprintf("Title %d", rng.IntN(100)),
					"content":   strings.Repeat("x\n", 1+rng.IntN(50)),
				},
			}})
		},
		func(cur string) (*wire.ActionResult, error) {
			actionCounts["append"]++
			return a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: "en", UIVersion: 6, State: cur, Action: "append",
			}})
		},
		func(cur string) (*wire.ActionResult, error) {
			actionCounts["review-append"]++
			return a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: "en", UIVersion: 6, State: cur, Action: "review-append",
				Values: map[string]string{
					"kind": "todo",
					"text": fmt.Sprintf("Task %d", rng.IntN(100)),
				},
			}})
		},
	}

	viewsChecked := 0
	for step := range 120 {
		idx := rng.IntN(len(actions))
		res, err := actions[idx](state)
		if err != nil {
			continue
		}
		if res != nil && res.View != nil {
			if err := wire.CheckView(res.View); err != nil {
				t.Fatalf("step %d: CheckView failed: %v", step, err)
			}
			if len(res.View.State) > wire.StateMost {
				t.Fatalf("step %d: state length %d > %d", step, len(res.View.State), wire.StateMost)
			}
			state = res.View.State
			viewsChecked++

			// Re-rendering the emitted state must also always succeed and pass CheckView.
			rerendered, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: "en", UIVersion: 6, State: state,
			}})
			if err != nil {
				t.Fatalf("step %d: re-render emitted state failed: %v (state=%s)", step, err, state)
			}
			if err := wire.CheckView(rerendered); err != nil {
				t.Fatalf("step %d: CheckView(re-render) failed: %v", step, err)
			}
		}
	}

	if viewsChecked < 50 {
		t.Fatalf("anti-vacuity failure: only %d views checked", viewsChecked)
	}
	for _, name := range []string{"search", "detail", "back", "create", "review-create", "append", "review-append"} {
		if actionCounts[name] == 0 {
			t.Fatalf("anti-vacuity failure: action %q was never exercised", name)
		}
	}
}

func TestWriteStoreInFlightCoalescingProperty(t *testing.T) {
	type coalescingStats struct {
		coalescedSuccesses      int
		coalescedFnErrors       int
		coalescedCompleteErrors int
		coalescedMismatches     int
		coalescedWaiterCancels  int
		distinctConcurrent      int
		panicRecoveries         int
	}
	var stats coalescingStats

	seeds := []uint64{11, 29, 103, 777}
	for _, seed := range seeds {
		rng := rand.New(rand.NewPCG(seed, seed^0x517cc1b727220a95))
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d: openWriteStore: %v", seed, err)
		}

		var failComplete atomic.Bool
		store.writeFn = func(path string, data []byte) error {
			if failComplete.Swap(false) {
				return errors.New("injected complete disk error")
			}
			return pluginkit.WriteFileAtomic(path, data, 0o600)
		}
		waitNotified := make(chan struct{}, 64)
		store.onWait = func() {
			waitNotified <- struct{}{}
		}

		model := map[string]receiptModelEntry{}
		executed := map[string]int{}

		for round := range 24 {
			id := fmt.Sprintf("coal-%d-%d", seed, round)
			key, legacyKey, err := hashReceiptKey(appendReceiptPayload{
				Action: "notion_append", Kind: "paragraph", PageID: "page-1", Text: fmt.Sprintf("msg-%d-%d", seed, round),
			})
			if err != nil {
				t.Fatal(err)
			}
			badKey, badLegacy, err := hashReceiptKey(appendReceiptPayload{
				Action: "notion_append", Kind: "paragraph", PageID: "page-1", Text: fmt.Sprintf("mismatch-%d-%d", seed, round),
			})
			if err != nil {
				t.Fatal(err)
			}

			// Select owner behavior: 0..2 success, 3 fn error, 4 complete disk failure, 5 panic.
			behavior := rng.IntN(6)
			if round < 6 {
				behavior = round
			}

			entered := make(chan struct{})
			release := make(chan struct{})
			var execCount atomic.Int32
			wantText := fmt.Sprintf("result-%d-%d", seed, round)

			type resMsg struct {
				text     string
				replayed bool
				err      error
				panicked bool
			}
			ownerCh := make(chan resMsg, 1)
			go func() {
				defer func() {
					if r := recover(); r != nil {
						ownerCh <- resMsg{panicked: true}
					}
				}()
				txt, rep, err := store.commitWithKeys(t.Context(), id, key, legacyKey, nil, func() (string, error) {
					execCount.Add(1)
					close(entered)
					<-release
					switch behavior {
					case 3:
						return "", errors.New("simulated remote error")
					case 4:
						failComplete.Store(true)
						return wantText, nil
					case 5:
						panic("simulated panic in fn")
					default:
						return wantText, nil
					}
				})
				ownerCh <- resMsg{text: txt, replayed: rep, err: err}
			}()
			<-entered

			// Launch 1..3 matching live waiters, optionally 1 cancelled waiter, 1 mismatch, and 1 distinct concurrent write.
			liveWaiters := 1 + rng.IntN(3)
			waiterChs := make([]chan resMsg, liveWaiters)
			for i := range liveWaiters {
				ch := make(chan resMsg, 1)
				waiterChs[i] = ch
				go func() {
					txt, rep, err := store.commitWithKeys(t.Context(), id, key, legacyKey, nil, func() (string, error) {
						execCount.Add(1)
						return "must-not-run", nil
					})
					ch <- resMsg{text: txt, replayed: rep, err: err}
				}()
				<-waitNotified
			}

			// Cancelled waiter must unblock before owner finishes.
			if rng.IntN(2) == 0 || round == 0 {
				wctx, wcancel := context.WithCancel(t.Context())
				cancelCh := make(chan error, 1)
				go func() {
					_, _, err := store.commitWithKeys(wctx, id, key, legacyKey, nil, func() (string, error) {
						execCount.Add(1)
						return "must-not-run", nil
					})
					cancelCh <- err
				}()
				<-waitNotified
				wcancel()
				if err := <-cancelCh; !errors.Is(err, context.Canceled) {
					close(release)
					t.Fatalf("seed %d round %d: cancelled waiter err = %v, want context.Canceled", seed, round, err)
				}
				stats.coalescedWaiterCancels++
			}

			// Parameter mismatch must fail immediately before owner finishes.
			if rng.IntN(2) == 0 || round == 1 {
				if _, _, err := store.commitWithKeys(t.Context(), id, badKey, badLegacy, nil, func() (string, error) {
					execCount.Add(1)
					return "must-not-run", nil
				}); err == nil {
					close(release)
					t.Fatalf("seed %d round %d: mismatch unexpectedly succeeded", seed, round)
				}
				stats.coalescedMismatches++
			}

			// Distinct request_id must complete concurrently while owner is still paused.
			if rng.IntN(2) == 0 || round == 2 {
				otherID := fmt.Sprintf("other-%d-%d", seed, round)
				otherKey, otherLegacy, err := hashReceiptKey(createReceiptPayload{
					Action: "notion_create", ParentID: "page-1", Title: otherID,
				})
				if err != nil {
					close(release)
					t.Fatal(err)
				}
				got, rep, err := store.commitWithKeys(t.Context(), otherID, otherKey, otherLegacy, nil, func() (string, error) {
					return "ok-" + otherID, nil
				})
				if err != nil || rep || got != "ok-"+otherID {
					close(release)
					t.Fatalf("seed %d round %d: distinct concurrent write failed: (%q, %v, %v)", seed, round, got, rep, err)
				}
				model[otherID] = receiptModelEntry{key: otherKey, legacyKey: otherLegacy, status: "done", text: "ok-" + otherID}
				executed[otherID] = 1
				stats.distinctConcurrent++
			}

			close(release)
			ownerRes := <-ownerCh
			executed[id] = int(execCount.Load())
			if execCount.Load() != 1 {
				t.Fatalf("seed %d round %d: fn executed %d times, want 1", seed, round, execCount.Load())
			}

			for i, ch := range waiterChs {
				wRes := <-ch
				switch behavior {
				case 3:
					if wRes.err == nil {
						t.Fatalf("seed %d round %d waiter %d: expected error on fn failure", seed, round, i)
					}
					stats.coalescedFnErrors++
				case 4:
					if wRes.err == nil {
						t.Fatalf("seed %d round %d waiter %d: expected error on complete failure", seed, round, i)
					}
					stats.coalescedCompleteErrors++
				case 5:
					if wRes.err == nil {
						t.Fatalf("seed %d round %d waiter %d: expected error on owner panic", seed, round, i)
					}
				default:
					if wRes.err != nil || !wRes.replayed || wRes.text != wantText {
						t.Fatalf("seed %d round %d waiter %d: got (%q, %v, %v), want (%q, true, nil)", seed, round, i, wRes.text, wRes.replayed, wRes.err, wantText)
					}
					stats.coalescedSuccesses++
				}
			}

			switch behavior {
			case 3, 4:
				if ownerRes.err == nil {
					t.Fatalf("seed %d round %d: expected owner error for behavior %d", seed, round, behavior)
				}
				model[id] = receiptModelEntry{key: key, legacyKey: legacyKey, status: "pending"}
			case 5:
				if !ownerRes.panicked {
					t.Fatalf("seed %d round %d: expected owner panic", seed, round)
				}
				stats.panicRecoveries++
				model[id] = receiptModelEntry{key: key, legacyKey: legacyKey, status: "pending"}
			default:
				if ownerRes.err != nil || ownerRes.replayed || ownerRes.text != wantText {
					t.Fatalf("seed %d round %d: owner got (%q, %v, %v), want (%q, false, nil)", seed, round, ownerRes.text, ownerRes.replayed, ownerRes.err, wantText)
				}
				model[id] = receiptModelEntry{key: key, legacyKey: legacyKey, status: "done", text: wantText}
			}

			store.mu.Lock()
			inFlightLeft := len(store.inFlight)
			store.mu.Unlock()
			if inFlightLeft != 0 {
				t.Fatalf("seed %d round %d: inFlight leaked %d entries", seed, round, inFlightLeft)
			}
			assertStoreMatchesModel(t, dir, store, model, executed)
		}
	}

	checks := []struct {
		name  string
		count int
	}{
		{"coalescedSuccesses", stats.coalescedSuccesses},
		{"coalescedFnErrors", stats.coalescedFnErrors},
		{"coalescedCompleteErrors", stats.coalescedCompleteErrors},
		{"coalescedMismatches", stats.coalescedMismatches},
		{"coalescedWaiterCancels", stats.coalescedWaiterCancels},
		{"distinctConcurrent", stats.distinctConcurrent},
		{"panicRecoveries", stats.panicRecoveries},
	}
	for _, c := range checks {
		if c.count == 0 {
			t.Fatalf("anti-vacuity failure: %s was never exercised (count=0)", c.name)
		}
	}
}
