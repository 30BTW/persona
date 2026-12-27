package main

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// TestWriteStoreTwoPhaseFSMProperty exercises the two-phase per-request_id
// singleflight write receipt state machine against a reference oracle over
// deterministic PRNG seeds, covering fault injection, disk rollback, concurrent
// duplicate joins, waiter cancellation, leader panics, concurrent distinct
// execution, and restart reloads, with anti-vacuity assertions.
func TestWriteStoreTwoPhaseFSMProperty(t *testing.T) {
	type oracleEntry struct {
		digest string
		status string // "pending" or "done"
		text   string
	}
	type counters struct {
		freshDone               int
		freshFnErr              int
		freshFirstWriteFail     int
		freshSecondWriteFail    int
		replayDone              int
		replayPending           int
		keyMismatch             int
		inflightJoinDone        int
		inflightJoinErr         int
		inflightJoinMismatch    int
		inflightWaiterCanceled  int
		inflightLeaderPanic     int
		concurrentDistinctAlive int
		preCanceled             int
		restarts                int
	}
	var stats counters

	const (
		seedCount   = 12
		stepsPerRun = 45
	)

	for seed := uint64(1); seed <= seedCount; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*0x9e3779b97f4a7c15))
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d: openWriteStore: %v", seed, err)
		}
		oracle := map[string]oracleEntry{}
		execCount := map[string]int{}
		idPool := make([]string, 0, 24)
		for i := range 24 {
			idPool = append(idPool, fmt.Sprintf("req-%d-%d", seed, i))
		}
		keyPool := []string{"k-alpha", "k-beta", "k-gamma"}

		assertDiskMatchesOracle := func(step int) {
			reloaded, rerr := openWriteStore(dir)
			if rerr != nil {
				t.Fatalf("seed %d step %d: reload failed: %v", seed, step, rerr)
			}
			if len(reloaded.entries) != len(oracle) {
				t.Fatalf("seed %d step %d: disk len=%d, oracle len=%d", seed, step, len(reloaded.entries), len(oracle))
			}
			for id, want := range oracle {
				got, ok := reloaded.entries[id]
				if !ok {
					t.Fatalf("seed %d step %d: missing id %s on disk", seed, step, id)
				}
				if got.Status != want.status || got.Key != want.digest || got.Text != want.text {
					t.Fatalf("seed %d step %d: disk[%s]=%+v, want %+v", seed, step, id, got, want)
				}
			}
			store.mu.Lock()
			memLen := len(store.entries)
			inflightLen := len(store.inflight)
			for id, want := range oracle {
				got, ok := store.entries[id]
				if !ok || got.Status != want.status || got.Key != want.digest || got.Text != want.text {
					store.mu.Unlock()
					t.Fatalf("seed %d step %d: mem[%s]=%+v, want %+v", seed, step, id, got, want)
				}
			}
			store.mu.Unlock()
			if memLen != len(oracle) {
				t.Fatalf("seed %d step %d: mem len=%d, oracle len=%d", seed, step, memLen, len(oracle))
			}
			if inflightLen != 0 {
				t.Fatalf("seed %d step %d: leaked %d inflight entries", seed, step, inflightLen)
			}
		}

		for step := range stepsPerRun {
			op := rng.IntN(100)
			id := idPool[rng.IntN(len(idPool))]
			key := keyPool[rng.IntN(len(keyPool))]
			digest := receiptKeyDigest(key)

			switch {
			case op < 8:
				// Restart: reload store from disk and keep running against same oracle.
				reloaded, rerr := openWriteStore(dir)
				if rerr != nil {
					t.Fatalf("seed %d step %d: restart openWriteStore: %v", seed, step, rerr)
				}
				store = reloaded
				stats.restarts++

			case op < 16:
				// Pre-canceled fresh commit must not reserve a receipt slot.
				if _, exists := oracle[id]; exists {
					continue
				}
				cctx, cancel := context.WithCancel(t.Context())
				cancel()
				_, exec, err := store.commitContext(cctx, id, key, func() (string, error) {
					t.Fatalf("seed %d step %d: pre-canceled commit invoked fn", seed, step)
					return "", nil
				})
				if !errors.Is(err, context.Canceled) || exec {
					t.Fatalf("seed %d step %d: pre-canceled = (%v, %v), want (false, context.Canceled)", seed, step, exec, err)
				}
				stats.preCanceled++

			case op < 26:
				// First-write persistence failure on fresh ID must leave both memory and disk unchanged.
				if _, exists := oracle[id]; exists {
					continue
				}
				if err := os.Chmod(dir, 0o500); err != nil {
					t.Fatal(err)
				}
				_, exec, err := store.commitContext(t.Context(), id, key, func() (string, error) {
					t.Fatalf("seed %d step %d: fn ran after failed pending persist", seed, step)
					return "", nil
				})
				_ = os.Chmod(dir, 0o700)
				if err == nil || exec {
					t.Fatalf("seed %d step %d: expected first-write failure, got exec=%v err=%v", seed, step, exec, err)
				}
				stats.freshFirstWriteFail++

			case op < 42:
				// Concurrent duplicate singleflight on a fresh ID (join done / join err / mismatch / waiter cancel / leader panic).
				if _, exists := oracle[id]; exists {
					continue
				}
				mode := rng.IntN(4) // 0=done, 1=fnErr, 2=secondWriteFail, 3=panic
				entered := make(chan struct{})
				release := make(chan struct{})
				var fnCalls atomic.Int32
				wantText := fmt.Sprintf("ok-%d-%d", seed, step)

				type res struct {
					text     string
					executed bool
					err      error
					panicked any
				}
				leaderCh := make(chan res, 1)
				go func() {
					var out res
					defer func() {
						if r := recover(); r != nil {
							out.panicked = r
						}
						leaderCh <- out
					}()
					out.text, out.executed, out.err = store.commitContext(t.Context(), id, key, func() (string, error) {
						fnCalls.Add(1)
						close(entered)
						<-release
						switch mode {
						case 0:
							return wantText, nil
						case 1:
							return "", errUnavailable
						case 2:
							if cerr := os.Chmod(dir, 0o500); cerr != nil {
								return "", cerr
							}
							return wantText, nil
						default:
							panic("synthetic-leader-panic")
						}
					})
				}()
				<-entered

				// Mismatched duplicate fails immediately while leader is active.
				altKey := keyPool[(rng.IntN(len(keyPool)-1)+1)%len(keyPool)]
				if altKey == key {
					altKey = key + "-diff"
				}
				if _, _, merr := store.commitContext(t.Context(), id, altKey, func() (string, error) {
					t.Fatalf("seed %d step %d: mismatched waiter ran fn", seed, step)
					return "", nil
				}); !errors.Is(merr, errReceiptMismatch) {
					t.Fatalf("seed %d step %d: mismatch while inflight = %v", seed, step, merr)
				}
				stats.inflightJoinMismatch++

				// Canceled waiter exits promptly without disturbing leader.
				waiterJoined := make(chan struct{}, 2)
				store.mu.Lock()
				store.onInflightWait = func(string) { waiterJoined <- struct{}{} }
				store.mu.Unlock()

				wctx, wcancel := context.WithCancel(t.Context())
				cwCh := make(chan error, 1)
				go func() {
					_, _, cerr := store.commitContext(wctx, id, key, func() (string, error) {
						return "", errors.New("canceled waiter unexpectedly ran fn")
					})
					cwCh <- cerr
				}()
				<-waiterJoined
				wcancel()
				if cerr := <-cwCh; !errors.Is(cerr, context.Canceled) {
					t.Fatalf("seed %d step %d: canceled waiter err = %v", seed, step, cerr)
				}
				stats.inflightWaiterCanceled++

				// Normal matching waiter joins leader and awaits result.
				joinCh := make(chan res, 1)
				go func() {
					text, exec, jerr := store.commitContext(t.Context(), id, key, func() (string, error) {
						return "", errors.New("joined waiter unexpectedly ran fn")
					})
					joinCh <- res{text: text, executed: exec, err: jerr}
				}()
				<-waiterJoined
				store.mu.Lock()
				store.onInflightWait = nil
				store.mu.Unlock()

				// Also exercise a distinct fresh ID concurrently if one is free, proving unlocked overlap.
				var distinctDone chan struct{}
				for _, otherID := range idPool {
					if otherID == id {
						continue
					}
					if _, taken := oracle[otherID]; !taken {
						otherText := fmt.Sprintf("concurrent-%d-%d", seed, step)
						distinctDone = make(chan struct{})
						go func(oid string) {
							defer close(distinctDone)
							gotText, gotExec, oerr := store.commitContext(t.Context(), oid, key, func() (string, error) {
								return otherText, nil
							})
							if oerr != nil || !gotExec || gotText != otherText {
								t.Errorf("seed %d step %d: concurrent distinct %s = (%q, %v, %v)", seed, step, oid, gotText, gotExec, oerr)
							}
						}(otherID)
						<-distinctDone
						oracle[otherID] = oracleEntry{digest: digest, status: "done", text: otherText}
						execCount[otherID]++
						stats.concurrentDistinctAlive++
						break
					}
				}

				close(release)
				lr := <-leaderCh
				jr := <-joinCh
				_ = os.Chmod(dir, 0o700)

				if fnCalls.Load() != 1 {
					t.Fatalf("seed %d step %d: fn called %d times, want 1", seed, step, fnCalls.Load())
				}
				execCount[id] += int(fnCalls.Load())
				if execCount[id] > 1 {
					t.Fatalf("seed %d step %d: id %s executed %d times > 1", seed, step, id, execCount[id])
				}

				switch mode {
				case 0:
					if lr.err != nil || !lr.executed || lr.text != wantText || jr.err != nil || jr.executed || jr.text != wantText {
						t.Fatalf("seed %d step %d: join done mismatch leader=%+v join=%+v", seed, step, lr, jr)
					}
					oracle[id] = oracleEntry{digest: digest, status: "done", text: wantText}
					stats.inflightJoinDone++
				case 1:
					if lr.err == nil || !lr.executed || jr.err == nil || jr.executed {
						t.Fatalf("seed %d step %d: join fnErr mismatch leader=%+v join=%+v", seed, step, lr, jr)
					}
					oracle[id] = oracleEntry{digest: digest, status: "pending"}
					stats.inflightJoinErr++
				case 2:
					if lr.err == nil || !lr.executed || jr.err == nil || jr.executed {
						t.Fatalf("seed %d step %d: join write-back rollback mismatch leader=%+v join=%+v", seed, step, lr, jr)
					}
					oracle[id] = oracleEntry{digest: digest, status: "pending"}
					stats.freshSecondWriteFail++
				case 3:
					if lr.panicked != "synthetic-leader-panic" || !errors.Is(jr.err, errInflightAborted) || jr.executed {
						t.Fatalf("seed %d step %d: leader panic mismatch leader=%+v join=%+v", seed, step, lr, jr)
					}
					oracle[id] = oracleEntry{digest: digest, status: "pending"}
					stats.inflightLeaderPanic++
				}

			default:
				// Ordinary commit or replay against existing or fresh ID.
				existing, exists := oracle[id]
				if exists {
					// Either match key or pick a different key to test mismatch.
					useKey := key
					if rng.IntN(3) == 0 {
						useKey = "mismatch-key"
					}
					useDigest := receiptKeyDigest(useKey)
					gotText, gotExec, err := store.commitContext(t.Context(), id, useKey, func() (string, error) {
						t.Fatalf("seed %d step %d: replay on %s re-executed fn", seed, step, id)
						return "", nil
					})
					if gotExec {
						t.Fatalf("seed %d step %d: replay reported executed=true", seed, step)
					}
					if existing.digest != useDigest {
						if !errors.Is(err, errReceiptMismatch) {
							t.Fatalf("seed %d step %d: key mismatch got %v, want errReceiptMismatch", seed, step, err)
						}
						stats.keyMismatch++
					} else if existing.status == "done" {
						if err != nil || gotText != existing.text {
							t.Fatalf("seed %d step %d: replay done = (%q, %v), want (%q, nil)", seed, step, gotText, err, existing.text)
						}
						stats.replayDone++
					} else {
						if !errors.Is(err, errUnknownOutcome) {
							t.Fatalf("seed %d step %d: replay pending = %v, want errUnknownOutcome", seed, step, err)
						}
						stats.replayPending++
					}
					continue
				}

				// Fresh ID: randomly succeed, fail fn, or fail second disk write.
				switch rng.IntN(3) {
				case 0:
					wantText := fmt.Sprintf("res-%d-%d", seed, step)
					gotText, gotExec, err := store.commitContext(t.Context(), id, key, func() (string, error) {
						execCount[id]++
						return wantText, nil
					})
					if err != nil || !gotExec || gotText != wantText {
						t.Fatalf("seed %d step %d: fresh done = (%q, %v, %v)", seed, step, gotText, gotExec, err)
					}
					oracle[id] = oracleEntry{digest: digest, status: "done", text: wantText}
					stats.freshDone++
				case 1:
					_, gotExec, err := store.commitContext(t.Context(), id, key, func() (string, error) {
						execCount[id]++
						return "", errUnavailable
					})
					if err == nil || !gotExec {
						t.Fatalf("seed %d step %d: fresh fnErr = (%v, %v)", seed, step, gotExec, err)
					}
					oracle[id] = oracleEntry{digest: digest, status: "pending"}
					stats.freshFnErr++
				case 2:
					_, gotExec, err := store.commitContext(t.Context(), id, key, func() (string, error) {
						execCount[id]++
						if cerr := os.Chmod(dir, 0o500); cerr != nil {
							return "", cerr
						}
						return "rolled-back", nil
					})
					_ = os.Chmod(dir, 0o700)
					if err == nil || !gotExec {
						t.Fatalf("seed %d step %d: fresh secondWriteFail = (%v, %v)", seed, step, gotExec, err)
					}
					oracle[id] = oracleEntry{digest: digest, status: "pending"}
					stats.freshSecondWriteFail++
				}
				if execCount[id] > 1 {
					t.Fatalf("seed %d step %d: id %s executed %d times > 1", seed, step, id, execCount[id])
				}
			}

			assertDiskMatchesOracle(step)
		}
	}

	// Anti-vacuity assertions: every transition class must have been exercised.
	checks := []struct {
		name  string
		count int
	}{
		{"freshDone", stats.freshDone},
		{"freshFnErr", stats.freshFnErr},
		{"freshFirstWriteFail", stats.freshFirstWriteFail},
		{"freshSecondWriteFail", stats.freshSecondWriteFail},
		{"replayDone", stats.replayDone},
		{"replayPending", stats.replayPending},
		{"keyMismatch", stats.keyMismatch},
		{"inflightJoinDone", stats.inflightJoinDone},
		{"inflightJoinErr", stats.inflightJoinErr},
		{"inflightJoinMismatch", stats.inflightJoinMismatch},
		{"inflightWaiterCanceled", stats.inflightWaiterCanceled},
		{"inflightLeaderPanic", stats.inflightLeaderPanic},
		{"concurrentDistinctAlive", stats.concurrentDistinctAlive},
		{"preCanceled", stats.preCanceled},
		{"restarts", stats.restarts},
	}
	for _, c := range checks {
		if c.count == 0 {
			t.Fatalf("anti-vacuity failure: transition class %q was never exercised", c.name)
		}
	}
}

