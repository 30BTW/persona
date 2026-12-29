package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/extensions/persona-adb/internal/adbwire"
)

// TestLeaseTableStateMachineProperty checks leaseTable against an independent
// reference model over bounded deterministic seeded transition sequences,
// asserting mutual exclusion, monotonic unique owners, no resurrection after
// expiry/revocation, refcounted disconnect drain fences, idempotent drain
// completion, lock-free cancel invocation, and anti-vacuity coverage.
func TestLeaseTableStateMachineProperty(t *testing.T) {
	type modelHold struct {
		owner   string
		expires time.Time
		id      int
	}
	type serialDrain struct {
		serial string
		done   func()
	}
	serials := []string{"s0", "s1", "s2", "s3"}
	const (
		numSeeds = 24
		numSteps = 320
		ttl      = 90 * time.Second
	)

	var (
		acquires            int
		acquireRejects      int
		drainAcquireRejects int
		renewsOK            int
		renewsFailExp       int
		renewsFailOwner     int
		releasesOK          int
		releasesMiss        int
		expiryThefts        int
		revokes             int
		revokeAlls          int
		beginDisconnects    int
		endDisconnects      int
		beginDisconnectAlls int
		endDisconnectAlls   int
		overlappingDrains   int
		idempotentDoneCalls int
		cancelsTriggered    int
		clockAdvances       int
	)

	for seed := int64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewSource(seed * 7919))
		now := time.Date(2026, 12, 27, 0, 0, 0, 0, time.UTC)

		lt := newLeaseTable()
		lt.ttl = ttl
		lt.now = func() time.Time { return now }

		model := map[string]modelHold{}
		modelDraining := map[string]int{}
		modelDrainingAll := 0
		var activeSerialDrains []serialDrain
		var activeGlobalDrains []func()
		seenOwners := map[string]bool{}
		canceled := map[int]int{}
		nextCancelID := 0
		var knownOwners []string

		makeCancel := func(serial, owner string, id int) context.CancelFunc {
			return func() {
				canceled[id]++
				cancelsTriggered++
				// Re-entering leaseTable from inside cancel proves l.mu is NEVER
				// held when cancel callbacks run (would deadlock otherwise).
				_ = lt.release(serial, owner+"-noop")
			}
		}

		pruneModel := func() map[int]bool {
			expiredIDs := map[int]bool{}
			for k, h := range model {
				if !h.expires.After(now) {
					expiredIDs[h.id] = true
					delete(model, k)
				}
			}
			return expiredIDs
		}

		isDrainingModel := func(serial string) bool {
			return modelDrainingAll > 0 || modelDraining[serial] > 0
		}

		for step := 0; step < numSteps; step++ {
			serial := serials[rng.Intn(len(serials))]
			op := rng.Intn(100)

			switch {
			case op < 26:
				// Acquire (sometimes reusing a previous owner to verify non-reentrancy).
				var owner string
				if len(knownOwners) > 0 && rng.Intn(5) == 0 {
					owner = knownOwners[rng.Intn(len(knownOwners))]
				} else {
					owner = lt.nextOwner()
					if seenOwners[owner] {
						t.Fatalf("seed=%d step=%d duplicate owner token %q", seed, step, owner)
					}
					seenOwners[owner] = true
					knownOwners = append(knownOwners, owner)
				}
				hadExpired := false
				if cur, ok := model[serial]; ok && !cur.expires.After(now) {
					hadExpired = true
				}
				expiredIDs := pruneModel()
				_, liveBefore := model[serial]
				drainingBefore := isDrainingModel(serial)
				nextCancelID++
				cid := nextCancelID
				got := lt.acquireWithCancel(serial, owner, makeCancel(serial, owner, cid))
				want := !liveBefore && !drainingBefore
				if got != want {
					t.Fatalf("seed=%d step=%d acquire(%s,%s) = %v, want %v (live=%v draining=%v)", seed, step, serial, owner, got, want, liveBefore, drainingBefore)
				}
				for eid := range expiredIDs {
					if canceled[eid] != 1 {
						t.Fatalf("seed=%d step=%d expired holder %d cancel count = %d, want 1", seed, step, eid, canceled[eid])
					}
				}
				if got {
					acquires++
					if hadExpired {
						expiryThefts++
					}
					model[serial] = modelHold{owner: owner, expires: now.Add(ttl), id: cid}
				} else {
					acquireRejects++
					if drainingBefore {
						drainAcquireRejects++
					}
				}

			case op < 48:
				// Renew (either current owner or random known owner).
				owner := "missing-owner"
				if cur, ok := model[serial]; ok && rng.Intn(3) != 0 {
					owner = cur.owner
				} else if len(knownOwners) > 0 {
					owner = knownOwners[rng.Intn(len(knownOwners))]
				}
				cur, exists := model[serial]
				got := lt.renew(serial, owner)
				if !exists || cur.owner != owner {
					if got {
						t.Fatalf("seed=%d step=%d renew(%s,%s) succeeded for wrong/missing owner", seed, step, serial, owner)
					}
					renewsFailOwner++
				} else if isDrainingModel(serial) || !cur.expires.After(now) {
					if got {
						t.Fatalf("seed=%d step=%d renew(%s,%s) resurrected expired/draining lease", seed, step, serial, owner)
					}
					delete(model, serial)
					if canceled[cur.id] != 1 {
						t.Fatalf("seed=%d step=%d expired/draining renew cancel count = %d, want 1", seed, step, canceled[cur.id])
					}
					renewsFailExp++
				} else {
					if !got {
						t.Fatalf("seed=%d step=%d renew(%s,%s) failed for live owner", seed, step, serial, owner)
					}
					cur.expires = now.Add(ttl)
					model[serial] = cur
					renewsOK++
				}

			case op < 60:
				// Release.
				owner := "missing-owner"
				if cur, ok := model[serial]; ok && rng.Intn(3) != 0 {
					owner = cur.owner
				} else if len(knownOwners) > 0 {
					owner = knownOwners[rng.Intn(len(knownOwners))]
				}
				cur, exists := model[serial]
				got := lt.release(serial, owner)
				want := exists && cur.owner == owner
				if got != want {
					t.Fatalf("seed=%d step=%d release(%s,%s) = %v, want %v", seed, step, serial, owner, got, want)
				}
				if got {
					delete(model, serial)
					releasesOK++
				} else {
					releasesMiss++
				}

			case op < 72:
				// Advance virtual clock (sometimes across TTL boundary).
				delta := time.Duration(rng.Intn(120)+1) * time.Second
				now = now.Add(delta)
				clockAdvances++

			case op < 76:
				// Targeted revoke.
				cur, exists := model[serial]
				got := lt.revoke(serial)
				want := 0
				if exists {
					want = 1
					delete(model, serial)
				}
				if got != want {
					t.Fatalf("seed=%d step=%d revoke(%s) = %d, want %d", seed, step, serial, got, want)
				}
				if exists {
					revokes++
					if canceled[cur.id] != 1 {
						t.Fatalf("seed=%d step=%d revoke cancel count = %d, want 1", seed, step, canceled[cur.id])
					}
				}

			case op < 79:
				// Global revokeAll.
				expectedIDs := make([]int, 0, len(model))
				for _, h := range model {
					expectedIDs = append(expectedIDs, h.id)
				}
				got := lt.revokeAll()
				if got != len(model) {
					t.Fatalf("seed=%d step=%d revokeAll() = %d, want %d", seed, step, got, len(model))
				}
				if got > 0 {
					revokeAlls++
				}
				clear(model)
				for _, id := range expectedIDs {
					if canceled[id] != 1 {
						t.Fatalf("seed=%d step=%d revokeAll cancel count for %d = %d, want 1", seed, step, id, canceled[id])
					}
				}

			case op < 84:
				// Begin targeted disconnect drain fence.
				cur, exists := model[serial]
				if modelDraining[serial] > 0 || modelDrainingAll > 0 {
					overlappingDrains++
				}
				got, done := lt.beginDisconnect(serial)
				want := 0
				if exists {
					want = 1
					delete(model, serial)
				}
				if got != want {
					t.Fatalf("seed=%d step=%d beginDisconnect(%s) = %d, want %d", seed, step, serial, got, want)
				}
				modelDraining[serial]++
				activeSerialDrains = append(activeSerialDrains, serialDrain{serial: serial, done: done})
				beginDisconnects++
				if exists && canceled[cur.id] != 1 {
					t.Fatalf("seed=%d step=%d beginDisconnect cancel count = %d, want 1", seed, step, canceled[cur.id])
				}

			case op < 91:
				// End one active targeted disconnect drain fence (and call done twice to verify idempotency).
				if len(activeSerialDrains) > 0 {
					idx := rng.Intn(len(activeSerialDrains))
					d := activeSerialDrains[idx]
					activeSerialDrains = append(activeSerialDrains[:idx], activeSerialDrains[idx+1:]...)
					d.done()
					d.done()
					idempotentDoneCalls++
					if modelDraining[d.serial] <= 1 {
						delete(modelDraining, d.serial)
					} else {
						modelDraining[d.serial]--
					}
					endDisconnects++
				}

			case op < 94:
				// Begin global disconnect drain fence.
				expectedIDs := make([]int, 0, len(model))
				for _, h := range model {
					expectedIDs = append(expectedIDs, h.id)
				}
				if modelDrainingAll > 0 || len(modelDraining) > 0 {
					overlappingDrains++
				}
				got, done := lt.beginDisconnectAll()
				if got != len(model) {
					t.Fatalf("seed=%d step=%d beginDisconnectAll() = %d, want %d", seed, step, got, len(model))
				}
				clear(model)
				modelDrainingAll++
				activeGlobalDrains = append(activeGlobalDrains, done)
				beginDisconnectAlls++
				for _, id := range expectedIDs {
					if canceled[id] != 1 {
						t.Fatalf("seed=%d step=%d beginDisconnectAll cancel count for %d = %d, want 1", seed, step, id, canceled[id])
					}
				}

			default:
				// End one active global disconnect drain fence (twice to verify idempotency).
				if len(activeGlobalDrains) > 0 {
					idx := rng.Intn(len(activeGlobalDrains))
					done := activeGlobalDrains[idx]
					activeGlobalDrains = append(activeGlobalDrains[:idx], activeGlobalDrains[idx+1:]...)
					done()
					done()
					idempotentDoneCalls++
					modelDrainingAll--
					endDisconnectAlls++
				}
			}

			// Invariants: exact parity with reference model on holds, drainingAll,
			// per-serial drain refcounts, and mutual exclusion (no held lease may
			// coexist with an active drain fence on its serial).
			lt.mu.Lock()
			gotLen := len(lt.holds)
			gotDrainingAll := lt.drainingAll
			gotDrainingLen := len(lt.draining)
			drainingMismatch := gotDrainingAll != modelDrainingAll || gotDrainingLen != len(modelDraining)
			if !drainingMismatch {
				for k, v := range modelDraining {
					if lt.draining[k] != v {
						drainingMismatch = true
						break
					}
				}
			}
			leaseUnderDrain := false
			for k := range lt.holds {
				if lt.drainingAll > 0 || lt.draining[k] > 0 {
					leaseUnderDrain = true
					break
				}
			}
			lt.mu.Unlock()
			if gotLen != len(model) {
				t.Fatalf("seed=%d step=%d holds len = %d, model len = %d", seed, step, gotLen, len(model))
			}
			if drainingMismatch {
				t.Fatalf("seed=%d step=%d drain fence mismatch: got all=%d mapLen=%d, want all=%d mapLen=%d",
					seed, step, gotDrainingAll, gotDrainingLen, modelDrainingAll, len(modelDraining))
			}
			if leaseUnderDrain {
				t.Fatalf("seed=%d step=%d invariant violation: live lease coexists with active drain fence", seed, step)
			}
		}

		// Cleanup any remaining open drains and verify clean return to zero.
		for _, d := range activeSerialDrains {
			d.done()
		}
		for _, done := range activeGlobalDrains {
			done()
		}
		lt.mu.Lock()
		if lt.drainingAll != 0 || len(lt.draining) != 0 {
			lt.mu.Unlock()
			t.Fatalf("seed=%d drain refcounts leaked after cleanup", seed)
		}
		lt.mu.Unlock()
	}

	// Anti-vacuity gates: every modeled transition & failure path must execute.
	checks := []struct {
		name  string
		count int
	}{
		{"acquires", acquires},
		{"acquireRejects", acquireRejects},
		{"drainAcquireRejects", drainAcquireRejects},
		{"renewsOK", renewsOK},
		{"renewsFailExp", renewsFailExp},
		{"renewsFailOwner", renewsFailOwner},
		{"releasesOK", releasesOK},
		{"releasesMiss", releasesMiss},
		{"expiryThefts", expiryThefts},
		{"revokes", revokes},
		{"revokeAlls", revokeAlls},
		{"beginDisconnects", beginDisconnects},
		{"endDisconnects", endDisconnects},
		{"beginDisconnectAlls", beginDisconnectAlls},
		{"endDisconnectAlls", endDisconnectAlls},
		{"overlappingDrains", overlappingDrains},
		{"idempotentDoneCalls", idempotentDoneCalls},
		{"cancelsTriggered", cancelsTriggered},
		{"clockAdvances", clockAdvances},
	}
	for _, c := range checks {
		if c.count == 0 {
			t.Errorf("anti-vacuity failure: %s count == 0", c.name)
		}
	}
}

