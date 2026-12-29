package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestWriteStoreFSMSeededProperty verifies the two-phase write receipt state machine
// against an explicit reference model across deterministic seeded sequences of creates,
// preflight checks, replays, mismatches, disk persistence failures, legacy records,
// crash-restart reloads, and capacity exhaustion, with explicit anti-vacuity gates.
func TestWriteStoreFSMSeededProperty(t *testing.T) {
	type modelEntry struct {
		key    string
		legacy bool
		status string // "pending" or "done"
		text   string
	}
	type counters struct {
		success             int
		replayDone          int
		pendingBlocked      int
		mismatch            int
		preflightFail       int
		fnFail              int
		pendingPersistFail  int
		donePersistRollback int
		reloads             int
		legacyMatched       int
		capacityRejected    int
	}

	var c counters
	const seeds = 8
	const stepsPerSeed = 110

	for seed := range uint64(seeds) {
		rng := rand.New(rand.NewPCG(seed+1, (seed+1)^0x9e3779b97f4a7c15))
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d: openWriteStore: %v", seed, err)
		}
		model := map[string]modelEntry{}
		execCount := map[string]int{}
		knownIDs := make([]string, 0, 32)
		nextFresh := 0

		assertModelMatchesDisk := func(step int) {
			t.Helper()
			if err := os.Chmod(dir, 0o700); err != nil {
				t.Fatalf("seed %d step %d: restore chmod: %v", seed, step, err)
			}
			reloaded, err := openWriteStore(dir)
			if err != nil {
				t.Fatalf("seed %d step %d: reload failed: %v", seed, step, err)
			}
			if len(reloaded.entries) != len(model) {
				t.Fatalf("seed %d step %d: disk len=%d, model len=%d", seed, step, len(reloaded.entries), len(model))
			}
			if len(store.entries) != len(model) {
				t.Fatalf("seed %d step %d: mem len=%d, model len=%d", seed, step, len(store.entries), len(model))
			}
			for id, want := range model {
				memGot, ok := store.entries[id]
				if !ok || memGot.Status != want.status || memGot.Text != want.text {
					t.Fatalf("seed %d step %d: mem[%s]=%+v, want %+v", seed, step, id, memGot, want)
				}
				diskGot, ok := reloaded.entries[id]
				if !ok || diskGot.Status != want.status || diskGot.Text != want.text {
					t.Fatalf("seed %d step %d: disk[%s]=%+v, want %+v", seed, step, id, diskGot, want)
				}
			}
			store = reloaded
			c.reloads++
		}

		// Seed 0 explicitly injects a legacy raw-key receipt to test rolling-upgrade matching.
		if seed == 0 {
			legacyID := "legacy-0"
			legacyKey := `memos_toggle_pin:{"memo_id":"memo-1","pinned":true}`
			legacyMap := map[string]writeReceipt{
				legacyID: {Key: legacyKey, Status: "done", StartedAt: time.Now().UTC(), Text: "legacy-ok"},
			}
			raw, _ := json.Marshal(legacyMap)
			if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), raw, 0o600); err != nil {
				t.Fatal(err)
			}
			store, err = openWriteStore(dir)
			if err != nil {
				t.Fatalf("reload legacy store: %v", err)
			}
			model[legacyID] = modelEntry{key: legacyKey, legacy: true, status: "done", text: "legacy-ok"}
			knownIDs = append(knownIDs, legacyID)
		}

		for step := range stepsPerSeed {
			op := rng.IntN(100)
			// Periodically verify reload consistency.
			if op < 10 {
				assertModelMatchesDisk(step)
				continue
			}

			var id, key string
			useExisting := len(knownIDs) > 0 && op < 55
			if useExisting {
				id = knownIDs[rng.IntN(len(knownIDs))]
				if m, ok := model[id]; ok && rng.IntN(100) < 70 {
					key = m.key
				} else {
					key = fmt.Sprintf("alt-key-%d-%d", seed, step)
				}
			} else {
				id = fmt.Sprintf("req-%d-%d", seed, nextFresh)
				nextFresh++
				key = fmt.Sprintf("key-%d-%d-%s", seed, step, strings.Repeat("x", rng.IntN(64)))
				knownIDs = append(knownIDs, id)
			}

			// Decide fault injection for fresh writes only.
			wantPreflight := rng.IntN(2) == 0
			failPreflight := wantPreflight && rng.IntN(4) == 0
			failPendingPersist := !failPreflight && rng.IntN(12) == 0
			failFn := !failPreflight && !failPendingPersist && rng.IntN(4) == 0
			failDonePersist := !failPreflight && !failPendingPersist && !failFn && rng.IntN(5) == 0

			existing, hasExisting := model[id]
			shouldInjectPendingPersist := !hasExisting && failPendingPersist && len(model) < maxReceipts
			if shouldInjectPendingPersist {
				if err := os.Chmod(dir, 0o500); err != nil {
					t.Fatal(err)
				}
			}

			var preflight func() error
			if wantPreflight {
				preflight = func() error {
					if failPreflight {
						return errors.New("preflight rejected")
					}
					return nil
				}
			}

			beforeExec := execCount[id]
			wantText := fmt.Sprintf("ok-%s", id)
			fn := func() (string, error) {
				execCount[id]++
				if failFn {
					return "", errors.New("upstream failed")
				}
				if failDonePersist {
					if err := os.Chmod(dir, 0o500); err != nil {
						t.Errorf("chmod 0500 for done persist fail: %v", err)
					}
				}
				return wantText, nil
			}

			gotText, replayed, cerr := store.commit(t.Context(), id, key, preflight, fn)
			if shouldInjectPendingPersist || failDonePersist {
				_ = os.Chmod(dir, 0o700)
			}

			// Validate against reference model.
			switch {
			case hasExisting && existing.key != key:
				if cerr == nil {
					t.Fatalf("seed %d step %d: mismatch for %s succeeded", seed, step, id)
				}
				if execCount[id] != beforeExec {
					t.Fatalf("seed %d step %d: mismatch executed fn", seed, step)
				}
				c.mismatch++
			case hasExisting && existing.status == "done":
				if cerr != nil || !replayed || gotText != existing.text {
					t.Fatalf("seed %d step %d: replay done got (%q,%v,%v), want (%q,true,nil)", seed, step, gotText, replayed, cerr, existing.text)
				}
				if execCount[id] != beforeExec {
					t.Fatalf("seed %d step %d: replay done re-executed fn", seed, step)
				}
				c.replayDone++
				if existing.legacy {
					c.legacyMatched++
				}
			case hasExisting && existing.status == "pending":
				if cerr == nil || !strings.Contains(cerr.Error(), "unknown") {
					t.Fatalf("seed %d step %d: retry pending got err=%v, want unknown", seed, step, cerr)
				}
				if execCount[id] != beforeExec {
					t.Fatalf("seed %d step %d: retry pending re-executed fn", seed, step)
				}
				c.pendingBlocked++
			case len(model) >= maxReceipts:
				if cerr == nil || !strings.Contains(cerr.Error(), "full") {
					t.Fatalf("seed %d step %d: full store got err=%v, want full", seed, step, cerr)
				}
				if execCount[id] != beforeExec {
					t.Fatalf("seed %d step %d: full store executed fn", seed, step)
				}
				c.capacityRejected++
			case failPreflight:
				if cerr == nil {
					t.Fatalf("seed %d step %d: preflight failure succeeded", seed, step)
				}
				if execCount[id] != beforeExec {
					t.Fatalf("seed %d step %d: preflight failure ran fn", seed, step)
				}
				c.preflightFail++
			case shouldInjectPendingPersist:
				if cerr == nil {
					t.Fatalf("seed %d step %d: pending persist failure succeeded", seed, step)
				}
				if execCount[id] != beforeExec {
					t.Fatalf("seed %d step %d: pending persist failure ran fn", seed, step)
				}
				c.pendingPersistFail++
			case failFn:
				if cerr == nil || !strings.Contains(cerr.Error(), "unknown") {
					t.Fatalf("seed %d step %d: fn failure got err=%v, want unknown", seed, step, cerr)
				}
				if execCount[id] != beforeExec+1 {
					t.Fatalf("seed %d step %d: fn failure execCount=%d, want %d", seed, step, execCount[id], beforeExec+1)
				}
				model[id] = modelEntry{key: key, status: "pending"}
				c.fnFail++
			case failDonePersist:
				if cerr == nil || !strings.Contains(cerr.Error(), "may have completed") {
					t.Fatalf("seed %d step %d: done persist failure got err=%v", seed, step, cerr)
				}
				if execCount[id] != beforeExec+1 {
					t.Fatalf("seed %d step %d: done persist failure execCount=%d, want %d", seed, step, execCount[id], beforeExec+1)
				}
				model[id] = modelEntry{key: key, status: "pending"}
				c.donePersistRollback++
			default:
				if cerr != nil || replayed || gotText != wantText {
					t.Fatalf("seed %d step %d: fresh write got (%q,%v,%v), want (%q,false,nil)", seed, step, gotText, replayed, cerr, wantText)
				}
				if execCount[id] != beforeExec+1 {
					t.Fatalf("seed %d step %d: fresh write execCount=%d, want %d", seed, step, execCount[id], beforeExec+1)
				}
				model[id] = modelEntry{key: key, status: "done", text: wantText}
				c.success++
			}
			if execCount[id] > 1 {
				t.Fatalf("seed %d step %d: at-most-once violated for %s (execCount=%d)", seed, step, id, execCount[id])
			}
		}
		assertModelMatchesDisk(stepsPerSeed)
	}

	// Dedicated capacity saturation verification so capacityRejected is strictly exercised.
	capDir := t.TempDir()
	capStore, err := openWriteStore(capDir)
	if err != nil {
		t.Fatal(err)
	}
	for i := range maxReceipts {
		if _, _, err := capStore.commit(t.Context(), fmt.Sprintf("cap-%03d", i), "k", nil, func() (string, error) {
			return "ok", nil
		}); err != nil {
			t.Fatalf("fill %d: %v", i, err)
		}
	}
	if _, _, err := capStore.commit(t.Context(), "cap-overflow", "k", nil, func() (string, error) {
		t.Error("overflow executed fn")
		return "bad", nil
	}); err == nil || !strings.Contains(err.Error(), "full") {
		t.Fatalf("expected capacity error, got %v", err)
	}
	c.capacityRejected++

	// Anti-vacuity gates: every FSM transition class must have fired.
	if c.success < 50 || c.replayDone < 20 || c.pendingBlocked < 10 || c.mismatch < 20 ||
		c.preflightFail < 10 || c.fnFail < 10 || c.pendingPersistFail < 5 ||
		c.donePersistRollback < 5 || c.reloads < 20 || c.legacyMatched < 1 || c.capacityRejected < 1 {
		t.Fatalf("anti-vacuity gate failed; counters=%+v", c)
	}
}

