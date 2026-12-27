package main

import (
	"context"
	"errors"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type commitOutcome struct {
	id     string
	text   string
	replay bool
	err    error
}

func TestCommitCtxSingleFlightSameKeyMerges(t *testing.T) {
	s := newWriteStore("")
	const callers = 5
	var calls atomic.Int64
	release := make(chan struct{})
	started := make(chan struct{}, callers)
	waiters := make(chan struct{}, callers)
	s.onWait = func() {
		select {
		case waiters <- struct{}{}:
		default:
		}
	}
	var wg sync.WaitGroup
	outcomes := make(chan commitOutcome, callers)
	for range callers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			text, replay, err := s.commitCtx(context.Background(), "same-id", "k", func() (string, error) {
				calls.Add(1)
				started <- struct{}{}
				<-release
				return "updated", nil
			})
			outcomes <- commitOutcome{id: "same-id", text: text, replay: replay, err: err}
		}()
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("leader never started")
	}
	deadline := time.Now().Add(500 * time.Millisecond)
	for attached := 0; attached < callers-1 && time.Now().Before(deadline); attached++ {
		select {
		case <-waiters:
		case <-time.After(time.Until(deadline)):
		}
	}
	close(release)
	wg.Wait()
	close(outcomes)
	replays := 0
	for out := range outcomes {
		if out.err != nil || out.text != "updated" {
			t.Fatalf("outcome %+v", out)
		}
		if out.replay {
			replays++
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("network fn ran %d times, want 1", calls.Load())
	}
	if replays < 1 {
		t.Fatalf("expected merged waiters to report replay, got %d", replays)
	}
}

