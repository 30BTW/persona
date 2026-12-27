package serve

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"
)

type oracleWrite struct {
	fp  string
	res CallResult
	err error
}

// TestWritesPropertySequential verifies the writes singleflight/LRU state machine
// across deterministic seeds against a reference oracle, with anti-vacuity checks.
func TestWritesPropertySequential(t *testing.T) {
	var (
		freshExecs       int
		cacheHits        int
		mismatches       int
		preCanceled      int
		panics           int
		postPanicRetries int
		evictions        int
	)

	const numSeeds = 6
	const opsPerSeed = 750
	const keySpace = doneMost + 128

	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
		var w writes
		oracle := map[string]oracleWrite{}
		order := []string{}
		panickedIDs := map[string]bool{}
		execCounts := map[string]int{}
		nextFresh := 0

		touchOracle := func(id string) {
			for i, existing := range order {
				if existing == id {
					copy(order[i:], order[i+1:])
					order[len(order)-1] = id
					return
				}
			}
			order = append(order, id)
		}

		for step := range opsPerSeed {
			id := "req-" + strconv.Itoa(rng.IntN(keySpace))
			fp := "act-" + strconv.Itoa(rng.IntN(2))
			op := rng.IntN(10)

			// Force deliberate fresh writes (to drive LRU evictions past doneMost),
			// reuse, mismatch, pre-cancellation, and post-panic retries.
			switch {
			case op < 2 && len(order) > 0:
				id = order[rng.IntN(len(order))]
				if op == 0 {
					fp = oracle[id].fp
				} else {
					fp = oracle[id].fp + "-conflict"
				}
			case op == 2:
				// Pick an uncached key to exercise pre-cancelled context before claiming an ID.
				nextFresh++
				id = fmt.Sprintf("cancel-%d-%d", seed, nextFresh)
			case op >= 3 && op <= 6:
				// Fresh distinct keys drive cache size past doneMost to test LRU eviction.
				nextFresh++
				id = fmt.Sprintf("fresh-%d-%d", seed, nextFresh)
			case op == 9 && len(panickedIDs) > 0:
				for pid := range panickedIDs {
					id = pid
					break
				}
			}

			ctx := context.Background()
			if op == 2 {
				cctx, cancel := context.WithCancel(context.Background())
				cancel()
				ctx = cctx
			}

			wantPanic := op == 8
			wantErr := op == 7
			ran := false

			var (
				gotRes   CallResult
				gotErr   error
				didPanic bool
			)
			func() {
				defer func() {
					if r := recover(); r != nil {
						didPanic = true
					}
				}()
				gotRes, gotErr = w.doContext(ctx, id, fp, func() (CallResult, error) {
					ran = true
					execCounts[id]++
					if wantPanic {
						panic("injected panic")
					}
					if wantErr {
						return CallResult{}, errors.New("boom:" + id)
					}
					return CallResult{Text: fmt.Sprintf("%s:%s:%d", id, fp, execCounts[id])}, nil
				})
			}()

			if prev, cached := oracle[id]; cached {
				if ran {
					t.Fatalf("seed=%d step=%d id=%s: cached write re-executed run()", seed, step, id)
				}
				if didPanic {
					t.Fatalf("seed=%d step=%d id=%s: cached write panicked", seed, step, id)
				}
				if fp != prev.fp {
					if !errors.Is(gotErr, errWriteRequestMismatch) {
						t.Fatalf("seed=%d step=%d id=%s: mismatched fp got err=%v, want errWriteRequestMismatch", seed, step, id, gotErr)
					}
					mismatches++
				} else {
					if gotRes != prev.res || (gotErr == nil) != (prev.err == nil) {
						t.Fatalf("seed=%d step=%d id=%s: cache hit mismatch got=(%+v,%v) want=(%+v,%v)", seed, step, id, gotRes, gotErr, prev.res, prev.err)
					}
					touchOracle(id)
					cacheHits++
				}
			} else if ctx.Err() != nil {
				if ran || didPanic {
					t.Fatalf("seed=%d step=%d id=%s: pre-cancelled ctx ran=%v panic=%v", seed, step, id, ran, didPanic)
				}
				if !errors.Is(gotErr, context.Canceled) {
					t.Fatalf("seed=%d step=%d id=%s: pre-cancelled ctx got err=%v", seed, step, id, gotErr)
				}
				preCanceled++
			} else if wantPanic {
				if !ran || !didPanic {
					t.Fatalf("seed=%d step=%d id=%s: expected panic ran=%v didPanic=%v", seed, step, id, ran, didPanic)
				}
				panics++
				panickedIDs[id] = true
			} else {
				if !ran || didPanic {
					t.Fatalf("seed=%d step=%d id=%s: expected fresh run ran=%v didPanic=%v", seed, step, id, ran, didPanic)
				}
				freshExecs++
				if panickedIDs[id] {
					postPanicRetries++
					delete(panickedIDs, id)
				}
				oracle[id] = oracleWrite{fp: fp, res: gotRes, err: gotErr}
				touchOracle(id)
				if len(order) > doneMost {
					evict := order[0]
					delete(oracle, evict)
					order = order[1:]
					evictions++
				}
			}

			// Structural invariants on every step.
			w.mu.Lock()
			inFlight := len(w.running)
			doneLen := len(w.done)
			orderLen := len(w.order)
			w.mu.Unlock()
			if inFlight != 0 {
				t.Fatalf("seed=%d step=%d: leaked %d in-flight entries", seed, step, inFlight)
			}
			if doneLen != len(oracle) || orderLen != len(oracle) || doneLen > doneMost {
				t.Fatalf("seed=%d step=%d: cache size mismatch done=%d order=%d oracle=%d cap=%d", seed, step, doneLen, orderLen, len(oracle), doneMost)
			}
		}
	}

	// Anti-vacuity gate: every modeled branch must have exercised meaningfully.
	if freshExecs < 500 || cacheHits < 100 || mismatches < 50 || preCanceled < 50 || panics < 50 || postPanicRetries < 5 || evictions < 50 {
		t.Fatalf("anti-vacuity failure: fresh=%d hits=%d mismatch=%d preCancel=%d panics=%d postPanic=%d evict=%d",
			freshExecs, cacheHits, mismatches, preCanceled, panics, postPanicRetries, evictions)
	}
}