// TestWriteStoreConcurrentSingleFlightProperty exercises concurrent writers, duplicate waiters,
// key mismatches, waiter cancellations, distinct-ID concurrency, and leader panics across
// deterministic seeds with zero fixed sleep delays and strict anti-vacuity assertions.
func TestWriteStoreConcurrentSingleFlightProperty(t *testing.T) {
	var (
		singleFlightJoined atomic.Int64
		distinctConcurrent atomic.Int64
		mismatchFastFailed atomic.Int64
		waiterCanceled     atomic.Int64
		leaderPanics       atomic.Int64
	)

	for seed := range uint64(6) {
		rng := rand.New(rand.NewPCG(seed+100, (seed+100)^0x517cc1b727220a95))
		store := newWriteStore("")

		for round := range 12 {
			idA := fmt.Sprintf("sf-%d-%d-A", seed, round)
			idB := fmt.Sprintf("sf-%d-%d-B", seed, round)
			keyA := fmt.Sprintf("keyA-%d-%d", seed, round)
			keyB := fmt.Sprintf("keyB-%d-%d", seed, round)

			enteredA := make(chan struct{})
			releaseA := make(chan struct{})
			var execA, execB atomic.Int32

			shouldPanic := round%4 == 3
			shouldFail := round%4 == 2
			usePreflight := rng.IntN(2) == 0

			var preA func() error
			if usePreflight {
				preA = func() error { return nil }
			}

			type outcome struct {
				text     string
				replayed bool
				err      error
				panicked bool
			}
			leaderCh := make(chan outcome, 1)
			go func() {
				var out outcome
				defer func() {
					if r := recover(); r != nil {
						out.panicked = true
					}
					leaderCh <- out
				}()
				out.text, out.replayed, out.err = store.commit(t.Context(), idA, keyA, preA, func() (string, error) {
					execA.Add(1)
					close(enteredA)
					<-releaseA
					if shouldPanic {
						panic("injected-panic")
					}
					if shouldFail {
						return "", errors.New("injected-error")
					}
					return "result-" + idA, nil
				})
			}()

			<-enteredA

			// Distinct request ID B must complete while A is still gated in fn.
			_, _, errB := store.commit(t.Context(), idB, keyB, nil, func() (string, error) {
				execB.Add(1)
				return "result-" + idB, nil
			})
			if errB != nil || execB.Load() != 1 {
				close(releaseA)
				t.Fatalf("seed %d round %d: distinct ID B failed: err=%v execB=%d", seed, round, errB, execB.Load())
			}
			distinctConcurrent.Add(1)

			// Mismatched key for in-flight ID A must fail immediately without waiting for releaseA.
			if _, _, merr := store.commit(t.Context(), idA, keyA+"-different", nil, func() (string, error) {
				execA.Add(1)
				return "bad", nil
			}); merr == nil {
				close(releaseA)
				t.Fatalf("seed %d round %d: mismatched in-flight key succeeded", seed, round)
			}
			mismatchFastFailed.Add(1)

			// Canceled waiter must exit promptly without blocking or aborting leader.
			wctx, cancel := context.WithCancel(t.Context())
			cancel()
			if _, _, cerr := store.commit(wctx, idA, keyA, preA, func() (string, error) {
				execA.Add(1)
				return "bad", nil
			}); !errors.Is(cerr, context.Canceled) {
				close(releaseA)
				t.Fatalf("seed %d round %d: canceled waiter got %v, want context.Canceled", seed, round, cerr)
			}
			waiterCanceled.Add(1)

			// Spawn 3 matching waiters that must share leader A's exact outcome.
			waiterCount := 3
			waiterChs := make([]chan outcome, waiterCount)
			var waitersStarted sync.WaitGroup
			waitersStarted.Add(waiterCount)
			for w := range waiterCount {
				ch := make(chan outcome, 1)
				waiterChs[w] = ch
				go func() {
					waitersStarted.Done()
					txt, rep, err := store.commit(t.Context(), idA, keyA, preA, func() (string, error) {
						execA.Add(1)
						return "duplicate-exec", nil
					})
					ch <- outcome{text: txt, replayed: rep, err: err}
				}()
			}
			waitersStarted.Wait()
			close(releaseA)

			lead := <-leaderCh
			if shouldPanic {
				if !lead.panicked {
					t.Fatalf("seed %d round %d: expected leader panic", seed, round)
				}
				leaderPanics.Add(1)
			}
			for w, ch := range waiterChs {
				got := <-ch
				singleFlightJoined.Add(1)
				switch {
				case shouldPanic || shouldFail:
					if got.err == nil {
						t.Fatalf("seed %d round %d waiter %d: expected error, got text=%q", seed, round, w, got.text)
					}
				default:
					if got.err != nil || got.text != lead.text || !got.replayed {
						t.Fatalf("seed %d round %d waiter %d: got (%q,%v,%v), want (%q,true,nil)", seed, round, w, got.text, got.replayed, got.err, lead.text)
					}
				}
			}
			if execA.Load() != 1 {
				t.Fatalf("seed %d round %d: at-most-once violated for %s: execA=%d", seed, round, idA, execA.Load())
			}
		}

		store.mu.Lock()
		leaked := len(store.inflight)
		store.mu.Unlock()
		if leaked != 0 {
			t.Fatalf("seed %d: leaked %d inflight entries", seed, leaked)
		}
	}

	if singleFlightJoined.Load() < 100 || distinctConcurrent.Load() < 50 ||
		mismatchFastFailed.Load() < 50 || waiterCanceled.Load() < 50 || leaderPanics.Load() < 10 {
		t.Fatalf("anti-vacuity gate failed: joined=%d distinct=%d mismatch=%d canceled=%d panics=%d",
			singleFlightJoined.Load(), distinctConcurrent.Load(), mismatchFastFailed.Load(),
			waiterCanceled.Load(), leaderPanics.Load())
	}
}