// TestWriteLedgerStateMachineProperty verifies bounded request_id deduplication,
// in-flight join, canceled waiter isolation, mismatch fail-closed, and FIFO
// eviction against an independent reference model with anti-vacuity gates.
func TestWriteLedgerStateMachineProperty(t *testing.T) {
	const (
		numSeeds = 16
		numSteps = 120
		capSize  = 8
	)

	var (
		executed        int
		cacheHits       int
		inflightJoins   int
		waiterCancels   int
		mismatchRejects int
		evictions       int
	)

	for seed := int64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewSource(seed * 3571))
		w := newWriteLedger(capSize)

		type modelEntry struct {
			fp   string
			text string
			err  error
		}
		model := map[string]modelEntry{}
		var order []string
		var keys []string
		nextKey := 0

		for step := 0; step < numSteps; step++ {
			action := rng.Intn(100)
			if len(keys) == 0 || action < 45 {
				// New request_id (occasionally tested with concurrent join + waiter cancel).
				nextKey++
				id := fmt.Sprintf("req-%d-%d", seed, nextKey)
				fp := fmt.Sprintf("fp-%d", rng.Intn(5))
				wantText := fmt.Sprintf("res-%d", nextKey)
				var wantErr error
				if rng.Intn(4) == 0 {
					wantErr = errors.New("simulated_fail")
					wantText = ""
				}
				if rng.Intn(4) == 0 {
					// Exercise concurrent in-flight join + canceled waiter.
					entered := make(chan struct{})
					release := make(chan struct{})
					var execCount atomic.Int32
					var wg sync.WaitGroup
					var text1, text2 string
					var err1, err2 error

					wg.Add(1)
					go func() {
						defer wg.Done()
						text1, err1 = w.do(context.Background(), id, fp, func() (string, error) {
							execCount.Add(1)
							close(entered)
							<-release
							return wantText, wantErr
						})
					}()
					<-entered

					wg.Add(1)
					go func() {
						defer wg.Done()
						text2, err2 = w.do(context.Background(), id, fp, func() (string, error) {
							execCount.Add(1)
							return "duplicate-should-not-run", nil
						})
					}()

					cctx, ccancel := context.WithCancel(context.Background())
					waiterStarted := make(chan struct{})
					waiterDone := make(chan error, 1)
					go func() {
						close(waiterStarted)
						_, err := w.do(cctx, id, fp, func() (string, error) {
							execCount.Add(1)
							return "waiter-should-not-run", nil
						})
						waiterDone <- err
					}()
					<-waiterStarted
					ccancel()
					if werr := <-waiterDone; !errors.Is(werr, context.Canceled) {
						close(release)
						wg.Wait()
						t.Fatalf("seed=%d step=%d canceled waiter err = %v, want context.Canceled", seed, step, werr)
					}
					waiterCancels++

					close(release)
					wg.Wait()
					if execCount.Load() != 1 {
						t.Fatalf("seed=%d step=%d execCount = %d, want 1", seed, step, execCount.Load())
					}
					if text1 != wantText || err1 != wantErr || text2 != wantText || err2 != wantErr {
						t.Fatalf("seed=%d step=%d joined mismatch: (%q,%v) vs (%q,%v)", seed, step, text1, err1, text2, err2)
					}
					executed++
					inflightJoins++
				} else {
					var execCount atomic.Int32
					text, err := w.do(context.Background(), id, fp, func() (string, error) {
						execCount.Add(1)
						return wantText, wantErr
					})
					if execCount.Load() != 1 || text != wantText || err != wantErr {
						t.Fatalf("seed=%d step=%d new write mismatch: count=%d text=%q err=%v", seed, step, execCount.Load(), text, err)
					}
					executed++
				}
				keys = append(keys, id)
				model[id] = modelEntry{fp: fp, text: wantText, err: wantErr}
				order = append(order, id)
				for len(order) > capSize {
					oldest := order[0]
					order = order[1:]
					delete(model, oldest)
					evictions++
				}
			} else if action < 80 {
				// Replay an existing key with matching fingerprint.
				id := keys[rng.Intn(len(keys))]
				entry, live := model[id]
				if live {
					var execCount atomic.Int32
					text, err := w.do(context.Background(), id, entry.fp, func() (string, error) {
						execCount.Add(1)
						return "re-executed", nil
					})
					if execCount.Load() != 0 || text != entry.text || err != entry.err {
						t.Fatalf("seed=%d step=%d cache hit mismatch for %s: count=%d text=%q err=%v", seed, step, id, execCount.Load(), text, err)
					}
					cacheHits++
				}
			} else {
				// Replay a currently cached key with a mismatched fingerprint.
				if len(order) > 0 {
					id := order[rng.Intn(len(order))]
					entry := model[id]
					badFP := entry.fp + "-tampered"
					var execCount atomic.Int32
					_, err := w.do(context.Background(), id, badFP, func() (string, error) {
						execCount.Add(1)
						return "tampered-ran", nil
					})
					if !errors.Is(err, errWriteRequestMismatch) || execCount.Load() != 0 {
						t.Fatalf("seed=%d step=%d mismatch replay err=%v count=%d, want errWriteRequestMismatch/0", seed, step, err, execCount.Load())
					}
					mismatchRejects++
				}
			}

			// Invariant: bounded ledger size matches model exactly.
			w.mu.Lock()
			gotRuns := len(w.runs)
			gotOrder := len(w.order)
			w.mu.Unlock()
			if gotRuns != len(model) || gotOrder != len(order) || gotRuns > capSize {
				t.Fatalf("seed=%d step=%d ledger size (%d,%d) != model (%d,%d)", seed, step, gotRuns, gotOrder, len(model), len(order))
			}
		}
	}

	// Anti-vacuity gates.
	for _, c := range []struct {
		name  string
		count int
	}{
		{"executed", executed},
		{"cacheHits", cacheHits},
		{"inflightJoins", inflightJoins},
		{"waiterCancels", waiterCancels},
		{"mismatchRejects", mismatchRejects},
		{"evictions", evictions},
	} {
		if c.count == 0 {
			t.Errorf("anti-vacuity failure: %s count == 0", c.name)
		}
	}
}

