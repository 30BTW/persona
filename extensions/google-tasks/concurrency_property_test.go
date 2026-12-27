package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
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

// TestWriteStoreStateMachineProperty runs a bounded seeded property test over the
// two-phase per-request singleflight writeStore protocol with anti-vacuity gates.
func TestWriteStoreStateMachineProperty(t *testing.T) {
	const (
		seeds       = 4
		opsPerSeed  = 90
		canReadOnly = true
	)
	isRoot := os.Geteuid() == 0

	var (
		totalDistinctOverlaps atomic.Int64
		totalSingleflightWait atomic.Int64
		totalWaiterCanceled   atomic.Int64
		totalMismatchRejects  atomic.Int64
		totalLeaderPanics     atomic.Int64
		totalFinalRollbacks   atomic.Int64
		totalDoneEvictions    atomic.Int64
		totalLegacyReplays    atomic.Int64
		totalDiskReloadChecks atomic.Int64
	)

	for seed := int64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewSource(20261227 + seed*997))
		dir := filepath.Join(t.TempDir(), fmt.Sprintf("seed-%d", seed))
		s, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d: openWriteStore: %v", seed, err)
		}

		var clockTick atomic.Int64
		baseTime := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
		s.now = func() time.Time {
			n := clockTick.Add(1)
			return baseTime.Add(time.Duration(n) * time.Second)
		}

		// Model tracks ground truth for every non-evicted request_id.
		type modelRec struct {
			key    string
			status string // "pending" or "done"
			text   string
			legacy bool
		}
		model := map[string]modelRec{}

		// Seed one legacy raw-key entry on disk for rolling-upgrade coverage.
		legacyID := fmt.Sprintf("legacy-%d", seed)
		legacyKey := fmt.Sprintf(`{"action":"gtasks_delete","id":"t-%d","list":"@default"}`, seed)
		s.mu.Lock()
		s.entries[legacyID] = writeReceipt{Key: legacyKey, Status: "done", StartedAt: s.nowTime(), UpdatedAt: s.nowTime(), Text: "legacy-done"}
		if err := s.write(); err != nil {
			s.mu.Unlock()
			t.Fatalf("seed %d: write legacy: %v", seed, err)
		}
		s.mu.Unlock()
		model[legacyID] = modelRec{key: legacyKey, status: "done", text: "legacy-done", legacy: true}

		for step := 0; step < opsPerSeed; step++ {
			op := rng.Intn(8)
			switch op {
			case 0: // Concurrent distinct request_ids execute without blocking one another.
				idA := fmt.Sprintf("d-%d-%d-a", seed, step)
				idB := fmt.Sprintf("d-%d-%d-b", seed, step)
				keyA, keyB := "k-"+idA, "k-"+idB
				startedA := make(chan struct{})
				releaseA := make(chan struct{})
				errA := make(chan error, 1)
				go func() {
					_, _, cerr := s.commitContext(context.Background(), idA, keyA, func() (string, error) {
						close(startedA)
						<-releaseA
						return "ok-" + idA, nil
					})
					errA <- cerr
				}()
				<-startedA

				// idB must finish while idA is still blocked inside fn().
				txtB, execB, errB := s.commitContext(context.Background(), idB, keyB, func() (string, error) {
					return "ok-" + idB, nil
				})
				close(releaseA)
				if cerr := <-errA; cerr != nil {
					t.Fatalf("seed %d step %d: idA failed: %v", seed, step, cerr)
				}
				if errB != nil || !execB || txtB != "ok-"+idB {
					t.Fatalf("seed %d step %d: idB failed: txt=%q exec=%v err=%v", seed, step, txtB, execB, errB)
				}
				model[idA] = modelRec{key: keyA, status: "done", text: "ok-" + idA}
				model[idB] = modelRec{key: keyB, status: "done", text: "ok-" + idB}
				totalDistinctOverlaps.Add(1)

			case 1: // Overlapping duplicate request_id: singleflight reuse + mismatch + waiter cancel.
				id := fmt.Sprintf("sf-%d-%d", seed, step)
				key := "k-" + id
				started := make(chan struct{})
				release := make(chan struct{})
				joined := make(chan struct{}, 2)
				s.mu.Lock()
				s.onInflightWait = func(waitID string) {
					if waitID == id {
						joined <- struct{}{}
					}
				}
				s.mu.Unlock()

				var execCount atomic.Int32
				wantErr := rng.Intn(2) == 0
				leaderCh := make(chan error, 1)
				leaderTxt := make(chan string, 1)
				go func() {
					txt, _, cerr := s.commitContext(context.Background(), id, key, func() (string, error) {
						execCount.Add(1)
						close(started)
						<-release
						if wantErr {
							return "", errors.New("upstream-502")
						}
						return "sf-ok-" + id, nil
					})
					leaderTxt <- txt
					leaderCh <- cerr
				}()
				<-started

				// Mismatched duplicate fails immediately while leader is in flight.
				if _, _, merr := s.commitContext(context.Background(), id, "wrong-"+key, func() (string, error) {
					t.Error("mismatched duplicate must not run fn")
					return "", nil
				}); !errors.Is(merr, errReceiptMismatch) {
					close(release)
					t.Fatalf("seed %d step %d: mismatch got %v, want errReceiptMismatch", seed, step, merr)
				}
				totalMismatchRejects.Add(1)

				// One waiter cancels early, one waiter waits for leader result.
				cancelCtx, cancel := context.WithCancel(context.Background())
				cancelCh := make(chan error, 1)
				go func() {
					_, _, cerr := s.commitContext(cancelCtx, id, key, func() (string, error) {
						execCount.Add(1)
						return "", nil
					})
					cancelCh <- cerr
				}()
				reuseTxt := make(chan string, 1)
				reuseCh := make(chan error, 1)
				go func() {
					txt, _, cerr := s.commitContext(context.Background(), id, key, func() (string, error) {
						execCount.Add(1)
						return "", nil
					})
					reuseTxt <- txt
					reuseCh <- cerr
				}()
				<-joined
				<-joined
				cancel()
				if cerr := <-cancelCh; !errors.Is(cerr, context.Canceled) {
					close(release)
					t.Fatalf("seed %d step %d: cancelled waiter got %v", seed, step, cerr)
				}
				totalWaiterCanceled.Add(1)

				close(release)
				lErr, lTxt := <-leaderCh, <-leaderTxt
				rErr, rTxt := <-reuseCh, <-reuseTxt
				if execCount.Load() != 1 {
					t.Fatalf("seed %d step %d: fn executed %d times, want 1", seed, step, execCount.Load())
				}
				if (lErr == nil) != (rErr == nil) || lTxt != rTxt {
					t.Fatalf("seed %d step %d: waiter diverged from leader: leader=(%q,%v) waiter=(%q,%v)", seed, step, lTxt, lErr, rTxt, rErr)
				}
				totalSingleflightWait.Add(1)
				if wantErr {
					model[id] = modelRec{key: key, status: "pending"}
				} else {
					model[id] = modelRec{key: key, status: "done", text: lTxt}
				}
				s.mu.Lock()
				s.onInflightWait = nil
				s.mu.Unlock()

			case 2: // Leader panic unblocks waiter and leaves receipt pending.
				id := fmt.Sprintf("pan-%d-%d", seed, step)
				key := "k-" + id
				started := make(chan struct{})
				release := make(chan struct{})
				joined := make(chan struct{}, 1)
				s.mu.Lock()
				s.onInflightWait = func(waitID string) {
					if waitID == id {
						joined <- struct{}{}
					}
				}
				s.mu.Unlock()
				panicked := make(chan bool, 1)
				go func() {
					defer func() { panicked <- recover() != nil }()
					_, _, _ = s.commitContext(context.Background(), id, key, func() (string, error) {
						close(started)
						<-release
						panic("simulated panic")
					})
				}()
				<-started
				wErrCh := make(chan error, 1)
				go func() {
					_, _, werr := s.commitContext(context.Background(), id, key, func() (string, error) { return "", nil })
					wErrCh <- werr
				}()
				<-joined
				close(release)
				if !<-panicked {
					t.Fatalf("seed %d step %d: leader did not panic", seed, step)
				}
				if werr := <-wErrCh; !errors.Is(werr, errInflightAborted) {
					t.Fatalf("seed %d step %d: waiter got %v, want errInflightAborted", seed, step, werr)
				}
				s.mu.Lock()
				s.onInflightWait = nil
				s.mu.Unlock()
				model[id] = modelRec{key: key, status: "pending"}
				totalLeaderPanics.Add(1)

			case 3: // Final persist failure rolls back memory from done -> pending.
				if isRoot || !canReadOnly {
					continue
				}
				id := fmt.Sprintf("rb-%d-%d", seed, step)
				key := "k-" + id
				_, _, err := s.commitContext(context.Background(), id, key, func() (string, error) {
					if cerr := os.Chmod(dir, 0o555); cerr != nil {
						return "", cerr
					}
					return "should-rollback", nil
				})
				_ = os.Chmod(dir, 0o700)
				if err == nil {
					t.Fatalf("seed %d step %d: expected final write error", seed, step)
				}
				model[id] = modelRec{key: key, status: "pending"}
				totalFinalRollbacks.Add(1)

			case 4: // Legacy replay + conflict check (while legacy entry has not been evicted).
				s.mu.Lock()
				_, stillPresent := s.entries[legacyID]
				s.mu.Unlock()
				if stillPresent {
					got, exec, err := s.commitContext(context.Background(), legacyID, legacyKey, func() (string, error) {
						return "should-not-run", nil
					})
					if err != nil || exec || got != "legacy-done" {
						t.Fatalf("seed %d step %d: legacy replay failed: got=%q exec=%v err=%v", seed, step, got, exec, err)
					}
					if _, _, merr := s.commitContext(context.Background(), legacyID, "mismatched-legacy", func() (string, error) {
						return "should-not-run", nil
					}); !errors.Is(merr, errReceiptMismatch) {
						t.Fatalf("seed %d step %d: legacy mismatch got %v, want errReceiptMismatch", seed, step, merr)
					}
					totalLegacyReplays.Add(1)
				}

			case 5: // Fill & evict oldest done receipts while never evicting pending.
				s.mu.Lock()
				beforeLen := len(s.entries)
				s.mu.Unlock()
				if beforeLen < maxWriteReceipts {
					burst := min(16, maxWriteReceipts-beforeLen+2)
					for b := 0; b < burst; b++ {
						id := fmt.Sprintf("fill-%d-%d-%d", seed, step, b)
						key := "k-" + id
						txt, _, err := s.commitContext(context.Background(), id, key, func() (string, error) {
							return "ok-" + id, nil
						})
						if err != nil {
							t.Fatalf("seed %d step %d burst %d: %v", seed, step, b, err)
						}
						model[id] = modelRec{key: key, status: "done", text: txt}
					}
				}
				id := fmt.Sprintf("ev-%d-%d", seed, step)
				key := "k-" + id
				s.mu.Lock()
				wasFull := len(s.entries) == maxWriteReceipts
				s.mu.Unlock()
				txt, _, err := s.commitContext(context.Background(), id, key, func() (string, error) {
					return "ev-ok-" + id, nil
				})
				if err != nil {
					t.Fatalf("seed %d step %d: eviction commit failed: %v", seed, step, err)
				}
				model[id] = modelRec{key: key, status: "done", text: txt}
				if wasFull {
					totalDoneEvictions.Add(1)
				}

			default: // Verify replay semantics for existing model entries + disk consistency.
				s.mu.Lock()
				entriesCopy := make(map[string]writeReceipt, len(s.entries))
				for k, v := range s.entries {
					entriesCopy[k] = v
				}
				s.mu.Unlock()

				// Invariant 1: capacity bound and zero pending entries ever evicted.
				if len(entriesCopy) > maxWriteReceipts {
					t.Fatalf("seed %d step %d: entries len %d > %d", seed, step, len(entriesCopy), maxWriteReceipts)
				}
				for id, rec := range model {
					if rec.status == "pending" {
						got, ok := entriesCopy[id]
						if !ok || got.Status != "pending" {
							t.Fatalf("seed %d step %d: pending entry %s lost or corrupted: ok=%v got=%+v", seed, step, id, ok, got)
						}
					}
				}
				// Invariant 2: disk reload matches memory 1:1.
				reloaded, rerr := openWriteStore(dir)
				if rerr != nil {
					t.Fatalf("seed %d step %d: reload failed: %v", seed, step, rerr)
				}
				if len(reloaded.entries) != len(entriesCopy) {
					t.Fatalf("seed %d step %d: disk/memory len mismatch: disk=%d mem=%d", seed, step, len(reloaded.entries), len(entriesCopy))
				}
				for k, memRec := range entriesCopy {
					diskRec, ok := reloaded.entries[k]
					if !ok || diskRec.Status != memRec.Status || diskRec.Key != memRec.Key || diskRec.Text != memRec.Text {
						t.Fatalf("seed %d step %d: disk/memory divergence for %s: mem=%+v disk=%+v", seed, step, k, memRec, diskRec)
					}
				}
				totalDiskReloadChecks.Add(1)
			}
		}

		// Clean up remaining entries: ensure no stuck in-flight entries remain.
		s.mu.Lock()
		stuck := len(s.inflight)
		s.mu.Unlock()
		if stuck != 0 {
			t.Fatalf("seed %d: %d stuck inflight entries at end of run", seed, stuck)
		}
	}

	// Anti-vacuity assertions: verify every branch and invariant was meaningfully exercised.
	if totalDistinctOverlaps.Load() < 5 {
		t.Fatalf("vacuous property run: distinct overlaps = %d", totalDistinctOverlaps.Load())
	}
	if totalSingleflightWait.Load() < 5 {
		t.Fatalf("vacuous property run: singleflight waits = %d", totalSingleflightWait.Load())
	}
	if totalWaiterCanceled.Load() < 5 {
		t.Fatalf("vacuous property run: waiter cancellations = %d", totalWaiterCanceled.Load())
	}
	if totalMismatchRejects.Load() < 5 {
		t.Fatalf("vacuous property run: mismatch rejects = %d", totalMismatchRejects.Load())
	}
	if totalLeaderPanics.Load() < 5 {
		t.Fatalf("vacuous property run: leader panics = %d", totalLeaderPanics.Load())
	}
	if !isRoot && totalFinalRollbacks.Load() < 3 {
		t.Fatalf("vacuous property run: final rollbacks = %d", totalFinalRollbacks.Load())
	}
	if totalDoneEvictions.Load() < 2 {
		t.Fatalf("vacuous property run: done evictions = %d", totalDoneEvictions.Load())
	}
	if totalLegacyReplays.Load() < 2 {
		t.Fatalf("vacuous property run: legacy replays = %d", totalLegacyReplays.Load())
	}
	if totalDiskReloadChecks.Load() < 10 {
		t.Fatalf("vacuous property run: disk reload checks = %d", totalDiskReloadChecks.Load())
	}
}

