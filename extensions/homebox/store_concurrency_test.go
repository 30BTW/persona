package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

type commitResult struct {
	text     string
	replayed bool
	err      error
}

func waitCommit(t *testing.T, ch <-chan commitResult, what string) commitResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not finish while another request was blocked", what)
		return commitResult{}
	}
}

func TestCommitAllowsIndependentIDsAndImmediateKeyConflict(t *testing.T) {
	s, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	leaderDone := make(chan struct{})
	var once sync.Once
	t.Cleanup(func() { once.Do(func() { close(release) }); <-leaderDone })

	go func() {
		defer close(leaderDone)
		_, _, _ = s.commitCtx(context.Background(), "leader-id", "leader-key", func(context.Context) (string, error) {
			close(started)
			<-release
			return "leader", nil
		})
	}()
	<-started

	other := make(chan commitResult, 1)
	go func() {
		text, replayed, err := s.commitCtx(context.Background(), "other-id", "other-key", func(context.Context) (string, error) {
			return "other", nil
		})
		other <- commitResult{text, replayed, err}
	}()
	r := waitCommit(t, other, "independent request")
	if r.err != nil || r.text != "other" || r.replayed {
		t.Fatalf("independent request=%+v", r)
	}

	conflict := make(chan commitResult, 1)
	var conflictRan atomic.Bool
	go func() {
		_, _, err := s.commitCtx(context.Background(), "leader-id", "different-key", func(context.Context) (string, error) {
			conflictRan.Store(true)
			return "", errors.New("conflicting write ran")
		})
		conflict <- commitResult{err: err}
	}()
	r = waitCommit(t, conflict, "in-flight key conflict")
	if r.err == nil || !strings.Contains(r.err.Error(), "different") {
		t.Fatalf("conflict err=%v", r.err)
	}
	if conflictRan.Load() {
		t.Fatal("conflicting write executed")
	}

	once.Do(func() { close(release) })
}

func TestCommitSameKeyWaitersShareOneExecutionAndCancelOnlyWaits(t *testing.T) {
	s, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	waiterEntered := make(chan struct{}, 4)
	s.onWait = func(string) { waiterEntered <- struct{}{} }
	var calls atomic.Int32

	leaderDone := make(chan struct{})
	go func() {
		defer close(leaderDone)
		_, _, _ = s.commitCtx(context.Background(), "same-id", "same-key", func(context.Context) (string, error) {
			calls.Add(1)
			close(started)
			<-release
			return "shared", nil
		})
	}()
	<-started

	// A canceled waiter must stop waiting without touching the write.
	var waiterRan atomic.Bool
	ctx, cancel := context.WithCancel(context.Background())
	canceled := make(chan commitResult, 1)
	go func() {
		text, replayed, err := s.commitCtx(ctx, "same-id", "same-key", func(context.Context) (string, error) {
			waiterRan.Store(true)
			return "", errors.New("waiter ran the write")
		})
		canceled <- commitResult{text, replayed, err}
	}()
	<-waiterEntered
	cancel()
	r := waitCommit(t, canceled, "canceled waiter")
	if !errors.Is(r.err, context.Canceled) || r.replayed {
		t.Fatalf("canceled waiter=%+v", r)
	}

	// A second, patient waiter shares the single leader execution.
	patient := make(chan commitResult, 1)
	go func() {
		text, replayed, err := s.commitCtx(context.Background(), "same-id", "same-key", func(context.Context) (string, error) {
			waiterRan.Store(true)
			return "", errors.New("waiter ran the write")
		})
		patient <- commitResult{text, replayed, err}
	}()
	<-waiterEntered

	close(release)
	pr := waitCommit(t, patient, "patient waiter")
	if pr.err != nil || pr.text != "shared" || !pr.replayed {
		t.Fatalf("patient waiter=%+v", pr)
	}
	<-leaderDone
	if got := calls.Load(); got != 1 || waiterRan.Load() {
		t.Fatalf("write calls=%d waiterRan=%v, want 1 leader write and no waiter write", got, waiterRan.Load())
	}
}

func TestCommitTerminalWriteFailureRollsBackToPending(t *testing.T) {
	dir := t.TempDir()
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	var writes atomic.Int32
	s.writeFn = func(path string, data []byte) error {
		if writes.Add(1) == 2 {
			return errors.New("terminal disk failure")
		}
		return os.WriteFile(path, data, 0o600)
	}
	_, _, err = s.commitCtx(context.Background(), "rollback-id", "k", func(context.Context) (string, error) {
		return "done remotely", nil
	})
	if err == nil || !strings.Contains(err.Error(), "may have completed") {
		t.Fatalf("terminal failure err=%v", err)
	}
	s.mu.Lock()
	got := s.entries["rollback-id"]
	s.mu.Unlock()
	if got.Status != "pending" {
		t.Fatalf("status=%q, want pending", got.Status)
	}
	// A retry is blocked as unknown outcome rather than re-running the write.
	var retryRan atomic.Bool
	_, _, err = s.commitCtx(context.Background(), "rollback-id", "k", func(context.Context) (string, error) {
		retryRan.Store(true)
		return "", errors.New("retry ran the write")
	})
	if err == nil || !strings.Contains(err.Error(), "inspect") {
		t.Fatalf("pending retry err=%v", err)
	}
	if retryRan.Load() {
		t.Fatal("pending receipt retried the external write")
	}
}

func TestCommitRecoversPanicAndWakesWaiter(t *testing.T) {
	s, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	done := make(chan commitResult, 1)
	go func() {
		text, replayed, err := s.commitCtx(context.Background(), "panic-id", "k", func(context.Context) (string, error) {
			close(started)
			<-release
			panic("boom")
		})
		done <- commitResult{text, replayed, err}
	}()
	<-started
	close(release)
	r := waitCommit(t, done, "panic leader")
	if r.err == nil || !strings.Contains(r.err.Error(), "inspect") {
		t.Fatalf("panic result=%+v", r)
	}
	s.mu.Lock()
	_, inflight := s.inflight["panic-id"]
	status := s.entries["panic-id"].Status
	s.mu.Unlock()
	if inflight {
		t.Fatal("inflight not cleared after panic")
	}
	if status != "pending" {
		t.Fatalf("status=%q, want pending", status)
	}
}

func TestDraftIDPrefixLeavesRequestIDHeadroom(t *testing.T) {
	if maxDraftIDLen != maxRequestIDBytes-len(uiCreatePrefix) {
		t.Fatalf("maxDraftIDLen=%d", maxDraftIDLen)
	}
	if !validDraftID(strings.Repeat("d", maxDraftIDLen)) {
		t.Fatal("largest valid draft id rejected")
	}
	if validDraftID(strings.Repeat("d", maxDraftIDLen+1)) {
		t.Fatal("draft id too long accepted")
	}
	if validDraftID("has space") {
		t.Fatal("draft id with whitespace accepted")
	}
	if validDraftID("bad\u202eid") || validDraftID("bad\u061cid") {
		t.Fatal("draft id with bidirectional control accepted")
	}
}
