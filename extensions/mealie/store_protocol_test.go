package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func waitOutcome(t *testing.T, ch <-chan writeOutcome, what string) writeOutcome {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not finish", what)
		return writeOutcome{}
	}
}

// waitInflightDrained blocks until the leader's terminal write has finished
// and the marker was removed, so test TempDir cleanup cannot race the writer.
func waitInflightDrained(t *testing.T, s *writeStore, id string) {
	t.Helper()
	deadline := time.After(5 * time.Second)
	for {
		s.mu.Lock()
		f := s.inflight[id]
		s.mu.Unlock()
		if f == nil {
			return
		}
		select {
		case <-f.done:
		case <-deadline:
			t.Fatalf("inflight write %q did not drain", id)
		}
	}
}

func TestHardeningWaiterCancellationDoesNotStopLeader(t *testing.T) {
	s, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	waiters := make(chan string, 2)
	s.onWait = func(id string) { waiters <- id }

	leaderDone := make(chan writeOutcome, 1)
	go func() {
		text, replayed, err := s.commitCtx(context.Background(), "wait-id", "k", func() (string, error) {
			close(started)
			<-release
			return "done", nil
		})
		leaderDone <- writeOutcome{text, replayed, err}
	}()
	<-started

	ctx, cancel := context.WithCancel(context.Background())
	waiterDone := make(chan writeOutcome, 1)
	var waiterRan atomic.Bool
	go func() {
		text, replayed, err := s.commitCtx(ctx, "wait-id", "k", func() (string, error) {
			waiterRan.Store(true)
			return "", nil
		})
		waiterDone <- writeOutcome{text, replayed, err}
	}()
	if id := <-waiters; id != "wait-id" {
		t.Fatalf("onWait id=%q", id)
	}
	cancel()
	got := waitOutcome(t, waiterDone, "canceled waiter")
	if waiterRan.Load() {
		t.Fatal("waiter ran the external write")
	}
	if !errors.Is(got.err, context.Canceled) || got.replayed {
		t.Fatalf("canceled waiter=%+v", got)
	}

	close(release)
	leader := waitOutcome(t, leaderDone, "leader")
	if leader.err != nil || leader.replayed || leader.text != "done" {
		t.Fatalf("leader=%+v", leader)
	}
	text, replayed, err := s.commitCtx(context.Background(), "wait-id", "k", func() (string, error) {
		t.Fatal("post-cancel replay ran write")
		return "", nil
	})
	if err != nil || !replayed || text != "done" {
		t.Fatalf("replay after cancel=(%q,%v,%v)", text, replayed, err)
	}
}

func TestHardeningPanicWakesConcurrentWaiter(t *testing.T) {
	s, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	var calls int32

	leaderDone := make(chan writeOutcome, 1)
	go func() {
		text, replayed, err := s.commitCtx(context.Background(), "panic-id", "k", func() (string, error) {
			atomic.AddInt32(&calls, 1)
			close(started)
			<-release
			panic("boom")
		})
		leaderDone <- writeOutcome{text, replayed, err}
	}()
	<-started

	waiterDone := make(chan writeOutcome, 1)
	go func() {
		text, replayed, err := s.commitCtx(context.Background(), "panic-id", "k", func() (string, error) {
			atomic.AddInt32(&calls, 1)
			return "", nil
		})
		waiterDone <- writeOutcome{text, replayed, err}
	}()

	close(release)
	for _, ch := range []chan writeOutcome{leaderDone, waiterDone} {
		r := waitOutcome(t, ch, "panic")
		if r.err == nil || !strings.Contains(r.err.Error(), "inspect") {
			t.Fatalf("panic outcome=%+v", r)
		}
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Fatalf("write calls=%d, want 1", got)
	}
}

