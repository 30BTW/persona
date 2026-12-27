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
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type receiptModelEntry struct {
	key    string
	status string
	text   string
}

type storePropertyCoverage struct {
	commitOK             int
	replayDone           int
	conflict             int
	fnFail               int
	pendingRetryRejected int
	reserveWriteFail     int
	completeWriteFail    int
	preflightReject      int
	preCanceledReject    int
	restarts             int
	inflightCoalesceOK   int
	inflightCoalesceFail int
	inflightPanicWake    int
	inflightWaiterCancel int
	inflightConflict     int
	distinctConcurrent   int
	capacityRejected     int
	capacityReplayOK     int
}

// TestWriteStoreStateMachineProperty runs a bounded seeded property test comparing
// the two-phase receipt store (with per-request_id in-flight singleflight coalescing,
// waiter cancellation, panic wakeups, disk-failure rollbacks, and restart persistence)
// against an explicit reference model, with anti-vacuity coverage assertions.
func TestWriteStoreStateMachineProperty(t *testing.T) {
	var cov storePropertyCoverage
	const (
		numSeeds     = 16
		stepsPerSeed = 60
		idPoolSize   = 12
	)

	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*0x9e3779b97f4a7c15+1))
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d: openWriteStore: %v", seed, err)
		}
		model := map[string]receiptModelEntry{}
		var execCounter atomic.Int64

		assertModelMatches := func(step int) {
			t.Helper()
			store.mu.Lock()
			if len(store.inFlight) != 0 {
				store.mu.Unlock()
				t.Fatalf("seed %d step %d: leaked %d in-flight entries", seed, step, len(store.inFlight))
			}
			gotMem := make(map[string]writeReceipt, len(store.entries))
			for k, v := range store.entries {
				gotMem[k] = v
			}
			store.mu.Unlock()

			if len(gotMem) != len(model) {
				t.Fatalf("seed %d step %d: memory len=%d, model len=%d", seed, step, len(gotMem), len(model))
			}
			for id, want := range model {
				got, ok := gotMem[id]
				if !ok {
					t.Fatalf("seed %d step %d: missing id %q in memory", seed, step, id)
				}
				if got.Key != want.key || got.Status != want.status || got.Text != want.text {
					t.Fatalf("seed %d step %d: id %q mem=%+v, want=%+v", seed, step, id, got, want)
				}
			}
			if _, err := os.Stat(store.path); err == nil {
				reloaded, err := openWriteStore(dir)
				if err != nil {
					t.Fatalf("seed %d step %d: disk store invalid: %v", seed, step, err)
				}
				if len(reloaded.entries) != len(model) {
					t.Fatalf("seed %d step %d: disk len=%d, model len=%d", seed, step, len(reloaded.entries), len(model))
				}
				for id, want := range model {
					got, ok := reloaded.entries[id]
					if !ok || got.Key != want.key || got.Status != want.status || got.Text != want.text {
						t.Fatalf("seed %d step %d: disk mismatch for %q: got=%+v want=%+v", seed, step, id, got, want)
					}
				}
			}
		}

		for step := 0; step < stepsPerSeed; step++ {
			id := fmt.Sprintf("req-%d", rng.IntN(idPoolSize))
			key := fmt.Sprintf("gitea_approve:{\"n\":%d}", rng.IntN(3))
			op := rng.IntN(11)

			switch op {
			case 0, 1: // Standard commit (success or replay/conflict/pending)
				want, exists := model[id]
				beforeExec := execCounter.Load()
				wantText := fmt.Sprintf("Approved PR #%d-%d", seed, step)
				text, replayed, err := store.commitWithPreflight(t.Context(), id, key, nil, func() (string, error) {
					execCounter.Add(1)
					return wantText, nil
				})
				switch {
				case !exists:
					if err != nil || replayed || text != wantText || execCounter.Load() != beforeExec+1 {
						t.Fatalf("seed %d step %d: fresh commit failed: text=%q replayed=%v err=%v", seed, step, text, replayed, err)
					}
					model[id] = receiptModelEntry{key: key, status: "done", text: wantText}
					cov.commitOK++
				case want.key != key:
					if err == nil || execCounter.Load() != beforeExec {
						t.Fatalf("seed %d step %d: conflict not rejected", seed, step)
					}
					cov.conflict++
				case want.status == "done":
					if err != nil || !replayed || text != want.text || execCounter.Load() != beforeExec {
						t.Fatalf("seed %d step %d: replay failed: text=%q want=%q replayed=%v err=%v", seed, step, text, want.text, replayed, err)
					}
					cov.replayDone++
				case want.status == "pending":
					if err == nil || execCounter.Load() != beforeExec {
						t.Fatalf("seed %d step %d: pending retry must fail without executing fn", seed, step)
					}
					cov.pendingRetryRejected++
				}

			case 2: // Upstream fn fails -> leaves pending
				if _, exists := model[id]; exists {
					continue
				}
				_, _, err := store.commitWithPreflight(t.Context(), id, key, nil, func() (string, error) {
					execCounter.Add(1)
					return "", errors.New("upstream 503")
				})
				if err == nil {
					t.Fatalf("seed %d step %d: expected fn failure error", seed, step)
				}
				model[id] = receiptModelEntry{key: key, status: "pending"}
				cov.fnFail++

			case 3: // Phase-1 reserve write fails -> must roll back completely
				if _, exists := model[id]; exists {
					continue
				}
				store.mu.Lock()
				store.writeFn = func(string, []byte) error { return errors.New("disk full on reserve") }
				store.mu.Unlock()
				beforeExec := execCounter.Load()
				_, _, err := store.commitWithPreflight(t.Context(), id, key, nil, func() (string, error) {
					execCounter.Add(1)
					return "should not run", nil
				})
				store.mu.Lock()
				store.writeFn = nil
				store.mu.Unlock()
				if err == nil || execCounter.Load() != beforeExec {
					t.Fatalf("seed %d step %d: reserve write failure must reject before fn", seed, step)
				}
				cov.reserveWriteFail++

			case 4: // Phase-2 complete write fails -> must roll back memory to pending
				if _, exists := model[id]; exists {
					continue
				}
				var writes int
				store.mu.Lock()
				store.writeFn = func(p string, data []byte) error {
					writes++
					if writes == 1 {
						return os.WriteFile(p, data, 0o600)
					}
					return errors.New("disk full on complete")
				}
				store.mu.Unlock()
				_, _, err := store.commitWithPreflight(t.Context(), id, key, nil, func() (string, error) {
					execCounter.Add(1)
					return "Approved", nil
				})
				store.mu.Lock()
				store.writeFn = nil
				store.mu.Unlock()
				if err == nil {
					t.Fatalf("seed %d step %d: complete write failure must return error", seed, step)
				}
				model[id] = receiptModelEntry{key: key, status: "pending"}
				cov.completeWriteFail++

			case 5: // Preflight failure or pre-canceled ctx -> must not allocate receipt
				if _, exists := model[id]; exists {
					continue
				}
				if step%2 == 0 {
					_, _, err := store.commitWithPreflight(t.Context(), id, key, func() error {
						return errToken
					}, func() (string, error) {
						t.Fatal("fn ran despite preflight error")
						return "", nil
					})
					if !errors.Is(err, errToken) {
						t.Fatalf("seed %d step %d: expected errToken from preflight, got %v", seed, step, err)
					}
					cov.preflightReject++
				} else {
					cctx, cancel := context.WithCancel(t.Context())
					cancel()
					_, _, err := store.commitWithPreflight(cctx, id, key, nil, func() (string, error) {
						t.Fatal("fn ran despite canceled ctx")
						return "", nil
					})
					if !errors.Is(err, context.Canceled) {
						t.Fatalf("seed %d step %d: expected context.Canceled, got %v", seed, step, err)
					}
					cov.preCanceledReject++
				}

			case 6: // Restart from disk
				reopened, err := openWriteStore(dir)
				if err != nil {
					t.Fatalf("seed %d step %d: restart openWriteStore failed: %v", seed, step, err)
				}
				store = reopened
				cov.restarts++

			case 7, 8, 9, 10: // Concurrent singleflight coalescing, waiter cancel, conflict, distinct ID, panic
				if _, exists := model[id]; exists {
					continue
				}
				entered := make(chan struct{})
				release := make(chan struct{})
				waitSignal := make(chan struct{}, 8)
				store.mu.Lock()
				store.onWait = func() { waitSignal <- struct{}{} }
				store.mu.Unlock()

				mode := op - 7 // 0=ok, 1=fail, 2=panic, 3=ok+distinct concurrent
				wantText := fmt.Sprintf("Coalesced #%d-%d", seed, step)
				var fnRuns atomic.Int32

				type resTuple struct {
					text     string
					replayed bool
					err      error
					panicked bool
				}
				leaderCh := make(chan resTuple, 1)
				waiterCh := make(chan resTuple, 1)
				cancelWaiterCh := make(chan resTuple, 1)

				go func() {
					defer func() {
						if r := recover(); r != nil {
							leaderCh <- resTuple{panicked: true}
						}
					}()
					txt, rep, err := store.commitWithPreflight(t.Context(), id, key, nil, func() (string, error) {
						fnRuns.Add(1)
						close(entered)
						<-release
						switch mode {
						case 1:
							return "", errors.New("leader network fail")
						case 2:
							panic("leader crash")
						default:
							return wantText, nil
						}
					})
					leaderCh <- resTuple{text: txt, replayed: rep, err: err}
				}()
				<-entered

				// Start same-ID waiter.
				go func() {
					txt, rep, err := store.commitWithPreflight(t.Context(), id, key, nil, func() (string, error) {
						fnRuns.Add(1)
						return "wrong", nil
					})
					waiterCh <- resTuple{text: txt, replayed: rep, err: err}
				}()
				<-waitSignal

				// Start same-ID waiter that cancels before leader finishes.
				wctx, wcancel := context.WithCancel(t.Context())
				go func() {
					txt, rep, err := store.commitWithPreflight(wctx, id, key, nil, func() (string, error) {
						fnRuns.Add(1)
						return "wrong", nil
					})
					cancelWaiterCh <- resTuple{text: txt, replayed: rep, err: err}
				}()
				<-waitSignal
				wcancel()
				cw := <-cancelWaiterCh
				if !errors.Is(cw.err, context.Canceled) {
					close(release)
					t.Fatalf("seed %d step %d: waiter cancel got %v", seed, step, cw.err)
				}
				cov.inflightWaiterCancel++

				// Same-ID conflicting params must reject immediately.
				if _, _, err := store.commitWithPreflight(t.Context(), id, key+":different", nil, func() (string, error) {
					fnRuns.Add(1)
					return "wrong", nil
				}); err == nil {
					close(release)
					t.Fatalf("seed %d step %d: in-flight conflict accepted", seed, step)
				}
				cov.inflightConflict++

				// Distinct request ID must complete while leader is still blocked.
				if mode == 3 {
					otherID := fmt.Sprintf("distinct-%d-%d", seed, step)
					otherKey := "gitea_comment:distinct"
					otherText := "Distinct OK"
					ot, or, oe := store.commitWithPreflight(t.Context(), otherID, otherKey, nil, func() (string, error) {
						return otherText, nil
					})
					if oe != nil || or || ot != otherText {
						close(release)
						t.Fatalf("seed %d step %d: distinct concurrent write failed: %q %v %v", seed, step, ot, or, oe)
					}
					model[otherID] = receiptModelEntry{key: otherKey, status: "done", text: otherText}
					cov.distinctConcurrent++
				}

				close(release)
				lRes := <-leaderCh
				wRes := <-waiterCh
				store.mu.Lock()
				store.onWait = nil
				store.mu.Unlock()

				if fnRuns.Load() != 1 {
					t.Fatalf("seed %d step %d: singleflight executed fn %d times, want 1", seed, step, fnRuns.Load())
				}
				switch mode {
				case 0, 3:
					if lRes.err != nil || wRes.err != nil || lRes.text != wantText || wRes.text != wantText || !wRes.replayed {
						t.Fatalf("seed %d step %d: coalesce ok mismatch: leader=%+v waiter=%+v", seed, step, lRes, wRes)
					}
					model[id] = receiptModelEntry{key: key, status: "done", text: wantText}
					cov.inflightCoalesceOK++
				case 1:
					if lRes.err == nil || wRes.err == nil {
						t.Fatalf("seed %d step %d: coalesce fail mismatch: leader=%+v waiter=%+v", seed, step, lRes, wRes)
					}
					model[id] = receiptModelEntry{key: key, status: "pending"}
					cov.inflightCoalesceFail++
				case 2:
					if !lRes.panicked || wRes.err == nil {
						t.Fatalf("seed %d step %d: panic wake mismatch: leader=%+v waiter=%+v", seed, step, lRes, wRes)
					}
					model[id] = receiptModelEntry{key: key, status: "pending"}
					cov.inflightPanicWake++
				}
			}
			assertModelMatches(step)
		}
	}

	// Dedicated capacity boundary verification: 256 succeeds, 257 fails, existing done still replays.
	capStore, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for i := range maxReceiptEntries {
		id := fmt.Sprintf("cap-%03d", i)
		if _, err := capStore.commit(id, "gitea_approve:"+id, func() (string, error) { return "ok-" + id, nil }); err != nil {
			t.Fatalf("capacity fill %d failed: %v", i, err)
		}
	}
	if _, err := capStore.commit("cap-overflow", "gitea_approve:overflow", func() (string, error) {
		t.Fatal("overflow entry executed fn")
		return "", nil
	}); err == nil {
		t.Fatal("257th receipt was accepted")
	}
	cov.capacityRejected++
	if text, err := capStore.commit("cap-000", "gitea_approve:cap-000", func() (string, error) {
		t.Fatal("replay at full capacity executed fn")
		return "", nil
	}); err != nil || text != "ok-cap-000" {
		t.Fatalf("replay at full capacity failed: %q %v", text, err)
	}
	cov.capacityReplayOK++

	// Anti-vacuity assertions: every modeled transition and hazard path must actually fire.
	checks := []struct {
		name  string
		count int
		min   int
	}{
		{"commitOK", cov.commitOK, 10},
		{"replayDone", cov.replayDone, 5},
		{"conflict", cov.conflict, 5},
		{"fnFail", cov.fnFail, 5},
		{"pendingRetryRejected", cov.pendingRetryRejected, 5},
		{"reserveWriteFail", cov.reserveWriteFail, 5},
		{"completeWriteFail", cov.completeWriteFail, 5},
		{"preflightReject", cov.preflightReject, 5},
		{"preCanceledReject", cov.preCanceledReject, 5},
		{"restarts", cov.restarts, 5},
		{"inflightCoalesceOK", cov.inflightCoalesceOK, 5},
		{"inflightCoalesceFail", cov.inflightCoalesceFail, 5},
		{"inflightPanicWake", cov.inflightPanicWake, 5},
		{"inflightWaiterCancel", cov.inflightWaiterCancel, 15},
		{"inflightConflict", cov.inflightConflict, 15},
		{"distinctConcurrent", cov.distinctConcurrent, 5},
		{"capacityRejected", cov.capacityRejected, 1},
		{"capacityReplayOK", cov.capacityReplayOK, 1},
	}
	for _, c := range checks {
		if c.count < c.min {
			t.Fatalf("anti-vacuity failure: %s hit %d times, want >= %d", c.name, c.count, c.min)
		}
	}
}