// TestTokenSourceConcurrencyStateMachineProperty exercises singleflight refresh,
// waiter cancellation, invalidation, and generation-fenced disconnect/reconfig.
func TestTokenSourceConcurrencyStateMachineProperty(t *testing.T) {
	var (
		totalCacheHits        atomic.Int64
		totalSingleflightJoin atomic.Int64
		totalWaiterCancel     atomic.Int64
		totalGenFencedDiscard atomic.Int64
		totalInvalidates      atomic.Int64
	)

	for seed := int64(1); seed <= 3; seed++ {
		rng := rand.New(rand.NewSource(99100 + seed*31))
		var gateMu sync.Mutex
		var gateStarted chan struct{}
		var gateRelease chan struct{}
		var tokenSeq atomic.Int64

		oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			gateMu.Lock()
			st, rel := gateStarted, gateRelease
			gateMu.Unlock()
			if st != nil {
				select {
				case st <- struct{}{}:
				default:
				}
			}
			if rel != nil {
				select {
				case <-rel:
				case <-r.Context().Done():
					return
				}
			}
			n := tokenSeq.Add(1)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"access_token": fmt.Sprintf("SYNTH_PROP_AT_%d", n),
				"expires_in":   3600,
			})
		}))

		dir := t.TempDir()
		ts := newTestTokenSource(t, dir, "cid.apps.googleusercontent.com", "SYNTH_CS", "SYNTH_RT", "", oauthSrv.URL)

		for step := 0; step < 30; step++ {
			switch rng.Intn(4) {
			case 0: // Cache hit after refresh.
				tok1, err := ts.token(context.Background())
				if err != nil || tok1 == "" {
					oauthSrv.Close()
					t.Fatalf("seed %d step %d: initial token failed: %v", seed, step, err)
				}
				seqBefore := tokenSeq.Load()
				tok2, err := ts.token(context.Background())
				if err != nil || tok2 != tok1 || tokenSeq.Load() != seqBefore {
					oauthSrv.Close()
					t.Fatalf("seed %d step %d: cache hit failed: tok1=%q tok2=%q err=%v", seed, step, tok1, tok2, err)
				}
				totalCacheHits.Add(1)

			case 1: // Invalidate + singleflight coalescing with one cancelled waiter.
				ts.invalidate("")
				totalInvalidates.Add(1)
				st := make(chan struct{}, 1)
				rel := make(chan struct{})
				gateMu.Lock()
				gateStarted, gateRelease = st, rel
				gateMu.Unlock()

				joined := make(chan struct{}, 2)
				ts.mu.Lock()
				ts.onRefreshWait = func() {
					joined <- struct{}{}
				}
				ts.mu.Unlock()

				ch1 := make(chan string, 1)
				go func() {
					tok, _ := ts.token(context.Background())
					ch1 <- tok
				}()
				<-st

				cancelCtx, cancel := context.WithCancel(context.Background())
				cancelErr := make(chan error, 1)
				go func() {
					_, err := ts.token(cancelCtx)
					cancelErr <- err
				}()
				ch2 := make(chan string, 1)
				go func() {
					tok, _ := ts.token(context.Background())
					ch2 <- tok
				}()
				<-joined
				<-joined
				totalSingleflightJoin.Add(1)
				cancel()
				if err := <-cancelErr; !errors.Is(err, context.Canceled) {
					close(rel)
					oauthSrv.Close()
					t.Fatalf("seed %d step %d: waiter cancel got %v", seed, step, err)
				}
				totalWaiterCancel.Add(1)
				close(rel)
				t1, t2 := <-ch1, <-ch2
				if t1 == "" || t1 != t2 {
					oauthSrv.Close()
					t.Fatalf("seed %d step %d: coalesced mismatch t1=%q t2=%q", seed, step, t1, t2)
				}
				gateMu.Lock()
				gateStarted, gateRelease = nil, nil
				gateMu.Unlock()
				ts.mu.Lock()
				ts.onRefreshWait = nil
				ts.mu.Unlock()

			case 2: // Disconnect during in-flight refresh fences stale token write, then reconnect.
				ts.invalidate("")
				st := make(chan struct{}, 1)
				rel := make(chan struct{})
				gateMu.Lock()
				gateStarted, gateRelease = st, rel
				gateMu.Unlock()

				errCh := make(chan error, 1)
				go func() {
					_, err := ts.token(context.Background())
					errCh <- err
				}()
				<-st
				if err := ts.disconnect(); err != nil {
					close(rel)
					oauthSrv.Close()
					t.Fatalf("disconnect: %v", err)
				}
				close(rel)
				if err := <-errCh; err == nil {
					oauthSrv.Close()
					t.Fatalf("seed %d step %d: expected fenced error after disconnect", seed, step)
				}
				ts.mu.Lock()
				leaked := ts.accessToken
				ts.mu.Unlock()
				if leaked != "" {
					oauthSrv.Close()
					t.Fatalf("seed %d step %d: stale token leaked after disconnect: %q", seed, step, leaked)
				}
				totalGenFencedDiscard.Add(1)
				gateMu.Lock()
				gateStarted, gateRelease = nil, nil
				gateMu.Unlock()

				// Restore refresh token for subsequent steps.
				ts.mu.Lock()
				ts.cfg.RefreshToken = "SYNTH_RT"
				ts.mu.Unlock()

			case 3: // Invalidate specific token only.
				tok, err := ts.token(context.Background())
				if err != nil {
					oauthSrv.Close()
					t.Fatalf("token before targeted invalidate: %v", err)
				}
				ts.invalidate("unrelated-token")
				ts.mu.Lock()
				still := ts.accessToken
				ts.mu.Unlock()
				if still != tok {
					oauthSrv.Close()
					t.Fatalf("unrelated invalidate cleared valid token")
				}
				ts.invalidate(tok)
				totalInvalidates.Add(1)
			}
		}
		oauthSrv.Close()
	}

	if totalCacheHits.Load() < 5 || totalSingleflightJoin.Load() < 5 || totalWaiterCancel.Load() < 5 || totalGenFencedDiscard.Load() < 5 || totalInvalidates.Load() < 5 {
		t.Fatalf("vacuous token property run: hits=%d joins=%d cancels=%d fenced=%d inv=%d",
			totalCacheHits.Load(), totalSingleflightJoin.Load(), totalWaiterCancel.Load(), totalGenFencedDiscard.Load(), totalInvalidates.Load())
	}
}

