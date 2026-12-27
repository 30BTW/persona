package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

func TestWriteStoreConcurrencySingleflightRollbackAndStorageSafety(t *testing.T) {
	t.Run("distinct request_ids and offline replays never block behind slow in-flight writes", func(t *testing.T) {
		store := newWriteStore("")
		if text, err := store.commit("done-id", "k-done", func() (string, error) { return "cached", nil }); err != nil || text != "cached" {
			t.Fatalf("seed done receipt: (%q, %v)", text, err)
		}

		slowEntered := make(chan struct{})
		releaseSlow := make(chan struct{})
		slowDone := make(chan error, 1)

		go func() {
			_, err := store.commit("slow-id", "k-slow", func() (string, error) {
				close(slowEntered)
				<-releaseSlow
				return "slow-ok", nil
			})
			slowDone <- err
		}()
		<-slowEntered

		// Unrelated request_id completes while slow-id is still blocked.
		if text, err := store.commit("fast-id", "k-fast", func() (string, error) { return "fast-ok", nil }); err != nil || text != "fast-ok" {
			t.Fatalf("fast-id blocked or failed: (%q, %v)", text, err)
		}
		// Offline replay completes while slow-id is still blocked.
		if text, err := store.commit("done-id", "k-done", func() (string, error) {
			t.Fatal("done replay executed fn")
			return "", nil
		}); err != nil || text != "cached" {
			t.Fatalf("offline replay blocked or failed: (%q, %v)", text, err)
		}
		// Overlapping parameter mismatch fails immediately without waiting for slow-id.
		if _, err := store.commit("slow-id", "k-different", func() (string, error) {
			t.Fatal("mismatched key executed fn")
			return "", nil
		}); !errors.Is(err, errReceiptMismatch) {
			t.Fatalf("mismatched key err = %v, want errReceiptMismatch", err)
		}

		close(releaseSlow)
		if err := <-slowDone; err != nil {
			t.Fatalf("slow-id failed: %v", err)
		}
	})

	t.Run("overlapping duplicate request_id coalesces once and honors waiter and leader cancellation safely", func(t *testing.T) {
		store := newWriteStore("")
		var calls atomic.Int32
		entered := make(chan struct{})
		waiterJoined := make(chan struct{})
		release := make(chan struct{})
		var joinOnce sync.Once
		store.onWait = func() {
			joinOnce.Do(func() { close(waiterJoined) })
		}

		leaderCtx, cancelLeader := context.WithCancel(t.Context())
		defer cancelLeader()

		type result struct {
			text     string
			replayed bool
			err      error
		}
		leaderCh := make(chan result, 1)
		waiter1Ch := make(chan result, 1)
		waiter2Ch := make(chan result, 1)

		fn := func(execCtx context.Context) (string, error) {
			calls.Add(1)
			close(entered)
			select {
			case <-release:
				return "saved-once", nil
			case <-execCtx.Done():
				return "", execCtx.Err()
			}
		}

		go func() {
			txt, rep, err := store.commitWithKeys(leaderCtx, "coal-1", "k1", "", nil, fn, nil)
			leaderCh <- result{txt, rep, err}
		}()
		<-entered

		// Waiter 1 cancels while active: must unblock immediately without aborting execCtx.
		waiter1Ctx, cancelWaiter1 := context.WithCancel(t.Context())
		go func() {
			txt, rep, err := store.commitWithKeys(waiter1Ctx, "coal-1", "k1", "", nil, fn, nil)
			waiter1Ch <- result{txt, rep, err}
		}()
		<-waiterJoined
		cancelWaiter1()
		w1 := <-waiter1Ch
		if !errors.Is(w1.err, context.Canceled) {
			t.Fatalf("waiter1 err = %v, want context.Canceled", w1.err)
		}

		// Waiter 2 joins, then leader cancels: execCtx stays alive for waiter 2!
		waiter2Joined := make(chan struct{})
		store.mu.Lock()
		store.onWait = func() { close(waiter2Joined) }
		store.mu.Unlock()
		go func() {
			txt, rep, err := store.commitWithKeys(t.Context(), "coal-1", "k1", "", nil, fn, nil)
			waiter2Ch <- result{txt, rep, err}
		}()
		<-waiter2Joined
		cancelLeader()
		lead := <-leaderCh
		if !errors.Is(lead.err, context.Canceled) {
			t.Fatalf("canceled leader err = %v, want context.Canceled", lead.err)
		}

		close(release)
		w2 := <-waiter2Ch
		if w2.err != nil || w2.text != "saved-once" || !w2.replayed {
			t.Fatalf("waiter2 = %+v, want (saved-once, true, nil)", w2)
		}
		if calls.Load() != 1 {
			t.Fatalf("fn executed %d times, want 1", calls.Load())
		}

		// Subsequent retry replays persisted result.
		txt, rep, err := store.commitWithKeys(t.Context(), "coal-1", "k1", "", nil, fn, nil)
		if err != nil || !rep || txt != "saved-once" || calls.Load() != 1 {
			t.Fatalf("replay = (%q, %v, %v), calls=%d", txt, rep, err, calls.Load())
		}
	})

	t.Run("all callers canceling cancels execCtx immediately without leaking goroutine", func(t *testing.T) {
		store := newWriteStore("")
		entered := make(chan struct{})
		execCanceled := make(chan struct{})
		ctx, cancel := context.WithCancel(t.Context())

		done := make(chan error, 1)
		go func() {
			_, _, err := store.commitWithKeys(ctx, "cancel-all", "k1", "", nil, func(execCtx context.Context) (string, error) {
				close(entered)
				<-execCtx.Done()
				close(execCanceled)
				return "", execCtx.Err()
			}, nil)
			done <- err
		}()
		<-entered
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Fatalf("caller err = %v, want context.Canceled", err)
		}
		<-execCanceled
	})

	t.Run("leader panic recovers safely without crashing or deadlocking waiters", func(t *testing.T) {
		store := newWriteStore("")
		entered := make(chan struct{})
		waiterJoined := make(chan struct{})
		releasePanic := make(chan struct{})
		store.onWait = func() { close(waiterJoined) }

		leaderErr := make(chan error, 1)
		waiterErr := make(chan error, 1)

		panicFn := func(context.Context) (string, error) {
			close(entered)
			<-releasePanic
			panic("boom in write")
		}
		go func() {
			_, _, err := store.commitWithKeys(t.Context(), "panic-id", "k1", "", nil, panicFn, nil)
			leaderErr <- err
		}()
		<-entered
		go func() {
			_, _, err := store.commitWithKeys(t.Context(), "panic-id", "k1", "", nil, panicFn, nil)
			waiterErr <- err
		}()
		<-waiterJoined
		close(releasePanic)

		if err := <-leaderErr; !errors.Is(err, errWriteOutcomeUnknown) {
			t.Fatalf("leader err after panic = %v, want errWriteOutcomeUnknown", err)
		}
		if err := <-waiterErr; !errors.Is(err, errWriteOutcomeUnknown) {
			t.Fatalf("waiter err after panic = %v, want errWriteOutcomeUnknown", err)
		}
		// Retry must fail closed because receipt remained pending.
		if _, err := store.commit("panic-id", "k1", func() (string, error) {
			t.Fatal("must not re-execute after panic")
			return "", nil
		}); err == nil || !strings.Contains(err.Error(), "unknown outcome") {
			t.Fatalf("retry after panic = %v, want unknown outcome", err)
		}
	})

	t.Run("final disk write failure rolls back memory to pending (root-safe via writeFn and directory target)", func(t *testing.T) {
		// Case 1: writeFn injection (succeeds on reserve, fails on done).
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		var writeCalls int
		store.writeFn = func(path string, data []byte) error {
			writeCalls++
			if writeCalls == 2 {
				return errors.New("injected disk full")
			}
			return os.WriteFile(path, data, 0o600)
		}
		if _, err := store.commit("rb-writefn", "k1", func() (string, error) { return "Saved", nil }); err == nil {
			t.Fatal("expected final write failure")
		}
		if got := store.entries["rb-writefn"].Status; got != "pending" {
			t.Fatalf("in-memory status = %q, want pending", got)
		}
		reloaded, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := reloaded.entries["rb-writefn"].Status; got != "pending" {
			t.Fatalf("reloaded on-disk status = %q, want pending", got)
		}
		if _, err := store.commit("rb-writefn", "k1", func() (string, error) {
			t.Fatal("must not re-execute after rolled-back persist failure")
			return "", nil
		}); err == nil {
			t.Fatal("retry succeeded after rolled-back persist failure")
		}

		// Case 2: directory placed at target path (root-safe filesystem failure).
		dir2 := t.TempDir()
		store2, err := openWriteStore(dir2)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store2.commit("rb-dir", "k1", func() (string, error) {
			if err := os.Remove(store2.path); err != nil {
				return "", err
			}
			if err := os.Mkdir(store2.path, 0o700); err != nil {
				return "", err
			}
			return "Saved", nil
		}); err == nil {
			t.Fatal("expected error when target is replaced by directory")
		}
		if got := store2.entries["rb-dir"].Status; got != "pending" {
			t.Fatalf("in-memory status = %q, want pending", got)
		}
	})

	t.Run("defends against symlinks, non-regular files, oversized stores, >256 entries, large notes, and pre-canceled writes", func(t *testing.T) {
		// Symlink receipt file rejected on load and write.
		dir := t.TempDir()
		outside := filepath.Join(t.TempDir(), "outside.json")
		if err := os.WriteFile(outside, []byte(`{}`), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, filepath.Join(dir, "write-receipts.json")); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("openWriteStore accepted symlink file")
		}
		sWrite := newWriteStore(filepath.Join(dir, "write-receipts.json"))
		sWrite.entries["r1"] = writeReceipt{Key: "k", Status: "done"}
		if err := sWrite.write(); err == nil {
			t.Fatal("write() overwrote symlink file")
		}

		// Symlink data directory rejected.
		realDir := t.TempDir()
		symDir := filepath.Join(t.TempDir(), "link-dir")
		if err := os.Symlink(realDir, symDir); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(symDir); err == nil {
			t.Fatal("openWriteStore accepted symlink data directory")
		}

		// Oversized receipt file rejected cleanly.
		bigDir := t.TempDir()
		bigFile := filepath.Join(bigDir, "write-receipts.json")
		f, err := os.Create(bigFile)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(maxReceiptStoreBytes + 1024); err != nil {
			f.Close()
			t.Fatal(err)
		}
		f.Close()
		if _, err := openWriteStore(bigDir); err == nil {
			t.Fatal("openWriteStore accepted >2MiB file")
		}

		// >256 entries rejected on load.
		many := map[string]writeReceipt{}
		for i := range maxReceiptEntries + 1 {
			many[fmt.Sprintf("r-%d", i)] = writeReceipt{Key: "k", Status: "done"}
		}
		manyRaw, _ := json.Marshal(many)
		manyDir := t.TempDir()
		if err := os.WriteFile(filepath.Join(manyDir, "write-receipts.json"), manyRaw, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(manyDir); err == nil {
			t.Fatal("openWriteStore accepted >256 entries")
		}

		// 256 updates with 10,000-char notes stay well under 2MiB because keys are SHA-256 hashed, and reload cleanly.
		fk := newFakeKarakeep(t)
		a := fk.app()
		noteDir := t.TempDir()
		noteStore, err := openWriteStore(noteDir)
		if err != nil {
			t.Fatal(err)
		}
		a.receipts = noteStore
		bigNote := strings.Repeat("长笔记", 3300) // 9900 runes, ~30KB UTF-8
		updateRaw, _ := json.Marshal(map[string]any{"id": "bookmark-1", "note": bigNote})
		for i := range maxReceiptEntries {
			if _, err := a.doAction(t.Context(), fmt.Sprintf("note-%d", i), "karakeep_update", updateRaw); err != nil {
				t.Fatalf("update %d failed: %v", i, err)
			}
		}
		info, err := os.Stat(noteStore.path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() >= maxReceiptStoreBytes/4 {
			t.Fatalf("hashed receipt file unexpectedly large: %d bytes", info.Size())
		}
		if _, err := openWriteStore(noteDir); err != nil {
			t.Fatalf("reload after 256 large-note updates failed: %v", err)
		}

		// Unconfigured or pre-canceled doAction never reserves a pending receipt.
		unconfApp := newApp()
		unconfDir := t.TempDir()
		unconfStore, err := openWriteStore(unconfDir)
		if err != nil {
			t.Fatal(err)
		}
		unconfApp.receipts = unconfStore
		if _, err := unconfApp.doAction(t.Context(), "unconf-1", "karakeep_save", []byte(`{"url":"https://example.com/u"}`)); err == nil {
			t.Fatal("unconfigured doAction succeeded")
		}
		if len(unconfStore.entries) != 0 {
			t.Fatalf("unconfigured call reserved pending receipt: %+v", unconfStore.entries)
		}

		cctx, cancel := context.WithCancel(t.Context())
		cancel()
		preApp := fk.app()
		if _, err := preApp.doAction(cctx, "precancel-1", "karakeep_save", []byte(`{"url":"https://example.com/pc"}`)); !errors.Is(err, context.Canceled) {
			t.Fatalf("pre-canceled doAction err = %v, want context.Canceled", err)
		}
		if len(preApp.receipts.entries) != 0 {
			t.Fatalf("pre-canceled call reserved pending receipt: %+v", preApp.receipts.entries)
		}
	})
}

