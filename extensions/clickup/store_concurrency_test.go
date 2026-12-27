package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type storeOutcome struct {
	text string
	err  error
}

func waitStoreOutcome(t *testing.T, ch <-chan storeOutcome) storeOutcome {
	t.Helper()
	select {
	case out := <-ch:
		return out
	case <-time.After(5 * time.Second):
		t.Fatal("write store operation did not finish")
		return storeOutcome{}
	}
}

func TestWriteStoreSingleflightWaitsAndReusesFirstResult(t *testing.T) {
	s := newWriteStore("")
	entered := make(chan struct{})
	release := make(chan struct{})
	joined := make(chan struct{}, 2)
	s.onWait = func(string) { joined <- struct{}{} }
	var calls atomic.Int32
	leader := make(chan storeOutcome, 1)
	go func() {
		text, err := s.commitContext(t.Context(), "same-request", "same-key", func() (string, error) {
			calls.Add(1)
			close(entered)
			<-release
			return "first-result", nil
		})
		leader <- storeOutcome{text: text, err: err}
	}()
	<-entered

	if _, err := s.commitContext(t.Context(), "same-request", "different-key", func() (string, error) {
		t.Fatal("mismatched duplicate executed")
		return "", nil
	}); !errors.Is(err, errReceiptMismatch) {
		t.Fatalf("mismatched in-flight key returned %v", err)
	}

	cancelCtx, cancelWaiter := context.WithCancel(t.Context())
	cancelled := make(chan storeOutcome, 1)
	go func() {
		text, err := s.commitContext(cancelCtx, "same-request", "same-key", func() (string, error) {
			return "", errors.New("cancelled waiter executed")
		})
		cancelled <- storeOutcome{text: text, err: err}
	}()
	<-joined
	cancelWaiter()
	if out := waitStoreOutcome(t, cancelled); !errors.Is(out.err, context.Canceled) {
		t.Fatalf("cancelled waiter returned %v", out.err)
	}

	waiter := make(chan storeOutcome, 1)
	go func() {
		text, err := s.commitContext(t.Context(), "same-request", "same-key", func() (string, error) {
			return "", errors.New("duplicate waiter executed")
		})
		waiter <- storeOutcome{text: text, err: err}
	}()
	<-joined
	close(release)
	for name, ch := range map[string]<-chan storeOutcome{"leader": leader, "waiter": waiter} {
		out := waitStoreOutcome(t, ch)
		if out.err != nil || out.text != "first-result" {
			t.Fatalf("%s received (%q, %v)", name, out.text, out.err)
		}
	}
	if calls.Load() != 1 {
		t.Fatalf("write ran %d times", calls.Load())
	}
	text, err := s.commitContext(t.Context(), "same-request", "same-key", func() (string, error) {
		t.Fatal("persisted replay executed")
		return "", nil
	})
	if err != nil || text != "first-result" || len(s.inflight) != 0 {
		t.Fatalf("replay=(%q, %v), inflight=%d", text, err, len(s.inflight))
	}
}

func TestWriteStoreLeaderCancellationKeepsIndependentResult(t *testing.T) {
	s := newWriteStore("")
	entered := make(chan struct{})
	release := make(chan struct{})
	joined := make(chan struct{}, 1)
	s.onWait = func(string) { joined <- struct{}{} }
	leaderCtx, cancelLeader := context.WithCancel(t.Context())
	leader := make(chan storeOutcome, 1)
	go func() {
		text, err := s.commitContext(leaderCtx, "cancel-leader", "key", func() (string, error) {
			close(entered)
			<-release // deliberately outlive the leader's cancellation
			return "eventual-result", nil
		})
		leader <- storeOutcome{text: text, err: err}
	}()
	<-entered
	waiter := make(chan storeOutcome, 1)
	go func() {
		text, err := s.commitContext(t.Context(), "cancel-leader", "key", func() (string, error) {
			return "", errors.New("waiter started a second write")
		})
		waiter <- storeOutcome{text: text, err: err}
	}()
	<-joined
	cancelLeader()
	if out := waitStoreOutcome(t, leader); !errors.Is(out.err, context.Canceled) {
		t.Fatalf("cancelled leader returned %v", out.err)
	}
	close(release)
	if out := waitStoreOutcome(t, waiter); out.err != nil || out.text != "eventual-result" {
		t.Fatalf("waiter lost the independent result: %+v", out)
	}
}

func TestWriteStoreRecoversWritePanic(t *testing.T) {
	s := newWriteStore("")
	_, err := s.commitContext(t.Context(), "panic-request", "key", func() (string, error) {
		panic("synthetic write panic")
	})
	if !errors.Is(err, errInflightAborted) {
		t.Fatalf("panic returned %v", err)
	}
	if len(s.inflight) != 0 || s.entries["panic-request"].Status != "pending" {
		t.Fatalf("panic left inconsistent state: %+v", s)
	}
	called := false
	_, err = s.commitContext(t.Context(), "panic-request", "key", func() (string, error) {
		called = true
		return "", nil
	})
	if !errors.Is(err, errUnknownOutcome) || called {
		t.Fatalf("panic outcome was retried: err=%v called=%v", err, called)
	}
}