// TestPageDeclarativeViewBoundsProperty verifies wire.CheckView, zero dropped
// assistant fields, and wire.StateMost bounds across seeded randomized UI inputs.
func TestPageDeclarativeViewBoundsProperty(t *testing.T) {
	var (
		viewsChecked        int
		emptyTitlesSeen     int
		oversizedTitlesSeen int
		manyListsSeen       int
		invalidIDsSeen      int
	)

	locales := []string{"zh-CN", "en", "ja"}
	views := []string{"all", "lists", "today", "overdue", "upcoming", "search"}
	modes := []string{"list", "create", "review", "detail", "confirm-delete", "setup-personal", "reauth"}

	randDirtyTitle := func(rng *rand.Rand) string {
		switch rng.Intn(6) {
		case 0:
			emptyTitlesSeen++
			return ""
		case 1:
			emptyTitlesSeen++
			return " \t\r\n\u202E "
		case 2:
			oversizedTitlesSeen++
			return strings.Repeat("长标题A", 700)
		case 3:
			return "Task\u202Espoof\u2028line\x00"
		default:
			return fmt.Sprintf("Task %d", rng.Intn(1000))
		}
	}

	for seed := int64(1); seed <= 3; seed++ {
		rng := rand.New(rand.NewSource(77000 + seed*53))
		listCount := 65 + rng.Intn(80)
		manyListsSeen++
		lists := make([]taskList, listCount)
		for i := 0; i < listCount; i++ {
			id := fmt.Sprintf("list-%03d", i)
			if i%17 == 0 {
				id = ".."
				invalidIDsSeen++
			}
			lists[i] = taskList{ID: id, Title: randDirtyTitle(rng)}
		}
		tasks := make([]task, 120)
		for i := 0; i < len(tasks); i++ {
			tid := fmt.Sprintf("task-%03d", i)
			if i%19 == 0 {
				tid = "../bad"
				invalidIDsSeen++
			}
			due := ""
			switch i % 4 {
			case 0:
				due = "2026-11-28T00:00:00.000Z"
			case 1:
				due = "2026-11-30T00:00:00.000Z"
			case 2:
				due = "2026-12-03T00:00:00.000Z"
			}
			tasks[i] = task{
				ID:     tid,
				Title:  randDirtyTitle(rng),
				Notes:  randDirtyTitle(rng),
				Status: "needsAction",
				Due:    due,
			}
		}

		oauthSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_ = json.NewEncoder(w).Encode(map[string]any{"access_token": "tok-ui-prop", "expires_in": 3600})
		}))
		tasksSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch {
			case r.URL.Path == "/users/@me/lists":
				_ = json.NewEncoder(w).Encode(map[string]any{"items": lists})
			case strings.Contains(r.URL.Path, "/tasks/"):
				_ = json.NewEncoder(w).Encode(tasks[0])
			default:
				_ = json.NewEncoder(w).Encode(map[string]any{"items": tasks[:min(len(tasks), 30)]})
			}
		}))

		a, _ := newTestApp(t, oauthSrv.URL, tasksSrv.URL)
		for i := 0; i < 40; i++ {
			locale := locales[rng.Intn(len(locales))]
			mode := modes[rng.Intn(len(modes))]
			viewName := views[rng.Intn(len(views))]
			listID := "list-001"
			listPage := 0
			if i%5 == 0 {
				listID = fmt.Sprintf("list-%03d", min(listCount-1, 55))
				listPage = 1 + rng.Intn(4) // exercises both valid page 1 and out-of-range page clamping
			}
			st := pageState{
				View:       viewName,
				ListID:     listID,
				ListPage:   listPage,
				TaskID:     "task-001",
				Mode:       mode,
				Query:      "Task",
				ActionSeed: "seed-ok-123",
			}
			if mode == "review" {
				st.Draft = createArgs{
					Title:      "Safe title",
					Notes:      strings.Repeat("n", rng.Intn(400)),
					Due:        "2026-12-01",
					TaskListID: "list-001",
				}
			}
			v, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{
				Locale: locale,
				TZ:     "UTC",
				State:  ext.EncodeState(st),
			}})
			if err != nil {
				oauthSrv.Close()
				tasksSrv.Close()
				t.Fatalf("seed %d iter %d (%s/%s/%s): render error: %v", seed, i, locale, mode, viewName, err)
			}
			if err := wire.CheckView(v); err != nil {
				oauthSrv.Close()
				tasksSrv.Close()
				t.Fatalf("seed %d iter %d (%s/%s/%s): CheckView failed: %v", seed, i, locale, mode, viewName, err)
			}
			if dropped := wire.StripAssistantFieldsForPage(v); len(dropped) != 0 {
				oauthSrv.Close()
				tasksSrv.Close()
				t.Fatalf("seed %d iter %d: dropped assistant fields: %v", seed, i, dropped)
			}
			if len(v.State) > wire.StateMost {
				oauthSrv.Close()
				tasksSrv.Close()
				t.Fatalf("seed %d iter %d: state len %d > %d", seed, i, len(v.State), wire.StateMost)
			}
			// Verify no action embeds an invalid or traversal identifier.
			for _, act := range wire.Actions(v) {
				if id, ok := act.Values["id"]; ok && validID(id) != nil {
					oauthSrv.Close()
					tasksSrv.Close()
					t.Fatalf("seed %d iter %d: invalid id %q in action %s", seed, i, id, act.ID)
				}
				if lid, ok := act.Values["list_id"]; ok && validID(lid) != nil {
					oauthSrv.Close()
					tasksSrv.Close()
					t.Fatalf("seed %d iter %d: invalid list_id %q in action %s", seed, i, lid, act.ID)
				}
			}
			viewsChecked++
		}
		oauthSrv.Close()
		tasksSrv.Close()
	}

	// Anti-vacuity assertions.
	if viewsChecked < 100 || emptyTitlesSeen < 10 || oversizedTitlesSeen < 10 || manyListsSeen < 3 || invalidIDsSeen < 10 {
		t.Fatalf("vacuous UI property run: views=%d empty=%d oversized=%d manyLists=%d invalidIDs=%d",
			viewsChecked, emptyTitlesSeen, oversizedTitlesSeen, manyListsSeen, invalidIDsSeen)
	}
}