func TestWriteStoreStateMachineProperty(t *testing.T) {
	type oracleEntry struct {
		key    string
		status string
		text   string
	}
	var (
		succeeded                int
		replayedDone             int
		coalescedWaiters         int
		waiterCanceled           int
		leaderCanceledWithWaiter int
		allCanceled              int
		paramMismatches          int
		fnFailed                 int
		fnPanicked               int
		persistFailedRollback    int
		distinctConcurrent       int
		reloadedFromDisk         int
		historyFullRejected      int
	)

	const numSeeds = 12
	for seed := range numSeeds {
		rng := rand.New(rand.NewPCG(uint64(seed+101), uint64(seed*31+7)))
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d openWriteStore: %v", seed, err)
		}
		oracle := map[string]oracleEntry{}
		execCount := map[string]int{}
		idPool := make([]string, 0, 24)
		for i := range 24 {
			idPool = append(idPool, fmt.Sprintf("s%d-req-%d", seed, i))
		}

		checkDiskInvariants := func(step int) {
			t.Helper()
			if len(store.entries) > maxReceiptEntries {
				t.Fatalf("seed %d step %d: len(entries)=%d > %d", seed, step, len(store.entries), maxReceiptEntries)
			}
			if len(store.inFlight) != 0 {
				t.Fatalf("seed %d step %d: leaked inFlight entries: %+v", seed, step, store.inFlight)
			}
			reloaded, err := openWriteStore(dir)
			if err != nil {
				t.Fatalf("seed %d step %d: reload failed: %v", seed, step, err)
			}
			reloadedFromDisk++
			if len(reloaded.entries) != len(oracle) || len(store.entries) != len(oracle) {
				t.Fatalf("seed %d step %d: len mismatch mem=%d disk=%d oracle=%d", seed, step, len(store.entries), len(reloaded.entries), len(oracle))
			}
			for id, want := range oracle {
				gotMem, okMem := store.entries[id]
				gotDisk, okDisk := reloaded.entries[id]
				if !okMem || !okDisk {
					t.Fatalf("seed %d step %d id %s missing mem=%v disk=%v", seed, step, id, okMem, okDisk)
				}
				if gotMem.Status != want.status || gotDisk.Status != want.status || gotMem.Key != want.key || gotDisk.Key != want.key || gotMem.Text != want.text || gotDisk.Text != want.text {
					t.Fatalf("seed %d step %d id %s diverged: mem=%+v disk=%+v want=%+v", seed, step, id, gotMem, gotDisk, want)
				}
			}
			store = reloaded
		}

		for step := range 50 {
			op := rng.IntN(10)
			id := idPool[rng.IntN(len(idPool))]
			key := fmt.Sprintf("key-%d", rng.IntN(3))
			existing, hasExisting := oracle[id]

			switch op {
			case 0, 1: // Sequential commit (succeed or fail)
				shouldFail := op == 1
				var called atomic.Int32
				wantText := fmt.Sprintf("ok-%d-%d", seed, step)
				got, replayed, err := store.commitWithKeys(t.Context(), id, key, "", nil, func(context.Context) (string, error) {
					called.Add(1)
					if shouldFail {
						return "", errors.New("remote boom")
					}
					return wantText, nil
				}, nil)
				execCount[id] += int(called.Load())
				if execCount[id] > 1 {
					t.Fatalf("seed %d step %d id %s executed %d times", seed, step, id, execCount[id])
				}
				if hasExisting {
					if called.Load() != 0 {
						t.Fatalf("existing id %s re-executed", id)
					}
					if existing.key != key {
						if !errors.Is(err, errReceiptMismatch) {
							t.Fatalf("mismatch err = %v", err)
						}
						paramMismatches++
					} else if existing.status == "done" {
						if err != nil || !replayed || got != existing.text {
							t.Fatalf("done replay = (%q, %v, %v), want (%q, true, nil)", got, replayed, err, existing.text)
						}
						replayedDone++
					} else if err == nil {
						t.Fatalf("pending id %s succeeded on retry", id)
					}
				} else {
					if called.Load() != 1 {
						t.Fatalf("fresh id %s called=%d", id, called.Load())
					}
					if shouldFail {
						if err == nil {
							t.Fatal("expected fn failure error")
						}
						oracle[id] = oracleEntry{key: key, status: "pending"}
						fnFailed++
					} else {
						if err != nil || replayed || got != wantText {
							t.Fatalf("fresh commit = (%q, %v, %v)", got, replayed, err)
						}
						oracle[id] = oracleEntry{key: key, status: "done", text: wantText}
						succeeded++
					}
				}

			case 2: // Panic in leader goroutine
				if hasExisting {
					continue
				}
				entered := make(chan struct{})
				joined := make(chan struct{})
				release := make(chan struct{})
				store.onWait = func() { close(joined) }
				var called atomic.Int32
				var wg sync.WaitGroup
				wg.Add(2)
				var err1, err2 error
				go func() {
					defer wg.Done()
					_, _, err1 = store.commitWithKeys(t.Context(), id, key, "", nil, func(context.Context) (string, error) {
						called.Add(1)
						close(entered)
						<-release
						panic("seeded panic")
					}, nil)
				}()
				<-entered
				go func() {
					defer wg.Done()
					_, _, err2 = store.commitWithKeys(t.Context(), id, key, "", nil, func(context.Context) (string, error) {
						called.Add(1)
						return "never", nil
					}, nil)
				}()
				<-joined
				close(release)
				wg.Wait()
				store.onWait = nil
				execCount[id] += int(called.Load())
				if execCount[id] != 1 || !errors.Is(err1, errWriteOutcomeUnknown) || !errors.Is(err2, errWriteOutcomeUnknown) {
					t.Fatalf("panic case: exec=%d err1=%v err2=%v", execCount[id], err1, err2)
				}
				oracle[id] = oracleEntry{key: key, status: "pending"}
				fnPanicked++

			case 3: // Final persist failure rollback via writeFn
				if hasExisting {
					continue
				}
				var writes int
				store.writeFn = func(path string, data []byte) error {
					writes++
					if writes == 2 {
						return errors.New("seeded persist fail")
					}
					return os.WriteFile(path, data, 0o600)
				}
				_, _, err := store.commitWithKeys(t.Context(), id, key, "", nil, func(context.Context) (string, error) {
					execCount[id]++
					return "should-rollback", nil
				}, nil)
				store.writeFn = nil
				if err == nil {
					t.Fatal("expected persist failure")
				}
				oracle[id] = oracleEntry{key: key, status: "pending"}
				persistFailedRollback++

			case 4: // Concurrent same-ID coalescing with matching waiter, mismatched waiter, and canceled waiter
				if hasExisting {
					continue
				}
				entered := make(chan struct{})
				joined := make(chan struct{}, 2)
				release := make(chan struct{})
				store.onWait = func() { joined <- struct{}{} }
				var called atomic.Int32
				wantText := fmt.Sprintf("coal-%d-%d", seed, step)
				fn := func(execCtx context.Context) (string, error) {
					called.Add(1)
					close(entered)
					<-release
					return wantText, nil
				}
				type res struct {
					text     string
					replayed bool
					err      error
				}
				leadCh := make(chan res, 1)
				matchCh := make(chan res, 1)
				cancelCh := make(chan res, 1)
				go func() {
					txt, rep, err := store.commitWithKeys(t.Context(), id, key, "", nil, fn, nil)
					leadCh <- res{txt, rep, err}
				}()
				<-entered

				// Mismatched concurrent caller fails immediately.
				if _, _, merr := store.commitWithKeys(t.Context(), id, key+"-other", "", nil, fn, nil); !errors.Is(merr, errReceiptMismatch) {
					t.Fatalf("concurrent mismatch err = %v", merr)
				}
				paramMismatches++

				go func() {
					txt, rep, err := store.commitWithKeys(t.Context(), id, key, "", nil, fn, nil)
					matchCh <- res{txt, rep, err}
				}()
				wCtx, wCancel := context.WithCancel(t.Context())
				go func() {
					txt, rep, err := store.commitWithKeys(wCtx, id, key, "", nil, fn, nil)
					cancelCh <- res{txt, rep, err}
				}()
				<-joined
				<-joined
				wCancel()
				cr := <-cancelCh
				if !errors.Is(cr.err, context.Canceled) {
					t.Fatalf("canceled waiter err = %v", cr.err)
				}
				waiterCanceled++

				close(release)
				lr := <-leadCh
				mr := <-matchCh
				store.onWait = nil
				execCount[id] += int(called.Load())
				if execCount[id] != 1 || lr.err != nil || mr.err != nil || lr.text != wantText || mr.text != wantText || !mr.replayed {
					t.Fatalf("coalesce invariant violated: exec=%d lr=%+v mr=%+v", execCount[id], lr, mr)
				}
				oracle[id] = oracleEntry{key: key, status: "done", text: wantText}
				coalescedWaiters++

			case 5: // Leader cancels while waiter stays attached -> waiter still receives committed result
				if hasExisting {
					continue
				}
				entered := make(chan struct{})
				joined := make(chan struct{})
				release := make(chan struct{})
				store.onWait = func() { close(joined) }
				lCtx, lCancel := context.WithCancel(t.Context())
				wantText := fmt.Sprintf("handover-%d-%d", seed, step)
				var called atomic.Int32
				fn := func(execCtx context.Context) (string, error) {
					called.Add(1)
					close(entered)
					select {
					case <-release:
						return wantText, nil
					case <-execCtx.Done():
						return "", execCtx.Err()
					}
				}
				lErr := make(chan error, 1)
				wDone := make(chan struct {
					text string
					err  error
				}, 1)
				go func() {
					_, _, err := store.commitWithKeys(lCtx, id, key, "", nil, fn, nil)
					lErr <- err
				}()
				<-entered
				go func() {
					txt, _, err := store.commitWithKeys(t.Context(), id, key, "", nil, fn, nil)
					wDone <- struct {
						text string
						err  error
					}{txt, err}
				}()
				<-joined
				lCancel()
				if err := <-lErr; !errors.Is(err, context.Canceled) {
					t.Fatalf("leader cancel err = %v", err)
				}
				close(release)
				wr := <-wDone
				store.onWait = nil
				execCount[id] += int(called.Load())
				if execCount[id] != 1 || wr.err != nil || wr.text != wantText {
					t.Fatalf("leader cancel handover failed: exec=%d wr=%+v", execCount[id], wr)
				}
				oracle[id] = oracleEntry{key: key, status: "done", text: wantText}
				leaderCanceledWithWaiter++

			case 6: // Single caller cancels -> execCtx cancels cleanly
				if hasExisting {
					continue
				}
				entered := make(chan struct{})
				execDone := make(chan struct{})
				ctx, cancel := context.WithCancel(t.Context())
				errCh := make(chan error, 1)
				go func() {
					_, _, err := store.commitWithKeys(ctx, id, key, "", nil, func(execCtx context.Context) (string, error) {
						execCount[id]++
						close(entered)
						<-execCtx.Done()
						close(execDone)
						return "", execCtx.Err()
					}, nil)
					errCh <- err
				}()
				<-entered
				cancel()
				if err := <-errCh; !errors.Is(err, context.Canceled) {
					t.Fatalf("all-cancel caller err = %v", err)
				}
				<-execDone
				// Wait for runInFlight to clear inFlight before checking invariants.
				for {
					store.mu.Lock()
					_, active := store.inFlight[id]
					store.mu.Unlock()
					if !active {
						break
					}
					_, _, _ = store.commitWithKeys(t.Context(), id, key, "", nil, func(context.Context) (string, error) {
						return "", errors.New("unreachable")
					}, nil)
				}
				oracle[id] = oracleEntry{key: key, status: "pending"}
				allCanceled++

			case 7: // Two distinct request_ids execute concurrently (barrier proves non-blocking)
				id2 := idPool[(rng.IntN(len(idPool)-1)+1)%len(idPool)]
				if hasExisting || id == id2 {
					continue
				}
				if _, exists2 := oracle[id2]; exists2 {
					continue
				}
				entered1 := make(chan struct{})
				release1 := make(chan struct{})
				var err1, err2 error
				var wg sync.WaitGroup
				wg.Add(1)
				go func() {
					defer wg.Done()
					_, _, err1 = store.commitWithKeys(t.Context(), id, key, "", nil, func(context.Context) (string, error) {
						execCount[id]++
						close(entered1)
						<-release1
						return "c1", nil
					}, nil)
				}()
				<-entered1
				_, _, err2 = store.commitWithKeys(t.Context(), id2, key, "", nil, func(context.Context) (string, error) {
					execCount[id2]++
					return "c2", nil
				}, nil)
				close(release1)
				wg.Wait()
				if err1 != nil || err2 != nil {
					t.Fatalf("distinct concurrent failed: err1=%v err2=%v", err1, err2)
				}
				oracle[id] = oracleEntry{key: key, status: "done", text: "c1"}
				oracle[id2] = oracleEntry{key: key, status: "done", text: "c2"}
				distinctConcurrent++

			default: // Reload from disk and verify parity
				checkDiskInvariants(step)
			}
		}
		checkDiskInvariants(999)
	}

	// Capacity-full gate check on dedicated store.
	fullStore := newWriteStore("")
	for i := range maxReceiptEntries {
		if _, err := fullStore.commit(fmt.Sprintf("full-%d", i), "k", func() (string, error) { return "ok", nil }); err != nil {
			t.Fatalf("fill %d: %v", i, err)
		}
	}
	if _, err := fullStore.commit("overflow", "k", func() (string, error) {
		t.Fatal("overflow executed fn")
		return "", nil
	}); !errors.Is(err, errReceiptHistoryFull) {
		t.Fatalf("overflow err = %v, want errReceiptHistoryFull", err)
	}
	historyFullRejected++

	// Anti-vacuity assertions: every modeled transition must have executed.
	for name, count := range map[string]int{
		"succeeded":                succeeded,
		"replayedDone":             replayedDone,
		"coalescedWaiters":         coalescedWaiters,
		"waiterCanceled":           waiterCanceled,
		"leaderCanceledWithWaiter": leaderCanceledWithWaiter,
		"allCanceled":              allCanceled,
		"paramMismatches":          paramMismatches,
		"fnFailed":                 fnFailed,
		"fnPanicked":               fnPanicked,
		"persistFailedRollback":    persistFailedRollback,
		"distinctConcurrent":       distinctConcurrent,
		"reloadedFromDisk":         reloadedFromDisk,
		"historyFullRejected":      historyFullRejected,
	} {
		if count == 0 {
			t.Fatalf("anti-vacuity failure: transition %q was never exercised", name)
		}
	}
}