// TestUIStateMachineProperty exercises randomized UI state transitions across locales,
// malformed inputs, adversarial PR payloads, and persisted writes, asserting wire.CheckView
// compliance, state size bounds, draft isolation, and store reopenability on every step.
func TestUIStateMachineProperty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/pulls"):
			page, _ := strconv.Atoi(r.URL.Query().Get("page"))
			out := make([]pullRequest, 0, 50)
			for i := 1; i <= 50; i++ {
				num := int64((page-1)*50 + i)
				pr := pullRequest{
					ID:      num,
					Number:  num,
					Title:   fmt.Sprintf("PR %d \u202e %s", num, strings.Repeat("x", (i%5)*400)),
					State:   "open",
					HTMLURL: "HTTPS://gitea.example.com/reading/notes/pulls/" + strconv.FormatInt(num, 10),
					User:    user{Login: "dev\u202e", FullName: "Dev\nUser"},
				}
				pr.Head.Ref = "feat/\x1b[31mbranch"
				pr.Base.Ref = "main"
				out = append(out, pr)
			}
			_ = json.NewEncoder(w).Encode(out)
		case strings.Contains(r.URL.Path, "/pulls/") && strings.HasSuffix(r.URL.Path, "/reviews"):
			_ = json.NewEncoder(w).Encode(map[string]string{"state": "APPROVED"})
		case strings.Contains(r.URL.Path, "/pulls/"):
			pr := samplePR()
			pr.Title = "Title \u202e\n" + strings.Repeat("T", 2100)
			pr.Body = strings.Repeat("line\u202e\n", 300)
			pr.HTMLURL = "HTTPS://gitea.example.com/reading/notes/pulls/42"
			_ = json.NewEncoder(w).Encode(pr)
		case strings.HasSuffix(r.URL.Path, "/comments"):
			if r.Method == http.MethodPost {
				_ = json.NewEncoder(w).Encode(comment{ID: 9, Body: "ok"})
				return
			}
			comments := make([]comment, 0, 120)
			for i := range 120 {
				comments = append(comments, comment{
					ID:   int64(i + 1),
					Body: fmt.Sprintf("c%d \u202e text", i),
					User: user{Login: "u", FullName: "Reviewer"},
				})
			}
			_ = json.NewEncoder(w).Encode(comments)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	localesList := []string{"en", "ja", "zh-Hans"}
	var (
		listViews, detailViews, commentViews, reviewViews int
		approvesOK, commentsOK, rejectedActions           int
	)

	for seed := uint64(1); seed <= 8; seed++ {
		rng := rand.New(rand.NewPCG(seed+100, seed*7919+3))
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		a := &app{client: newClient(srv.URL, testToken), receipts: store}
		curState := ""

		checkViewAndState := func(step int, v *wire.View) {
			t.Helper()
			if v == nil {
				return
			}
			if err := wire.CheckView(v); err != nil {
				t.Fatalf("seed %d step %d: CheckView failed: %v", seed, step, err)
			}
			if len(v.State) > wire.StateMost {
				t.Fatalf("seed %d step %d: state len %d > %d", seed, step, len(v.State), wire.StateMost)
			}
			if v.State != "" {
				var st pageState
				if err := json.Unmarshal([]byte(v.State), &st); err != nil {
					t.Fatalf("seed %d step %d: unmarshal state: %v", seed, step, err)
				}
				if (st.Mode == "" || st.Mode == "list" || st.Mode == "detail") && st.Body != "" {
					t.Fatalf("seed %d step %d: draft body leaked into mode %q", seed, step, st.Mode)
				}
				switch st.Mode {
				case "", "list":
					listViews++
				case "detail":
					detailViews++
				case "comment":
					commentViews++
				case "review-comment":
					reviewViews++
				}
			}
		}

		for step := 0; step < 50; step++ {
			locale := localesList[rng.IntN(len(localesList))]
			req := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6, State: curState}}

			var cur pageState
			if curState != "" {
				_ = json.Unmarshal([]byte(curState), &cur)
			}

			// State-aware weighted action choice so deep transitions (detail -> comment ->
			// review-comment -> confirm-comment) and adversarial invalid actions both execute frequently.
			pick := rng.IntN(10)
			var act string
			switch {
			case pick == 0:
				act = "render"
			case pick == 1:
				act = "scope_bad"
			case pick == 2:
				act = "wrong_action"
			case cur.Owner == "":
				act = "scope"
			case cur.Mode == "" || cur.Mode == "list":
				switch rng.IntN(4) {
				case 0:
					act = "more"
				case 1, 2:
					act = "detail"
				default:
					act = "scope"
				}
			case cur.Mode == "detail":
				switch rng.IntN(4) {
				case 0:
					act = "approve"
				case 1, 2:
					act = "comment"
				default:
					act = "back"
				}
			case cur.Mode == "comment":
				switch rng.IntN(4) {
				case 0, 1, 2:
					act = "review-comment"
				default:
					act = "back"
				}
			case cur.Mode == "review-comment":
				switch rng.IntN(4) {
				case 0, 1:
					act = "confirm-comment"
				case 2:
					act = "comment"
				default:
					act = "back"
				}
			default:
				act = "scope"
			}

			switch act {
			case "render":
				v, err := a.render(t.Context(), req)
				if err != nil {
					rejectedActions++
					continue
				}
				checkViewAndState(step, v)
				curState = v.State
			case "scope":
				req.Action = "scope"
				req.Values = map[string]string{"q": "reading/notes"}
				res, err := a.action(t.Context(), req)
				if err != nil {
					t.Fatalf("seed %d step %d: valid scope failed: %v", seed, step, err)
				}
				checkViewAndState(step, res.View)
				curState = res.View.State
			case "scope_bad":
				req.Action = "scope"
				req.Values = map[string]string{"q": "reading/.."}
				if _, err := a.action(t.Context(), req); err == nil {
					t.Fatalf("seed %d step %d: adversarial scope accepted", seed, step)
				}
				rejectedActions++
			case "wrong_action":
				// Exercise out-of-mode rejections across every mode.
				switch cur.Mode {
				case "detail", "comment":
					req.Action = "more"
				case "review-comment":
					req.Action = "approve"
				default:
					req.Action = "confirm-comment"
				}
				if _, err := a.action(t.Context(), req); err == nil {
					t.Fatalf("seed %d step %d: out-of-mode action %q accepted in mode %q", seed, step, req.Action, cur.Mode)
				}
				rejectedActions++
			case "more":
				req.Action = "more"
				res, err := a.action(t.Context(), req)
				if err != nil {
					rejectedActions++
					continue
				}
				checkViewAndState(step, res.View)
				curState = res.View.State
			case "detail":
				req.Action = "detail"
				req.Values = map[string]string{"id": "42"}
				res, err := a.action(t.Context(), req)
				if err != nil {
					rejectedActions++
					continue
				}
				checkViewAndState(step, res.View)
				curState = res.View.State
			case "comment":
				req.Action = "comment"
				res, err := a.action(t.Context(), req)
				if err != nil {
					rejectedActions++
					continue
				}
				checkViewAndState(step, res.View)
				curState = res.View.State
			case "review-comment":
				req.Action = "review-comment"
				if rng.IntN(3) == 0 {
					req.Values = map[string]string{"body": "bad \u202e bidi"}
				} else {
					req.Values = map[string]string{"body": strings.Repeat("ok ", 1+rng.IntN(20))}
				}
				res, err := a.action(t.Context(), req)
				if err != nil {
					rejectedActions++
					continue
				}
				checkViewAndState(step, res.View)
				curState = res.View.State
			case "approve":
				req.Action = "approve"
				res, err := a.action(t.Context(), req)
				if err != nil {
					rejectedActions++
					continue
				}
				if !res.Pop || res.Toast == "" {
					t.Fatalf("seed %d step %d: approve result unexpected: %+v", seed, step, res)
				}
				approvesOK++
				curState = ""
			case "confirm-comment":
				req.Action = "confirm-comment"
				res, err := a.action(t.Context(), req)
				if err != nil {
					rejectedActions++
					continue
				}
				if !res.Pop || res.Toast == "" {
					t.Fatalf("seed %d step %d: confirm-comment result unexpected: %+v", seed, step, res)
				}
				commentsOK++
				curState = ""
			case "back":
				req.Action = "back"
				res, err := a.action(t.Context(), req)
				if err != nil {
					rejectedActions++
					continue
				}
				checkViewAndState(step, res.View)
				curState = res.View.State
			}
		}

		// Store written by UI actions must always reopen cleanly.
		if _, err := openWriteStore(dir); err != nil {
			t.Fatalf("seed %d: reopen write store after UI session failed: %v", seed, err)
		}
	}

	// Anti-vacuity assertions for UI FSM.
	uiChecks := []struct {
		name  string
		count int
		min   int
	}{
		{"listViews", listViews, 10},
		{"detailViews", detailViews, 5},
		{"commentViews", commentViews, 5},
		{"reviewViews", reviewViews, 3},
		{"approvesOK", approvesOK, 2},
		{"commentsOK", commentsOK, 2},
		{"rejectedActions", rejectedActions, 20},
	}
	for _, c := range uiChecks {
		if c.count < c.min {
			t.Fatalf("UI property anti-vacuity failure: %s hit %d times, want >= %d", c.name, c.count, c.min)
		}
	}
}