func TestHardeningCanceledContextBeforePendingWritesNothing(t *testing.T) {
	dir := t.TempDir()
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	var ran bool
	_, _, err = s.commitCtx(ctx, "canceled-id", "k", func() (string, error) {
		ran = true
		return "x", nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err=%v, want context.Canceled", err)
	}
	if ran {
		t.Fatal("write ran after cancel")
	}
	s.mu.Lock()
	n := len(s.entries)
	s.mu.Unlock()
	if n != 0 {
		t.Fatalf("entries=%d, want 0", n)
	}
	if _, err := os.Stat(filepath.Join(dir, "write-receipts.json")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("receipt file should not exist, err=%v", err)
	}
}

func TestHardeningDigestKeyAndLegacyPlaintext(t *testing.T) {
	dir := t.TempDir()
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	longKey := strings.Repeat("x", 200000)
	text, replayed, err := s.commitCtx(context.Background(), "long-key", longKey, func() (string, error) {
		return "long result", nil
	})
	if err != nil || replayed || text != "long result" {
		t.Fatalf("commit=(%q,%v,%v)", text, replayed, err)
	}
	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if key := reloaded.entries["long-key"].Key; !strings.HasPrefix(key, "sha256:") || len(key) > 80 {
		t.Fatalf("persisted key not bounded digest: len=%d", len(key))
	}
	text, replayed, err = reloaded.commitCtx(context.Background(), "long-key", longKey, func() (string, error) {
		t.Fatal("digest receipt re-ran write")
		return "", nil
	})
	if err != nil || !replayed || text != "long result" {
		t.Fatalf("digest replay=(%q,%v,%v)", text, replayed, err)
	}

	legacyDir := t.TempDir()
	ls, err := openWriteStore(legacyDir)
	if err != nil {
		t.Fatal(err)
	}
	legacyKey := strings.Repeat("legacy-", 1000)
	ls.entries["legacy"] = writeReceipt{Key: legacyKey, Status: "done", Text: "legacy text"}
	if err := ls.write(); err != nil {
		t.Fatal(err)
	}
	loaded, err := openWriteStore(legacyDir)
	if err != nil {
		t.Fatal(err)
	}
	text, replayed, err = loaded.commitCtx(context.Background(), "legacy", legacyKey, func() (string, error) {
		t.Fatal("legacy receipt re-ran write")
		return "", nil
	})
	if err != nil || !replayed || text != "legacy text" {
		t.Fatalf("legacy replay=(%q,%v,%v)", text, replayed, err)
	}
}

func TestHardeningOpenStoreRejectsMalformedReceipts(t *testing.T) {
	cases := map[string]string{
		"unknown field": `{"id":{"key":"k","status":"done","started_at":"2026-01-01T00:00:00Z","bogus":1}}`,
		"folded key":    `{"id":{"key":"k","Key":"k","status":"done","started_at":"2026-01-01T00:00:00Z"}}`,
		"duplicate id":  `{"id":{"key":"k","status":"done","started_at":"2026-01-01T00:00:00Z"},"id":{"key":"k2","status":"pending"}}`,
		"bad status":    `{"id":{"key":"k","status":"maybe","started_at":"2026-01-01T00:00:00Z"}}`,
	}
	for name, raw := range cases {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatalf("%s: accepted malformed receipt file", name)
		}
	}

	// Oversized file.
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), make([]byte, maxReceiptBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("oversized receipt file accepted")
	}

	// Symlinked receipt file.
	dir = t.TempDir()
	real := filepath.Join(dir, "real.json")
	if err := os.WriteFile(real, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(dir, "write-receipts.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("symlinked receipt file accepted")
	}

	// Top-level ids are case-sensitive: Req and req are distinct keys.
	dir = t.TempDir()
	raw := `{"Req":{"key":"a","status":"done","started_at":"2026-01-01T00:00:00Z"},"req":{"key":"b","status":"done","started_at":"2026-01-01T00:00:00Z"}}`
	if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("case-sensitive distinct keys rejected: %v", err)
	}
	if len(s.entries) != 2 {
		t.Fatalf("entries=%d, want 2 case-sensitive keys", len(s.entries))
	}
}

func TestHardeningWriteFailureInjectionRollsBack(t *testing.T) {
	dir := t.TempDir()
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	var calls int32
	s.writeFn = func(path string, data []byte) error {
		if atomic.AddInt32(&calls, 1) == 2 {
			return errors.New("injected disk failure")
		}
		return os.WriteFile(path, data, 0o600)
	}
	_, _, err = s.commitCtx(context.Background(), "rollback", "k", func() (string, error) {
		return "external result", nil
	})
	if err == nil || !strings.Contains(err.Error(), "may have completed") {
		t.Fatalf("terminal write failure err=%v", err)
	}
	s.mu.Lock()
	got := s.entries["rollback"]
	s.mu.Unlock()
	if got.Status != "pending" {
		t.Fatalf("status=%q, want pending rollback", got.Status)
	}

	// Pending persistence failure must not run the write and must not retain id.
	s2, err := openWriteStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s2.writeFn = func(string, []byte) error { return errors.New("disk down") }
	var ran bool
	_, _, err = s2.commitCtx(context.Background(), "never", "k", func() (string, error) {
		ran = true
		return "x", nil
	})
	if err == nil {
		t.Fatal("pending write failure not reported")
	}
	if ran {
		t.Fatal("remote write ran after pending persistence failed")
	}
	s2.mu.Lock()
	n := len(s2.entries)
	s2.mu.Unlock()
	if n != 0 {
		t.Fatalf("entries=%d, want 0 after pending failure", n)
	}
}

func TestHardeningRecordGenerationFence(t *testing.T) {
	dir := t.TempDir()
	a := newApp()
	in := mealieInitParams(t, dir, "https://mealie.example.com", testToken)
	if _, err := a.init(context.Background(), in, nil); err != nil {
		t.Fatal(err)
	}
	_, _, _, gen := a.snapshot()
	a.record(gen, nil)
	if _, ok := a.status()["last_sync"]; !ok {
		t.Fatal("current generation success not recorded")
	}
	if _, err := a.init(context.Background(), in, nil); err != nil {
		t.Fatal(err)
	}
	a.record(gen, errors.New("late result from old generation"))
	if _, ok := a.status()["error"]; ok {
		t.Fatal("stale generation published an error")
	}
	if _, ok := a.status()["last_sync"]; ok {
		t.Fatal("stale generation published last_sync")
	}
	_, _, _, newGen := a.snapshot()
	a.record(newGen, context.Canceled)
	if _, ok := a.status()["error"]; ok {
		t.Fatal("canceled error recorded")
	}
}