func TestDeclarativeUIProperty(t *testing.T) {
	localesList := []string{"en", "ja", "zh-Hans", "fr-FR"}
	weirdFragments := []string{
		"Normal text",
		"中文书签标题",
		"日本語メモ",
		"\u202eReversed\u2069",
		"\x00\x07\x1b[31mControl",
		"Line1\r\nLine2\u2028Line3\u2029End",
		strings.Repeat("word ", 600),
		"",
		"   \n\n  ",
	}
	urlPool := []string{
		"https://example.com/article",
		"HTTPS://EXAMPLE.COM/UPPER",
		"http://example.com/plain",
		"javascript:alert(1)",
		"https://user:pass@example.com/secret",
		"https://example.com/\u202espoof",
		"https://example.com:99999/badport",
		"",
	}
	idPool := []string{
		"bm-1",
		"bm-2",
		"a" + strings.Repeat("书", 41), // 124-byte multi-byte UTF-8 ID
		strings.Repeat("x", 125),
		"..",
		"bad/slash",
		strings.Repeat("z", 2500),
		"",
	}

	var (
		listViews            int
		detailViews          int
		saveViews            int
		reviewViews          int
		httpsLinksEmitted    int
		nonHTTPSLinksDropped int
		invalidIDsFiltered   int
		oversizedCursorDrop  int
		actionsRoundTripped  int
	)

	for seed := range 8 {
		rng := rand.New(rand.NewPCG(uint64(seed+77), uint64(seed*19+3)))
		for iter := range 25 {
			locale := localesList[rng.IntN(len(localesList))]
			req := &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}}

			// 1. Detail view property with adversarial bookmark & highlights.
			rawURL := urlPool[rng.IntN(len(urlPool))]
			bm := bookmark{
				ID:    fmt.Sprintf("bm-%d-%d", seed, iter),
				Title: weirdFragments[rng.IntN(len(weirdFragments))],
				Note:  weirdFragments[rng.IntN(len(weirdFragments))],
				Content: bookmarkContent{
					Type:        weirdFragments[rng.IntN(len(weirdFragments))],
					URL:         rawURL,
					Title:       weirdFragments[rng.IntN(len(weirdFragments))],
					Text:        weirdFragments[rng.IntN(len(weirdFragments))],
					Description: weirdFragments[rng.IntN(len(weirdFragments))],
					SourceURL:   urlPool[rng.IntN(len(urlPool))],
				},
			}
			var hl []highlight
			for j := range rng.IntN(6) {
				targetID := bm.ID
				if j%3 == 0 {
					targetID = "other-bm"
				}
				hl = append(hl, highlight{
					ID:         fmt.Sprintf("h-%d", j),
					BookmarkID: targetID,
					Text:       weirdFragments[rng.IntN(len(weirdFragments))],
					Note:       weirdFragments[rng.IntN(len(weirdFragments))],
				})
			}
			st := pageState{Mode: "detail", BookmarkID: bm.ID, DraftID: randomID()}
			dv := detailView(req, st, bm, hl)
			if err := wire.CheckView(dv); err != nil {
				t.Fatalf("seed %d iter %d detailView failed CheckView: %v", seed, iter, err)
			}
			detailViews++
			hasLink := false
			for _, c := range dv.Sections[0].Items {
				if c.Type == wire.ComponentLink {
					hasLink = true
					if !strings.HasPrefix(c.URL, "https://") {
						t.Fatalf("non-https link emitted: %q", c.URL)
					}
				}
			}
			if hasLink {
				httpsLinksEmitted++
			} else if bm.link() != "" {
				nonHTTPSLinksDropped++
			}
			if _, err := readState(&ext.UIRequest{UIParams: wire.UIParams{State: dv.State}}); err != nil {
				t.Fatalf("detailView state failed readState: %v", err)
			}

			// 2. Save & review views property.
			sv := saveView(req, pageState{Mode: "save", DraftID: randomID()})
			if err := wire.CheckView(sv); err != nil {
				t.Fatalf("saveView failed CheckView: %v", err)
			}
			saveViews++
			rv := reviewSaveView(req, pageState{Mode: "review-save", DraftID: randomID(), SaveURL: rawURL})
			if err := wire.CheckView(rv); err != nil {
				t.Fatalf("reviewSaveView(%q) failed CheckView: %v", rawURL, err)
			}
			reviewViews++
		}

		// 3. List + action state machine transitions against fake Karakeep with adversarial items.
		f := newFakeKarakeep(t)
		a := f.app()
		locale := localesList[seed%len(localesList)]
		lv, err := a.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}})
		if err != nil || wire.CheckView(lv) != nil {
			t.Fatalf("seed %d list render failed: %v", seed, err)
		}
		listViews++

		// Test adversarial list response with mixed valid/invalid IDs and oversized cursor.
		var items []bookmark
		invalidInBatch := 0
		for range 8 {
			id := idPool[rng.IntN(len(idPool))]
			if validID(id) != nil {
				invalidInBatch++
			}
			items = append(items, bookmark{
				ID:      id,
				Title:   weirdFragments[rng.IntN(len(weirdFragments))],
				Content: bookmarkContent{Type: weirdFragments[rng.IntN(len(weirdFragments))], URL: urlPool[rng.IntN(len(urlPool))]},
			})
		}
		// Ensure at least one invalid ID and one oversized cursor per seed for anti-vacuity.
		items = append(items, bookmark{ID: "..", Title: "bad"})
		invalidInBatch++
		bigCursor := strings.Repeat("c", maxCursorBytes+10)
		advPage := bookmarkPage{Bookmarks: items, NextCursor: &bigCursor}
		advRaw, _ := json.Marshal(advPage)
		advClient := newClient("https://karakeep.example.com/api/v1", testKey)
		advClient.http = ext.NewSafeHTTPClient(5*time.Second, ext.WithTransport(roundTripFunc(func(*http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: 200,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(bytes.NewReader(advRaw)),
			}, nil
		})))
		advApp := &app{client: advClient, receipts: newWriteStore("")}
		advView, err := advApp.render(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6}})
		if err != nil {
			t.Fatalf("seed %d adversarial list render error: %v", seed, err)
		}
		if err := wire.CheckView(advView); err != nil {
			t.Fatalf("seed %d adversarial list failed CheckView: %v", seed, err)
		}
		for _, c := range advView.Sections[0].Items {
			if c.Type == wire.ComponentRow {
				if !utf8.ValidString(c.Key) || len(c.Key) > 128 {
					t.Fatalf("invalid row key: %q", c.Key)
				}
				if validID(c.Action.Values["id"]) != nil {
					t.Fatalf("invalid bookmark ID leaked into row action: %q", c.Action.Values["id"])
				}
			}
		}
		invalidIDsFiltered += invalidInBatch
		if advView.Sections[0].More == nil {
			oversizedCursorDrop++
		}

		// Run full UI action round-trip: save-form -> review-save -> save, search -> detail -> back.
		r1, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6, Action: "save-form"}})
		if err != nil || wire.CheckView(r1.View) != nil {
			t.Fatalf("save-form failed: %v", err)
		}
		r2, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6, Action: "review-save", State: r1.View.State, Values: map[string]string{"url": fmt.Sprintf("https://example.com/prop-%d", seed)}}})
		if err != nil || wire.CheckView(r2.View) != nil {
			t.Fatalf("review-save failed: %v", err)
		}
		r3, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6, Action: "save", State: r2.View.State}})
		if err != nil || !r3.Pop || r3.Toast == "" {
			t.Fatalf("save action failed: %+v, %v", r3, err)
		}
		r4, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6, Action: "detail", Values: map[string]string{"id": "bookmark-1"}}})
		if err != nil || wire.CheckView(r4.View) != nil {
			t.Fatalf("detail action failed: %v", err)
		}
		r5, err := a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: locale, UIVersion: 6, Action: "back", State: r4.View.State}})
		if err != nil || wire.CheckView(r5.View) != nil {
			t.Fatalf("back action failed: %v", err)
		}
		actionsRoundTripped++
	}

	// Anti-vacuity assertions.
	for name, count := range map[string]int{
		"listViews":            listViews,
		"detailViews":          detailViews,
		"saveViews":            saveViews,
		"reviewViews":          reviewViews,
		"httpsLinksEmitted":    httpsLinksEmitted,
		"nonHTTPSLinksDropped": nonHTTPSLinksDropped,
		"invalidIDsFiltered":   invalidIDsFiltered,
		"oversizedCursorDrop":  oversizedCursorDrop,
		"actionsRoundTripped":  actionsRoundTripped,
	} {
		if count == 0 {
			t.Fatalf("anti-vacuity failure: UI property counter %q was 0", name)
		}
	}
}