// TestWritesPropertyConcurrent exercises concurrent distinct-key parallelism,
// same-key singleflight coalescing, in-flight parameter mismatch, waiter cancellation,
// and leader panic recovery across deterministic seeds using channel barriers.
func TestWritesPropertyConcurrent(t *testing.T) {
	var (
		distinctOverlaps   atomic.Int64
		coalescedWaiters   atomic.Int64
		inFlightMismatches atomic.Int64
		cancelledWaiters   atomic.Int64
		panicWakeups       atomic.Int64
		postPanicSuccesses atomic.Int64
	)

	const numSeeds = 6
	const roundsPerSeed = 12

	for seed := uint64(1); seed <= numSeeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed^0x517cc1b727220a95))
		var w writes

		for round := range roundsPerSeed {
			mode := rng.IntN(4)
			idA := fmt.Sprintf("s%d-r%d-a", seed, round)
			idB := fmt.Sprintf("s%d-r%d-b", seed, round)

			switch mode {
			case 0:
				// Two distinct request IDs MUST execute concurrently (barrier proves no global lock across run).
				inA, inB := make(chan struct{}), make(chan struct{})
				release := make(chan struct{})
				var wg sync.WaitGroup
				wg.Add(2)
				go func() {
					defer wg.Done()
					res, err := w.doContext(context.Background(), idA, "fpA", func() (CallResult, error) {
						close(inA)
						<-release
						return CallResult{Text: "A"}, nil
					})
					if err != nil || res.Text != "A" {
						t.Errorf("distinct A failed: res=%+v err=%v", res, err)
					}
				}()
				go func() {
					defer wg.Done()
					res, err := w.doContext(context.Background(), idB, "fpB", func() (CallResult, error) {
						close(inB)
						<-release
						return CallResult{Text: "B"}, nil
					})
					if err != nil || res.Text != "B" {
						t.Errorf("distinct B failed: res=%+v err=%v", res, err)
					}
				}()
				select {
				case <-inA:
				case <-time.After(2 * time.Second):
					t.Fatal("distinct request A did not enter run()")
				}
				select {
				case <-inB:
				case <-time.After(2 * time.Second):
					close(release)
					t.Fatal("distinct request B blocked behind request A")
				}
				distinctOverlaps.Add(1)
				close(release)
				wg.Wait()

			case 1:
				// Same request ID coalesces waiters; conflicting fp fails immediately; cancelled waiter unblocks.
				entered := make(chan struct{})
				release := make(chan struct{})
				waiterReady := make(chan struct{}, 2)
				w.mu.Lock()
				w.onWait = func() { waiterReady <- struct{}{} }
				w.mu.Unlock()

				var calls atomic.Int32
				var wg sync.WaitGroup
				wg.Add(3)
				go func() {
					defer wg.Done()
					res, err := w.doContext(context.Background(), idA, "fp1", func() (CallResult, error) {
						calls.Add(1)
						close(entered)
						<-release
						return CallResult{Text: "singleflight-ok"}, nil
					})
					if err != nil || res.Text != "singleflight-ok" {
						t.Errorf("leader failed: %+v %v", res, err)
					}
				}()
				<-entered

				// Matching waiter
				go func() {
					defer wg.Done()
					res, err := w.doContext(context.Background(), idA, "fp1", func() (CallResult, error) {
						calls.Add(1)
						return CallResult{Text: "dup-ran"}, nil
					})
					if err != nil || res.Text != "singleflight-ok" {
						t.Errorf("coalesced waiter got %+v %v", res, err)
					}
					coalescedWaiters.Add(1)
				}()

				// Cancelled waiter
				wctx, cancel := context.WithCancel(context.Background())
				go func() {
					defer wg.Done()
					_, err := w.doContext(wctx, idA, "fp1", func() (CallResult, error) {
						calls.Add(1)
						return CallResult{}, nil
					})
					if !errors.Is(err, context.Canceled) {
						t.Errorf("cancelled waiter got %v, want context.Canceled", err)
					}
					cancelledWaiters.Add(1)
				}()

				<-waiterReady
				<-waiterReady
				cancel()

				// Conflicting fingerprint fails immediately while leader is still blocked.
				if _, err := w.doContext(context.Background(), idA, "fp-other", func() (CallResult, error) {
					calls.Add(1)
					return CallResult{}, nil
				}); !errors.Is(err, errWriteRequestMismatch) {
					close(release)
					t.Fatalf("conflicting in-flight fp got %v, want mismatch", err)
				}
				inFlightMismatches.Add(1)

				close(release)
				wg.Wait()
				w.mu.Lock()
				w.onWait = nil
				w.mu.Unlock()
				if calls.Load() != 1 {
					t.Fatalf("singleflight executed %d times, want 1", calls.Load())
				}

			case 2:
				// Leader panic wakes queued waiter cleanly and allows subsequent retry to succeed.
				entered := make(chan struct{})
				release := make(chan struct{})
				waiterQueued := make(chan struct{}, 1)
				w.mu.Lock()
				w.onWait = func() { waiterQueued <- struct{}{} }
				w.mu.Unlock()

				var wg sync.WaitGroup
				wg.Add(2)
				go func() {
					defer wg.Done()
					defer func() { _ = recover() }()
					_, _ = w.doContext(context.Background(), idA, "fpP", func() (CallResult, error) {
						close(entered)
						<-release
						panic("concurrent boom")
					})
				}()
				<-entered

				go func() {
					defer wg.Done()
					_, err := w.doContext(context.Background(), idA, "fpP", func() (CallResult, error) {
						return CallResult{Text: "should-not-run"}, nil
					})
					if !errors.Is(err, errWritePanicked) {
						t.Errorf("waiter after panic got %v, want errWritePanicked", err)
					}
					panicWakeups.Add(1)
				}()

				<-waiterQueued
				close(release)
				wg.Wait()
				w.mu.Lock()
				w.onWait = nil
				w.mu.Unlock()

				res, err := w.doContext(context.Background(), idA, "fpP", func() (CallResult, error) {
					return CallResult{Text: "after-panic-ok"}, nil
				})
				if err != nil || res.Text != "after-panic-ok" {
					t.Fatalf("post-panic retry failed: %+v %v", res, err)
				}
				postPanicSuccesses.Add(1)

			case 3:
				// Canonical key-order-insensitive fingerprint check.
				fp1, err := actionFingerprint("whatsapp_send", json.RawMessage(`{"text":"hi","chat":"12025550101@s.whatsapp.net"}`))
				if err != nil {
					t.Fatal(err)
				}
				fp2, err := actionFingerprint("whatsapp_send", json.RawMessage(`{"chat":"12025550101@s.whatsapp.net","text":"hi"}`))
				if err != nil {
					t.Fatal(err)
				}
				if fp1 != fp2 {
					t.Fatalf("canonical fingerprint differed by key order: %q vs %q", fp1, fp2)
				}
				res1, err := w.doContext(context.Background(), idA, fp1, func() (CallResult, error) {
					return CallResult{Text: "canon-ok"}, nil
				})
				if err != nil || res1.Text != "canon-ok" {
					t.Fatal(err)
				}
				res2, err := w.doContext(context.Background(), idA, fp2, func() (CallResult, error) {
					t.Error("reordered identical args re-executed")
					return CallResult{}, nil
				})
				if err != nil || res2.Text != "canon-ok" {
					t.Fatalf("reordered retry failed: %+v %v", res2, err)
				}
			}
		}

		w.mu.Lock()
		leaked := len(w.running)
		w.mu.Unlock()
		if leaked != 0 {
			t.Fatalf("seed=%d: leaked %d running writes", seed, leaked)
		}
	}

	if distinctOverlaps.Load() < 5 || coalescedWaiters.Load() < 5 || inFlightMismatches.Load() < 5 ||
		cancelledWaiters.Load() < 5 || panicWakeups.Load() < 5 || postPanicSuccesses.Load() < 5 {
		t.Fatalf("anti-vacuity failure: distinct=%d coalesced=%d mismatch=%d cancelled=%d panicWake=%d postPanic=%d",
			distinctOverlaps.Load(), coalescedWaiters.Load(), inFlightMismatches.Load(),
			cancelledWaiters.Load(), panicWakeups.Load(), postPanicSuccesses.Load())
	}
}