// TestUIStateMachineAndViewBoundsSeededProperty runs deterministic seeded sequences of UI
// render and action requests across locales, UI versions, untrusted BiDi/control-char memos,
// foreign memos, and pagination states, asserting wire.CheckView and security invariants on every step.
func TestUIStateMachineAndViewBoundsSeededProperty(t *testing.T) {
	var (
		viewsChecked    int
		detailChecked   int
		moreChecked     int
		editorChecked   int
		confirmChecked  int
		bidiSanitized   int
		foreignFiltered int
	)

	localesList := []string{"en", "ja", "zh-Hans", "fr-FR"}
	versions := []int{1, 3, 6}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+testToken {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/api/memos":
			if r.Method == http.MethodPost {
				w.WriteHeader(http.StatusCreated)
				_ = json.NewEncoder(w).Encode(memo{
					Name:    "memos/created-\u202e1",
					Creator: "users/reader",
					Content: "saved",
				})
				return
			}
			tok := r.URL.Query().Get("pageToken")
			next := "tok-2"
			if tok == "tok-2" {
				next = ""
			}
			_ = json.NewEncoder(w).Encode(memoPage{
				Memos: []memo{
					{Name: "memos/m1", Creator: "users/reader", Snippet: "   ", Content: "Fallback\u202e title\nbody", UpdateTime: "2026-12-27\n10:00Z"},
					{Name: "memos/m2", Creator: "users/reader", Snippet: "Normal \u2066note\u2069", Content: "Body", Pinned: true, UpdateTime: "2026-12-27T11:00Z"},
					{Name: "memos/foreign", Creator: "users/other", Snippet: "FOREIGN_LEAK_SENTINEL", Content: "FOREIGN_LEAK_SENTINEL"},
				},
				NextPageToken: next,
			})
		case "/api/memos/m1", "/api/memos/m2":
			if r.Method == http.MethodPatch {
				_ = json.NewEncoder(w).Encode(memo{Name: "memos/m1", Creator: "users/reader", Content: "updated"})
				return
			}
			_ = json.NewEncoder(w).Encode(memo{
				Name:       "memos/" + strings.TrimPrefix(r.URL.Path, "/api/memos/"),
				Creator:    "users/reader",
				Snippet:    "Detail \u202e title\nsecond line",
				Content:    "Line 1\u202e\nLine 2\u2028Line 3",
				UpdateTime: "2026-12-27T10:00Z\u202e",
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	assertCleanView := func(t *testing.T, v *wire.View) {
		t.Helper()
		if v == nil {
			t.Fatal("nil view")
		}
		if err := wire.CheckView(v); err != nil {
			t.Fatalf("wire.CheckView failed: %v", err)
		}
		if len(v.State) > wire.StateMost {
			t.Fatalf("view state len=%d > StateMost=%d", len(v.State), wire.StateMost)
		}
		raw, _ := json.Marshal(v)
		s := string(raw)
		if strings.Contains(s, "FOREIGN_LEAK_SENTINEL") {
			t.Fatalf("view leaked foreign memo: %s", s)
		}
		foreignFiltered++
		for _, r := range s {
			if isBiDiControl(r) {
				t.Fatalf("view retained BiDi control %U in %s", r, s)
			}
		}
		bidiSanitized++
		viewsChecked++
	}

	a := &app{client: newClient(srv.URL, testToken), username: "reader", creator: "users/reader", receipts: newWriteStore("")}
	rng := rand.New(rand.NewPCG(42, 4242))

	for i := range 60 {
		loc := localesList[rng.IntN(len(localesList))]
		ver := versions[rng.IntN(len(versions))]
		req := &ext.UIRequest{UIParams: wire.UIParams{Locale: loc, UIVersion: ver}}

		// Render root list.
		v, err := a.render(t.Context(), req)
		if err != nil {
			t.Fatalf("iter %d render: %v", i, err)
		}
		assertCleanView(t, v)

		switch i % 5 {
		case 0: // Load more pagination.
			if notesSection(v).More != nil {
				res, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
					Locale: loc, UIVersion: ver, Action: "more", State: v.State, Values: notesSection(v).More.Action.Values,
				}})
				if err != nil {
					t.Fatalf("iter %d more: %v", i, err)
				}
				assertCleanView(t, res.View)
				moreChecked++
			}
		case 1: // Detail -> Pin.
			det, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: loc, UIVersion: ver, Action: "detail", State: v.State, Values: map[string]string{"id": "m1"},
			}})
			if err != nil {
				t.Fatalf("iter %d detail: %v", i, err)
			}
			assertCleanView(t, det.View)
			detailChecked++

			pinRes, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: loc, UIVersion: ver, Action: "pin", State: det.View.State, Values: map[string]string{"pinned": "true"},
			}})
			if err != nil || !pinRes.Pop || len([]rune(pinRes.Toast)) > 500 {
				t.Fatalf("iter %d pin: res=%+v err=%v", i, pinRes, err)
			}
			confirmChecked++
		case 2: // Create -> Review -> Confirm.
			cr, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: loc, UIVersion: ver, Action: "create", State: v.State,
			}})
			if err != nil {
				t.Fatalf("iter %d create: %v", i, err)
			}
			assertCleanView(t, cr.View)
			rev, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: loc, UIVersion: ver, Action: "review-create", State: cr.View.State,
				Values: map[string]string{"content": fmt.Sprintf("Note %d", i)},
			}})
			if err != nil {
				t.Fatalf("iter %d review-create: %v", i, err)
			}
			assertCleanView(t, rev.View)
			editorChecked++

			conf, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: loc, UIVersion: ver, Action: "confirm-create", State: rev.View.State,
			}})
			if err != nil || !conf.Pop {
				t.Fatalf("iter %d confirm-create: res=%+v err=%v", i, conf, err)
			}
			for _, r := range conf.Toast {
				if isBiDiControl(r) {
					t.Fatalf("confirm-create toast retained BiDi control %U: %q", r, conf.Toast)
				}
			}
			confirmChecked++
		case 3: // Search with control/BiDi characters must stay valid and never poison status.
			sr, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: loc, UIVersion: ver, Action: "search", State: v.State,
				Values: map[string]string{"q": "hello\x00\u202eworld\n"},
			}})
			if err != nil {
				t.Fatalf("iter %d search: %v", i, err)
			}
			assertCleanView(t, sr.View)
		case 4: // Edit -> Review -> Back -> Edit.
			edState := ext.EncodeState(pageState{Mode: "edit", MemoID: "m1", DraftID: fmt.Sprintf("ed-%d", i), Content: "Initial"})
			rev, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: loc, UIVersion: ver, Action: "review-edit", State: edState,
				Values: map[string]string{"content": fmt.Sprintf("Edited %d", i)},
			}})
			if err != nil {
				t.Fatalf("iter %d review-edit: %v", i, err)
			}
			assertCleanView(t, rev.View)
			backEd, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: loc, UIVersion: ver, Action: "edit", State: rev.View.State,
			}})
			if err != nil {
				t.Fatalf("iter %d back edit: %v", i, err)
			}
			assertCleanView(t, backEd.View)
			editorChecked++
		}
	}

	if viewsChecked < 100 || detailChecked < 10 || moreChecked < 10 || editorChecked < 20 ||
		confirmChecked < 20 || foreignFiltered < 100 || bidiSanitized < 100 {
		t.Fatalf("UI property anti-vacuity gate failed: views=%d detail=%d more=%d editor=%d confirm=%d",
			viewsChecked, detailChecked, moreChecked, editorChecked, confirmChecked)
	}
}