func TestWriteStoreInjectedPersistenceFailures(t *testing.T) {
	t.Run("first write rolls back and can retry", func(t *testing.T) {
		dir := t.TempDir()
		s, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		s.writeFn = func(string, []byte) error { return errors.New("injected reserve failure") }
		called := false
		if _, err := s.commitContext(t.Context(), "reserve-failure", "key", func() (string, error) {
			called = true
			return "", nil
		}); err == nil || called || len(s.entries) != 0 {
			t.Fatalf("reserve failure: err=%v called=%v entries=%v", err, called, s.entries)
		}
		s.writeFn = func(path string, data []byte) error { return pluginkit.WriteFileAtomic(path, data, 0o600) }
		text, err := s.commitContext(t.Context(), "reserve-failure", "key", func() (string, error) {
			return "stored", nil
		})
		if err != nil || text != "stored" {
			t.Fatalf("retry after reserve failure=(%q, %v)", text, err)
		}
	})

	t.Run("final write restores pending in memory and on disk", func(t *testing.T) {
		dir := t.TempDir()
		s, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		var writes int
		s.writeFn = func(path string, data []byte) error {
			writes++
			if writes == 2 {
				return errors.New("injected final failure")
			}
			return pluginkit.WriteFileAtomic(path, data, 0o600)
		}
		_, err = s.commitContext(t.Context(), "final-failure", "key", func() (string, error) {
			return "remote-done", nil
		})
		if err == nil || s.entries["final-failure"].Status != "pending" {
			t.Fatalf("final failure: err=%v receipt=%+v", err, s.entries["final-failure"])
		}
		reloaded, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		if got := reloaded.entries["final-failure"]; got.Status != "pending" || got.Text != "" {
			t.Fatalf("disk receipt differs after rollback: %+v", got)
		}
		called := false
		_, err = s.commitContext(t.Context(), "final-failure", "key", func() (string, error) {
			called = true
			return "", nil
		})
		if !errors.Is(err, errUnknownOutcome) || called {
			t.Fatalf("pending receipt replayed as a new write: err=%v called=%v", err, called)
		}
	})
}

func TestWriteStoreStrictStartupAndCaseSensitiveIDs(t *testing.T) {
	for name, raw := range map[string]string{
		"non-object":       `null`,
		"trailing":         `{ } { }`,
		"duplicate-top":    `{"id":{"key":"a","status":"done"},"id":{"key":"b","status":"done"}}`,
		"duplicate-nested": `{"id":{"key":"a","status":"done","STATUS":"pending"}}`,
		"empty-key":        `{"id":{"key":"","status":"done"}}`,
		"bad-request-id":   `{"id\n":{"key":"a","status":"done"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := openWriteStore(dir); err == nil {
				t.Fatalf("accepted invalid receipt JSON: %s", raw)
			}
		})
	}

	t.Run("top-level IDs remain case-sensitive", func(t *testing.T) {
		dir := t.TempDir()
		entries := map[string]writeReceipt{
			"Req-A": {Key: "upper", Status: "done", Text: "one"},
			"req-a": {Key: "lower", Status: "done", Text: "two"},
		}
		raw, err := json.Marshal(entries)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), raw, 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := openWriteStore(dir)
		if err != nil || len(s.entries) != 2 || s.entries["Req-A"].Text != "one" || s.entries["req-a"].Text != "two" {
			t.Fatalf("case-distinct receipt IDs did not round-trip: %+v, %v", s.entries, err)
		}
	})

	t.Run("oversized file is rejected before decoding", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "write-receipts.json")
		f, err := os.Create(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(maxReceiptFile + 1); err != nil {
			_ = f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("accepted oversized receipt file")
		}
	})
}

func TestConcurrentClientSwapAndHandlers(t *testing.T) {
	f := newFakeClickUp(t)
	a := f.app()
	start := make(chan struct{})
	var wg sync.WaitGroup
	for worker := range 6 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for iteration := range 30 {
				if worker == 0 {
					next := newClient(f.srv.URL, testToken)
					a.mu.Lock()
					a.client, a.receipts = next, newWriteStore("")
					a.timezone = "UTC"
					a.mu.Unlock()
					continue
				}
				if (worker+iteration)%2 == 0 {
					_, _ = a.callTool(t.Context(), "clickup_task", json.RawMessage(`{"task_id":"task-1"}`))
				} else {
					_, _ = a.page(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}, pageState{Mode: "tasks", TeamID: "team-1"})
				}
			}
		}()
	}
	close(start)
	wg.Wait()
}

func TestRequestAndDraftIDValidation(t *testing.T) {
	for _, id := range []string{"", " ", strings.Repeat("x", maxRequestIDBytes+1), " leading", "trailing ", "line\nbreak", "bidi‮"} {
		if validRequestID(id) {
			t.Errorf("validRequestID accepted %q", id)
		}
	}
	if !validRequestID("Case-Sensitive-Request-1") || !validDraftID(strings.Repeat("d", maxDraftIDBytes)) {
		t.Fatal("valid bounded identifiers were rejected")
	}
	if validDraftID(strings.Repeat("d", maxDraftIDBytes+1)) || validDraftID("has space") {
		t.Fatal("invalid draft identifier was accepted")
	}
}