// TestWriteStoreConcurrentRaceStress hammers the two-phase singleflight receipt
// store with concurrent same-ID duplicates, conflicting keys, and distinct IDs
// under -race, verifying at-most-once execution per request_id and exact result
// agreement across all callers.
func TestWriteStoreConcurrentRaceStress(t *testing.T) {
	const (
		numIDs       = 16
		dupsPerID    = 6
		conflictsPer = 2
	)
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	var execCounts [numIDs]atomic.Int32
	var winners [numIDs]atomic.Int32 // 1 = primary key won, 2 = alternate key won
	start := make(chan struct{})
	var wg sync.WaitGroup
	var (
		okResults        atomic.Int32
		conflictRejected atomic.Int32
	)

	for i := range numIDs {
		id := fmt.Sprintf("stress-%02d", i)
		primaryKey := fmt.Sprintf("gitea_approve:%d", i)
		altKey := primaryKey + ":alt"
		primaryText := fmt.Sprintf("Approved PR #%d", i+1)
		altText := fmt.Sprintf("Alt PR #%d", i+1)

		for range dupsPerID {
			wg.Add(1)
			go func(idx int, reqID, reqKey, want string) {
				defer wg.Done()
				<-start
				text, _, err := store.commitWithPreflight(t.Context(), reqID, reqKey, nil, func() (string, error) {
					execCounts[idx].Add(1)
					winners[idx].Store(1)
					return want, nil
				})
				if err == nil {
					if text != want {
						t.Errorf("id %s primary: got %q, want %q", reqID, text, want)
						return
					}
					okResults.Add(1)
				} else {
					conflictRejected.Add(1)
				}
			}(i, id, primaryKey, primaryText)
		}
		for range conflictsPer {
			wg.Add(1)
			go func(idx int, reqID, reqKey, want string) {
				defer wg.Done()
				<-start
				text, _, err := store.commitWithPreflight(t.Context(), reqID, reqKey, nil, func() (string, error) {
					execCounts[idx].Add(1)
					winners[idx].Store(2)
					return want, nil
				})
				if err == nil {
					if text != want {
						t.Errorf("id %s alt: got %q, want %q", reqID, text, want)
						return
					}
					okResults.Add(1)
				} else {
					conflictRejected.Add(1)
				}
			}(i, id, altKey, altText)
		}
	}

	close(start)
	wg.Wait()

	var wantOK, wantReject int32
	for i := range numIDs {
		if got := execCounts[i].Load(); got != 1 {
			t.Fatalf("id stress-%02d executed %d times, want exactly 1", i, got)
		}
		switch winners[i].Load() {
		case 1:
			wantOK += dupsPerID
			wantReject += conflictsPer
		case 2:
			wantOK += conflictsPer
			wantReject += dupsPerID
		default:
			t.Fatalf("id stress-%02d had no recorded winner", i)
		}
	}
	if okResults.Load() != wantOK || conflictRejected.Load() != wantReject {
		t.Fatalf("results mismatch: ok=%d (want %d), rejected=%d (want %d)", okResults.Load(), wantOK, conflictRejected.Load(), wantReject)
	}
	if conflictRejected.Load() < numIDs {
		t.Fatalf("anti-vacuity failure: conflictRejected=%d, want >= %d", conflictRejected.Load(), numIDs)
	}
	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("reopen store after concurrent stress: %v", err)
	}
	if len(reloaded.entries) != numIDs {
		t.Fatalf("persisted entries=%d, want %d", len(reloaded.entries), numIDs)
	}
}