// TestServeStrictJSONUnicodeSimpleFoldOrbits exhaustively verifies foldRune / foldJSONKey
// across every Unicode simple-fold orbit so serve's strict envelope checks match encoding/json.
func TestServeStrictJSONUnicodeSimpleFoldOrbits(t *testing.T) {
	var (
		orbitsChecked     int
		nonToLowerPairs   int
		asciiFoldedTested int
	)
	canonicalByOrbit := map[rune]rune{}
	for r := rune(0); r <= unicode.MaxRune; r++ {
		if unicode.SimpleFold(r) == r {
			continue
		}
		orbitsChecked++
		rep := foldRune(r)
		if prev, ok := canonicalByOrbit[rep]; ok && !strings.EqualFold(string(prev), string(r)) {
			t.Fatalf("foldRune collision across non-EqualFold runes U+%04X and U+%04X -> U+%04X", prev, r, rep)
		}
		canonicalByOrbit[rep] = r
		for f := unicode.SimpleFold(r); f != r; f = unicode.SimpleFold(f) {
			if !strings.EqualFold(string(r), string(f)) {
				t.Fatalf("SimpleFold runes U+%04X and U+%04X not EqualFold", r, f)
			}
			if foldJSONKey(string(r)) != foldJSONKey(string(f)) {
				t.Fatalf("foldJSONKey mismatch for EqualFold pair U+%04X vs U+%04X", r, f)
			}
			if strings.ToLower(string(r)) != strings.ToLower(string(f)) {
				nonToLowerPairs++
				ka, _ := json.Marshal(string(r))
				kb, _ := json.Marshal(string(f))
				pair := []byte(`{` + string(ka) + `:"1",` + string(kb) + `:"2"}`)
				if err := checkStrictJSONObject(pair, maxEnvelopeBytes, nil); err == nil {
					t.Fatalf("checkStrictJSONObject accepted non-ToLower EqualFold duplicate U+%04X / U+%04X", r, f)
				}
			}
			if f >= 'a' && f <= 'z' && r > unicode.MaxASCII {
				asciiFoldedTested++
				known := makeKnownFields("x" + string(f))
				badKey, _ := json.Marshal("x" + string(r))
				single := []byte(`{` + string(badKey) + `:"1"}`)
				if err := checkStrictJSONObject(single, maxEnvelopeBytes, known); err == nil {
					t.Fatalf("checkStrictJSONObject accepted non-ASCII ASCII-folding shadow key U+%04X for %q", r, "x"+string(f))
				}
			}
		}
	}
	if orbitsChecked == 0 || nonToLowerPairs == 0 || asciiFoldedTested < 2 {
		t.Fatalf("anti-vacuity failure: orbits=%d nonToLowerPairs=%d asciiFolded=%d",
			orbitsChecked, nonToLowerPairs, asciiFoldedTested)
	}
}