// TestHubDispatchConcurrentProperty exercises concurrent write ops, disconnects,
// actions.do retries, and read ops under -race with deterministic seeds and
// anti-vacuity assertions.
func TestHubDispatchConcurrentProperty(t *testing.T) {
	var (
		writesOK    atomic.Int32
		busyRejects atomic.Int32
		revocations atomic.Int32
		disconnects atomic.Int32
		dedupExecs  atomic.Int32
		dedupCalls  atomic.Int32
	)

	serials := []string{"192.0.2.1:5555", "192.0.2.2:5555"}
	h := newFakeHubHarness(t, hubConfig{
		Machines:            []string{"m1"},
		RequireConfirmation: boolPtr(false),
	}, func(ctx context.Context, call adbwire.Call) any {
		if call.Op == "tap" && call.X == 777 {
			dedupExecs.Add(1)
		}
		return adbwire.Result{OK: true, Stdout: "ok"}
	})

	// Seed one persistent lease on 192.0.2.1:5555 briefly via a gated goroutine
	// so busy rejection and revocation are guaranteed non-vacuous.
	holdReady := make(chan struct{})
	holdDone := make(chan struct{})
	var holdOnce sync.Once
	h.mu.Lock()
	origOnCall := h.onCall
	h.onCall = func(ctx context.Context, call adbwire.Call) any {
		if call.Op == "tap" && call.X == 999 {
			holdOnce.Do(func() { close(holdReady) })
			<-holdDone
		}
		return origOnCall(ctx, call)
	}
	h.mu.Unlock()

	holderRes := make(chan string, 1)
	go func() {
		out, _ := h.app.callTool(context.Background(), "personaadb_tap", json.RawMessage(`{"serial":"192.0.2.1:5555","x":999,"y":1}`), true)
		holderRes <- out
	}()
	<-holdReady

	// Guaranteed busy contention while holder holds 192.0.2.1:5555.
	busyOut, err := h.app.callTool(context.Background(), "personaadb_tap", json.RawMessage(`{"serial":"192.0.2.1:5555","x":1,"y":2}`), true)
	if err != nil {
		close(holdDone)
		t.Fatalf("contended tap returned error: %v", err)
	}
	var busyR adbwire.Result
	if json.Unmarshal([]byte(busyOut), &busyR) == nil && busyR.Error == "device_busy" {
		busyRejects.Add(1)
	}

	// Revoke holder via targeted disconnect.
	if _, err := h.app.callTool(context.Background(), "personaadb_disconnect", json.RawMessage(`{"serial":"192.0.2.1:5555"}`), true); err != nil {
		close(holdDone)
		t.Fatalf("disconnect failed: %v", err)
	}
	disconnects.Add(1)
	var holderR adbwire.Result
	if json.Unmarshal([]byte(<-holderRes), &holderR) == nil && holderR.Error == "lease_revoked" {
		revocations.Add(1)
	}
	close(holdDone)

	// Restore fast handler and run deterministic concurrent dedup fan-out with
	// reordered JSON keys before the mixed disconnect/write stress phase so
	// global disconnect fences cannot legitimately turn the first dedup attempt
	// into device_busy.
	h.mu.Lock()
	h.onCall = origOnCall
	h.mu.Unlock()

	dedupStart := make(chan struct{})
	var dedupWG sync.WaitGroup
	dedupPayloads := []json.RawMessage{
		json.RawMessage(`{"name":"personaadb_tap","request_id":"shared-dedup-id","args":{"serial":"192.0.2.3:5555","x":777,"y":1}}`),
		json.RawMessage(`{"name":"personaadb_tap","request_id":"shared-dedup-id","args":{"y":1,"x":777,"serial":"192.0.2.3:5555"}}`),
	}
	for worker := 0; worker < 6; worker++ {
		dedupWG.Add(1)
		go func(id int) {
			defer dedupWG.Done()
			<-dedupStart
			dedupCalls.Add(1)
			if _, err := h.app.handleConnector(context.Background(), "actions.do", dedupPayloads[id%len(dedupPayloads)]); err != nil {
				t.Errorf("dedup worker %d failed: %v", id, err)
			}
		}(worker)
	}
	close(dedupStart)
	dedupWG.Wait()

	var connectsOK atomic.Int32
	start := make(chan struct{})
	var wg sync.WaitGroup
	for worker := 0; worker < 6; worker++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			rng := rand.New(rand.NewSource(int64(id+1) * 1009))
			<-start
			for step := 0; step < 30; step++ {
				ser := serials[rng.Intn(len(serials))]
				switch rng.Intn(6) {
				case 0:
					raw := json.RawMessage(fmt.Sprintf(`{"serial":%q,"x":%d,"y":%d}`, ser, rng.Intn(500), rng.Intn(500)))
					if out, err := h.app.callTool(context.Background(), "personaadb_tap", raw, true); err == nil {
						var r adbwire.Result
						if json.Unmarshal([]byte(out), &r) == nil {
							if r.OK {
								writesOK.Add(1)
							} else if r.Error == "device_busy" {
								busyRejects.Add(1)
							} else if r.Error == "lease_revoked" {
								revocations.Add(1)
							}
						}
					}
				case 1:
					raw := json.RawMessage(fmt.Sprintf(`{"serial":%q,"x1":10,"y1":20,"x2":30,"y2":40}`, ser))
					if out, err := h.app.callTool(context.Background(), "personaadb_swipe", raw, true); err == nil {
						var r adbwire.Result
						if json.Unmarshal([]byte(out), &r) == nil && r.OK {
							writesOK.Add(1)
						}
					}
				case 2:
					if rng.Intn(2) == 0 {
						_, _ = h.app.callTool(context.Background(), "personaadb_disconnect", json.RawMessage(`{}`), true)
					} else {
						_, _ = h.app.callTool(context.Background(), "personaadb_disconnect", json.RawMessage(fmt.Sprintf(`{"serial":%q}`, ser)), true)
					}
					disconnects.Add(1)
				case 3:
					dedupCalls.Add(1)
					_, _ = h.app.handleConnector(context.Background(), "actions.do", dedupPayloads[step%len(dedupPayloads)])
				case 4:
					raw := json.RawMessage(fmt.Sprintf(`{"address":%q}`, ser))
					if out, err := h.app.callTool(context.Background(), "personaadb_connect", raw, true); err == nil {
						var r adbwire.Result
						if json.Unmarshal([]byte(out), &r) == nil {
							if r.OK {
								connectsOK.Add(1)
							} else if r.Error == "device_busy" {
								busyRejects.Add(1)
							} else if r.Error == "lease_revoked" {
								revocations.Add(1)
							}
						}
					}
				default:
					_, _ = h.app.handleConnector(context.Background(), "tools.list", nil)
					_, _ = h.app.callTool(context.Background(), "personaadb_audit", json.RawMessage(`{"limit":10}`), false)
				}
			}
		}(worker)
	}
	close(start)
	wg.Wait()

	if dedupExecs.Load() != 1 {
		t.Fatalf("shared-dedup-id executed %d times across %d concurrent actions.do calls, want 1", dedupExecs.Load(), dedupCalls.Load())
	}
	if writesOK.Load() == 0 || busyRejects.Load() == 0 || revocations.Load() == 0 || disconnects.Load() == 0 || connectsOK.Load() == 0 || dedupCalls.Load() < 6 {
		t.Fatalf("anti-vacuity failure: writesOK=%d busy=%d revocations=%d disconnects=%d connectsOK=%d dedupCalls=%d",
			writesOK.Load(), busyRejects.Load(), revocations.Load(), disconnects.Load(), connectsOK.Load(), dedupCalls.Load())
	}
}