func TestCommitCtxWaiterCancelDoesNotStopLeader(t *testing.T) {
	s := newWriteStore("")
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	leaderDone := make(chan struct{})
	go func() {
		_, _, _ = s.commitCtx(context.Background(), "lead", "k", func() (string, error) {
			started <- struct{}{}
			<-release
			return "leader-result", nil
		})
		close(leaderDone)
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("leader never started")
	}

	waiterEntered := make(chan struct{}, 1)
	s.onWait = func() { waiterEntered <- struct{}{} }
	ctx, cancel := context.WithCancel(context.Background())
	waiterErr := make(chan error, 1)
	var waiterRan atomic.Bool
	go func() {
		_, _, err := s.commitCtx(ctx, "lead", "k", func() (string, error) {
			waiterRan.Store(true)
			return "", nil
		})
		waiterErr <- err
	}()
	select {
	case <-waiterEntered:
	case <-time.After(5 * time.Second):
		t.Fatal("waiter never attached")
	}
	cancel()
	select {
	case err := <-waiterErr:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("waiter err = %v, want context.Canceled", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("canceled waiter did not return")
	}
	if waiterRan.Load() {
		t.Fatal("canceled waiter ran the write")
	}

	select {
	case <-leaderDone:
		t.Fatal("leader finished before release")
	default:
	}
	close(release)
	select {
	case <-leaderDone:
	case <-time.After(5 * time.Second):
		t.Fatal("leader did not finish after release")
	}

	text, replay, err := s.commitCtx(context.Background(), "lead", "k", func() (string, error) {
		t.Fatal("cached replay must not run fn")
		return "", nil
	})
	if err != nil || text != "leader-result" || !replay {
		t.Fatalf("cached replay: %q replay=%v err=%v", text, replay, err)
	}
}

func TestCommitCtxSameIDDifferentKeyFailsFast(t *testing.T) {
	s := newWriteStore("")
	release := make(chan struct{})
	started := make(chan struct{}, 1)
	var secondRan atomic.Bool
	go func() {
		_, _, _ = s.commitCtx(context.Background(), "id", "key-a", func() (string, error) {
			started <- struct{}{}
			<-release
			return "ok", nil
		})
	}()
	<-started
	done := make(chan error, 1)
	go func() {
		_, _, err := s.commitCtx(context.Background(), "id", "key-b", func() (string, error) {
			secondRan.Store(true)
			return "", nil
		})
		done <- err
	}()
	select {
	case err := <-done:
		if !errors.Is(err, errReceiptMismatch) {
			t.Fatalf("err = %v, want mismatch", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("different key did not fail fast while leader in flight")
	}
	if secondRan.Load() {
		t.Fatal("conflicting caller ran the write")
	}
	close(release)
}

func TestCommitCtxDistinctIDsRunConcurrently(t *testing.T) {
	s := newWriteStore("")
	release := make(chan struct{})
	entered := make(chan struct{}, 2)
	var wg sync.WaitGroup
	for _, id := range []string{"a", "b"} {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			_, _, _ = s.commitCtx(context.Background(), id, "k-"+id, func() (string, error) {
				entered <- struct{}{}
				<-release
				return id, nil
			})
		}(id)
	}
	for range 2 {
		select {
		case <-entered:
		case <-time.After(5 * time.Second):
			t.Fatal("distinct ids did not run concurrently")
		}
	}
	close(release)
	wg.Wait()
}

func TestCommitCtxPanicIsRecoveredAndKeepsPending(t *testing.T) {
	s := newWriteStore("")
	text, _, err := s.commitCtx(context.Background(), "panic-id", "k", func() (string, error) {
		panic("boom")
	})
	if err == nil || !strings.Contains(err.Error(), "unknown outcome") {
		t.Fatalf("panic err = %v", err)
	}
	if text != "" {
		t.Fatalf("text = %q", text)
	}
	s.mu.Lock()
	r := s.entries["panic-id"]
	_, inflight := s.inflight["panic-id"]
	s.mu.Unlock()
	if r.Status != "pending" {
		t.Fatalf("status after panic = %q, want pending", r.Status)
	}
	if inflight {
		t.Fatal("inflight entry leaked after panic")
	}
	var retryRan atomic.Bool
	_, _, err = s.commitCtx(context.Background(), "panic-id", "k", func() (string, error) {
		retryRan.Store(true)
		return "", nil
	})
	if err == nil || !strings.Contains(err.Error(), "inspect") {
		t.Fatalf("retry after panic err = %v", err)
	}
	if retryRan.Load() {
		t.Fatal("pending receipt must not re-run the write")
	}
}

func TestCommitCtxDoneWriteFailureRollsBackPending(t *testing.T) {
	s, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var writes atomic.Int64
	s.writeFn = func(path string, data []byte) error {
		if writes.Add(1) == 2 {
			return errors.New("disk full")
		}
		return os.WriteFile(path, data, 0o600)
	}
	_, _, err = s.commitCtx(context.Background(), "rollback", "k", func() (string, error) {
		return "done-text", nil
	})
	if err == nil || !strings.Contains(err.Error(), "may have completed") {
		t.Fatalf("err = %v", err)
	}
	s.mu.Lock()
	status := s.entries["rollback"].Status
	s.mu.Unlock()
	if status != "pending" {
		t.Fatalf("rolled-back status = %q, want pending", status)
	}
}

func TestOpenWriteStoreRejectsUnsafePathsAndInvalidJSON(t *testing.T) {
	root := t.TempDir()

	realDir := filepath.Join(root, "real")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	linkDir := filepath.Join(root, "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(linkDir); err == nil {
		t.Fatal("accepted symlink data directory")
	}

	filePath := filepath.Join(root, "afile")
	if err := os.WriteFile(filePath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(filePath); err == nil {
		t.Fatal("accepted a file as data directory")
	}

	dir := filepath.Join(root, "data")
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(root, "outside.json")
	if err := os.WriteFile(target, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(s.path); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if err := os.Symlink(target, s.path); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("accepted symlinked receipt file")
	}

	big := filepath.Join(root, "big")
	if err := os.MkdirAll(big, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(big, "write-receipts.json"), bytesRepeat('{', maxReceiptFile+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(big); err == nil {
		t.Fatal("accepted oversized receipt file")
	}

	for i, raw := range []string{
		`{"a":{"key":"k","status":"bogus"}}`,
		`{"a":{"key":"k","status":"done"},"a":{"key":"k","status":"done"}}`,
		`{"a":{"key":"k","status":"done","status":"pending"}}`,
		"{\"a\":\"\xff\"}",
	} {
		p := filepath.Join(root, "case-"+string(rune('a'+i)))
		if err := os.MkdirAll(p, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(p, "write-receipts.json"), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(p); err == nil {
			t.Fatalf("accepted invalid receipts: %s", raw)
		}
	}
}

func TestOpenWriteStoreTopLevelKeysCaseSensitive(t *testing.T) {
	dir := t.TempDir()
	raw := `{"Abc":{"key":"k1","status":"done","text":"A"},"abc":{"key":"k2","status":"done","text":"a"}}`
	if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("top-level request ids must stay case-sensitive: %v", err)
	}
	if len(s.entries) != 2 {
		t.Fatalf("entries = %d, want 2 distinct case keys", len(s.entries))
	}
}

func TestRequestAndDraftIDValidation(t *testing.T) {
	if err := validRequestID(""); err == nil {
		t.Fatal("empty request id accepted")
	}
	if err := validRequestID(strings.Repeat("x", maxRequestIDBytes+1)); err == nil {
		t.Fatal("oversize request id accepted")
	}
	if err := validRequestID("bad\x00id"); err == nil {
		t.Fatal("control character accepted")
	}
	if err := validRequestID("good-id_1"); err != nil {
		t.Fatalf("valid id rejected: %v", err)
	}
	if err := validDraftID(strings.Repeat("d", maxDraftIDLen)); err != nil {
		t.Fatalf("draft at limit rejected: %v", err)
	}
	if err := validDraftID(strings.Repeat("d", maxDraftIDLen+1)); err == nil {
		t.Fatal("draft over UI prefix budget accepted")
	}
	id := favoriteRequestPrefix + strings.Repeat("d", maxDraftIDLen)
	if len(id) > maxRequestIDBytes || validRequestID(id) != nil {
		t.Fatalf("UI request id %d bytes invalid", len(id))
	}
}

// TestWriteStoreConcurrentPropertySeeded exercises the state machine with a
// bounded seeded schedule. Anti-vacuity counters prove every interesting
// case actually occurred.
func TestWriteStoreConcurrentPropertySeeded(t *testing.T) {
	const seeds = 10
	var totalCallers, totalWaiters, totalConflicts, totalCancels atomic.Int64
	var overlapSeeds atomic.Int64

	for seed := uint64(1); seed <= seeds; seed++ {
		rng := rand.New(rand.NewPCG(seed, seed*0x9e3779b97f4a7c15))
		dir := t.TempDir()
		s, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d open: %v", seed, err)
		}
		idCount := 2 + rng.IntN(3)
		ids := make([]string, idCount)
		callers := make([]int, idCount)
		started := make([]chan struct{}, idCount)
		fnCalls := make([]atomic.Int64, idCount)
		release := make(chan struct{})
		waitCh := make(chan struct{}, 256)
		var seedWaiters atomic.Int64
		s.onWait = func() {
			seedWaiters.Add(1)
			select {
			case waitCh <- struct{}{}:
			default:
			}
		}

		for i := range idCount {
			ids[i] = "prop-" + string(rune('a'+i))
			callers[i] = 1 + rng.IntN(4)
			started[i] = make(chan struct{}, 1)
		}

		outcomes := make(chan commitOutcome, 512)
		var wg sync.WaitGroup
		for i := range idCount {
			for range callers[i] {
				wg.Add(1)
				go func(i int) {
					defer wg.Done()
					text, replay, err := s.commitCtx(context.Background(), ids[i], "k-"+ids[i], func() (string, error) {
						fnCalls[i].Add(1)
						started[i] <- struct{}{}
						<-release
						return "result-" + ids[i], nil
					})
					outcomes <- commitOutcome{id: ids[i], text: text, replay: replay, err: err}
				}(i)
			}
		}

		for i := range idCount {
			select {
			case <-started[i]:
			case <-time.After(5 * time.Second):
				t.Fatalf("seed %d id %s leader never started", seed, ids[i])
			}
		}

		cancelCtx, cancel := context.WithCancel(context.Background())
		cancelDone := make(chan error, 1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := s.commitCtx(cancelCtx, ids[0], "k-"+ids[0], func() (string, error) {
				return "", nil
			})
			cancelDone <- err
		}()
		conflictDone := make(chan error, 1)
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, _, err := s.commitCtx(context.Background(), ids[1], "different-key", func() (string, error) {
				return "", nil
			})
			conflictDone <- err
		}()

		wantWaiters := 0
		for i := range idCount {
			wantWaiters += callers[i] - 1
		}
		deadline := time.Now().Add(500 * time.Millisecond)
		for seedWaiters.Load() < int64(wantWaiters) && time.Now().Before(deadline) {
			select {
			case <-waitCh:
			case <-time.After(time.Until(deadline)):
			}
		}
		select {
		case <-waitCh:
		case <-time.After(2 * time.Second):
			t.Fatalf("seed %d cancel follower did not attach", seed)
		}
		cancel()
		select {
		case err := <-cancelDone:
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("seed %d cancel err=%v", seed, err)
			}
			totalCancels.Add(1)
		case <-time.After(5 * time.Second):
			t.Fatalf("seed %d cancel follower hung", seed)
		}
		select {
		case err := <-conflictDone:
			if !errors.Is(err, errReceiptMismatch) {
				t.Fatalf("seed %d conflict err=%v", seed, err)
			}
			totalConflicts.Add(1)
		case <-time.After(5 * time.Second):
			t.Fatalf("seed %d conflict caller hung", seed)
		}

		if seedWaiters.Load() > 0 {
			overlapSeeds.Add(1)
		}
		totalWaiters.Add(seedWaiters.Load())
		close(release)
		wg.Wait()
		close(outcomes)

		launched := 0
		for i := range idCount {
			launched += callers[i]
			if got := fnCalls[i].Load(); got != 1 {
				t.Fatalf("seed %d id %s fn ran %d times", seed, ids[i], got)
			}
		}
		totalCallers.Add(int64(launched))
		for out := range outcomes {
			if out.err != nil {
				t.Fatalf("seed %d unexpected caller error: %v", seed, out.err)
			}
			if out.text != "result-"+out.id {
				t.Fatalf("seed %d id %s text %q", seed, out.id, out.text)
			}
		}

		reopened, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("seed %d reopen: %v", seed, err)
		}
		var reloadRuns atomic.Int64
		for i := range idCount {
			_, replay, err := reopened.commitCtx(context.Background(), ids[i], "k-"+ids[i], func() (string, error) {
				reloadRuns.Add(1)
				return "", nil
			})
			if err != nil || !replay {
				t.Fatalf("seed %d reload id %s err=%v replay=%v", seed, ids[i], err, replay)
			}
		}
		if reloadRuns.Load() != 0 {
			t.Fatalf("seed %d done receipts re-ran the write %d times", seed, reloadRuns.Load())
		}
	}

	if totalCallers.Load() < 20 {
		t.Fatalf("anti-vacuity: only %d callers", totalCallers.Load())
	}
	if totalWaiters.Load() == 0 {
		t.Fatal("anti-vacuity: no merged waiters observed")
	}
	if totalConflicts.Load() == 0 {
		t.Fatal("anti-vacuity: no conflict observed")
	}
	if totalCancels.Load() == 0 {
		t.Fatal("anti-vacuity: no cancellation observed")
	}
	if overlapSeeds.Load() < 3 {
		t.Fatalf("anti-vacuity: overlap in only %d seeds", overlapSeeds.Load())
	}
}

func bytesRepeat(b byte, n int) []byte {
	out := make([]byte, n)
	for i := range out {
		out[i] = b
	}
	return out
}