// TestDeclarativeUIViewBoundsProperty fuzzes randomized adversarial Todoist
// payloads across all supported locales and view modes and verifies that every
// produced wire.View passes wire.CheckView with sanitized titles/confirmations
// and safe HTTPS links, guarded by anti-vacuity counters.
func TestDeclarativeUIViewBoundsProperty(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261227, 424242))
	locales := []string{"en", "ja", "zh-Hans"}
	adversarial := []string{
		"",
		"Normal task",
		"Multi\nline\r\ntitle\u202eoverride\u2066iso\u2069",
		strings.Repeat("字", 2500),
		strings.Repeat("line\n", 360),
		"\u2028\u2029\x00\x07",
		"..",
		"../escape",
		strings.Repeat("x", 2100),
	}
	pick := func() string { return adversarial[rng.IntN(len(adversarial))] }

	var (
		checkedDetail int
		checkedReview int
		checkedCreate int
		checkedRows   int
		hitOversized  int
		hitBiDi       int
		hitBadLinkID  int
	)

	for i := range 90 {
		loc := locales[i%len(locales)]
		req := &ext.UIRequest{UIParams: wire.UIParams{Locale: loc, UIVersion: 6, TZ: "Asia/Shanghai"}}

		// Build adversarial context data.
		data := contextData{Projects: map[string]project{}}
		for j := range 6 {
			pid := pick()
			if j == 0 {
				pid = fmt.Sprintf("proj-%d", i)
			}
			if len(pid) > 2000 {
				hitOversized++
			}
			data.Projects[fmt.Sprintf("k-%d", j)] = project{ID: pid, Name: pick(), Inbox: j == 0}
		}

		// Check list rows with adversarial tasks.
		rows := make([]wire.Component, 0, 8)
		seenKey := map[string]bool{}
		for range 8 {
			tid := pick()
			content := pick()
			if strings.ContainsRune(content, '\u202e') {
				hitBiDi++
			}
			if len(tid) > 2000 {
				hitOversized++
			}
			key := boundedKey("task-", tid)
			if seenKey[key] {
				continue
			}
			seenKey[key] = true
			rows = append(rows, taskRow(task{
				ID:        tid,
				Content:   content,
				ProjectID: "k-0",
				Labels:    []string{pick(), pick()},
				Due:       &dueDate{Date: pick(), IsRecurring: rng.IntN(2) == 0},
			}, data, time.UTC))
		}
		if len(rows) > 0 {
			lv := &wire.View{Title: "Tasks", Sections: []wire.Section{{Items: rows}}}
			if err := wire.CheckView(lv); err != nil {
				t.Fatalf("iter %d list rows violated CheckView: %v", i, err)
			}
			for _, item := range rows {
				if strings.IndexFunc(item.Title, isUnsafeDisplayRune) >= 0 {
					t.Fatalf("iter %d row title retained unsafe rune: %q", i, item.Title)
				}
			}
			checkedRows++
		}

		// Check detailView with adversarial task.
		tid := pick()
		if validID(tid) != nil {
			hitBadLinkID++
		}
		dv := detailView(req, pageState{Mode: "detail", TaskID: "safe-task-id", CreateID: "draft-1"}, task{
			ID:          tid,
			Content:     pick(),
			Description: pick(),
			ProjectID:   "k-0",
			Labels:      []string{pick()},
			Due:         &dueDate{Date: pick(), IsRecurring: true},
		}, data, time.UTC)
		if err := wire.CheckView(dv); err != nil {
			t.Fatalf("iter %d detailView violated CheckView: %v", i, err)
		}
		for _, sec := range dv.Sections {
			for _, item := range sec.Items {
				if item.Action != nil && strings.IndexFunc(item.Action.Confirm, isUnsafeDisplayRune) >= 0 {
					t.Fatalf("iter %d detail confirm retained unsafe rune: %q", i, item.Action.Confirm)
				}
				if item.Type == wire.ComponentLink {
					if err := wire.CheckHTTPS(item.URL, "link"); err != nil {
						t.Fatalf("iter %d detail link invalid: %v", i, err)
					}
				}
			}
		}
		checkedDetail++

		// Check createView & reviewCreateView with cached context.
		a := &app{client: newClient(apiBase, testToken), receipts: newWriteStore(""), context: data, at: time.Now()}
		cv, err := a.createView(t.Context(), req, pageState{Mode: "create", CreateID: "draft-1"})
		if err != nil {
			t.Fatalf("iter %d createView error: %v", i, err)
		}
		if err := wire.CheckView(cv); err != nil {
			t.Fatalf("iter %d createView violated CheckView: %v", i, err)
		}
		checkedCreate++

		rv, err := a.reviewCreateView(t.Context(), req, pageState{
			Mode:     "review",
			CreateID: "draft-1",
			Create: createArgs{
				Content:     pick(),
				Description: pick(),
				DueDate:     "2026-12-31",
				ProjectID:   fmt.Sprintf("proj-%d", i),
				Labels:      []string{pick()},
			},
		})
		if err == nil {
			if cerr := wire.CheckView(rv); cerr != nil {
				t.Fatalf("iter %d reviewCreateView violated CheckView: %v", i, cerr)
			}
			checkedReview++
		}
	}

	// Anti-vacuity assertions.
	if checkedRows == 0 || checkedDetail == 0 || checkedCreate == 0 || checkedReview == 0 ||
		hitOversized == 0 || hitBiDi == 0 || hitBadLinkID == 0 {
		t.Fatalf("anti-vacuity failure: rows=%d detail=%d create=%d review=%d oversized=%d bidi=%d badLink=%d",
			checkedRows, checkedDetail, checkedCreate, checkedReview, hitOversized, hitBiDi, hitBadLinkID)
	}
}
