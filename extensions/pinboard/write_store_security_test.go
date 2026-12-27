package main

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestStoreWaiterCancelOnlyEndsItsWait(t *testing.T) {
	store := newWriteStore("")
	entered := make(chan struct{}, 1)
	release := make(chan struct{})
	waited := make(chan struct{}, 4)
	store.onWait = func() { waited <- struct{}{} }
	var calls atomic.Int32
	var wrongWrite atomic.Bool

	leaderDone := make(chan error, 1)
	go func() {
		_, _, err := store.commitCtx(context.Background(), "w1", "k", func() (string, error) {
			calls.Add(1)
			entered <- struct{}{}
			<-release
			return "leader", nil
		})
		leaderDone <- err
	}()
	<-entered

	waiterCtx, cancelWaiter := context.WithCancel(context.Background())
	waiterDone := make(chan error, 1)
	go func() {
		_, _, err := store.commitCtx(waiterCtx, "w1", "k", func() (string, error) {
			wrongWrite.Store(true)
			return "", nil
		})
		waiterDone <- err
	}()
	<-waited
	cancelWaiter()
	select {
	case err := <-waiterDone:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled waiter err=%v want Canceled", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiter did not return on its own cancellation")
	}

	secondDone := make(chan string, 1)
	go func() {
		text, replayed, err := store.commitCtx(context.Background(), "w1", "k", func() (string, error) {
			wrongWrite.Store(true)
			return "", nil
		})
		if err != nil {
			t.Errorf("second waiter: %v", err)
		} else if !replayed || text != "leader" {
			t.Errorf("second waiter text=%q replayed=%v", text, replayed)
		}
		secondDone <- text
	}()
	<-waited
	close(release)
	select {
	case <-secondDone:
	case <-time.After(2 * time.Second):
		t.Fatal("surviving waiter did not receive the shared result")
	}
	select {
	case err := <-leaderDone:
		if err != nil {
			t.Fatalf("leader err=%v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("leader did not finish")
	}
	if wrongWrite.Load() {
		t.Fatal("a waiter executed the write closure")
	}
	if calls.Load() != 1 {
		t.Fatalf("external writes=%d want 1", calls.Load())
	}
}

func TestStoreDonePersistFailureRollsMemoryToPending(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	var writes atomic.Int32
	store.writeFn = func(path string, data []byte) error {
		if writes.Add(1) == 2 {
			return errors.New("injected done-write failure")
		}
		return os.WriteFile(path, data, 0o600)
	}
	_, _, err = store.commitCtx(context.Background(), "rb", "k", func() (string, error) {
		return "ok", nil
	})
	if err == nil || !strings.Contains(err.Error(), "may have completed") {
		t.Fatalf("want done-persist failure, got %v", err)
	}
	store.mu.Lock()
	got := store.entries["rb"]
	store.mu.Unlock()
	if got.Status != "pending" {
		t.Fatalf("memory status=%q want pending", got.Status)
	}
	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	if disk := reloaded.entries["rb"]; disk.Status != "pending" || disk.Text != "" {
		t.Fatalf("disk receipt=%+v want pending without text", disk)
	}
}

func TestStoreDigestKeysAndLegacyPlaintextMatch(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	plain := "pinboard_add:" + `{"url":"https://example.com/a","title":"T"}`
	if _, _, err := store.commitCtx(context.Background(), "d1", plain, func() (string, error) {
		return "done", nil
	}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(dir, "write-receipts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"sha256:`) {
		t.Fatalf("new key not digested: %s", data)
	}

	legacy := map[string]writeReceipt{
		"legacy-1": {Key: plain, Status: "done", Text: "old result"},
	}
	raw, _ := json.Marshal(legacy)
	if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	legacyStore, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("legacy plaintext key rejected: %v", err)
	}
	calls := 0
	text, replayed, err := legacyStore.commitCtx(context.Background(), "legacy-1", plain, func() (string, error) {
		calls++
		return "new", nil
	})
	if err != nil || !replayed || text != "old result" || calls != 0 {
		t.Fatalf("legacy replay text=%q replayed=%v err=%v calls=%d", text, replayed, err, calls)
	}
	if _, _, err := legacyStore.commitCtx(context.Background(), "legacy-1", plain+"changed", func() (string, error) {
		t.Fatal("mismatch must not run fn")
		return "", nil
	}); err == nil {
		t.Fatal("legacy key mismatch accepted")
	}
}

func TestIdentifierValidation(t *testing.T) {
	badIDs := []string{"", " ", "a b", "a\tb", "a\x00b", "e\u202e", "e\u200e", "e\u200f", "e\u061c", "e\u202a", "e\u2066", strings.Repeat("x", 129)}
	for _, id := range badIDs {
		if err := validRequestID(id); err == nil {
			t.Fatalf("request id %q accepted", id)
		}
	}
	if err := validRequestID("ui-create:draft-1"); err != nil {
		t.Fatalf("valid request id rejected: %v", err)
	}
	badDrafts := []string{"", " ", "a b", "\u202e", strings.Repeat("d", maxDraftIDLen+1)}
	for _, id := range badDrafts {
		if err := validDraftID(id); err == nil {
			t.Fatalf("draft id %q accepted", id)
		}
	}
	if err := validDraftID(strings.Repeat("d", maxDraftIDLen)); err != nil {
		t.Fatalf("boundary draft rejected: %v", err)
	}
}

func TestConnectorStrictEnvelopeAndRequestID(t *testing.T) {
	a := newApp()
	a.client = newClient("https://api.pinboard.in/v1", testToken)
	baseArgs := `{"url":"https://example.com/a","title":"T"}`

	if _, err := a.connector(context.Background(), "actions.do",
		json.RawMessage(`{"name":"pinboard_add","request_id":"bad\u202e","args":`+baseArgs+`}`)); err == nil {
		t.Fatal("BiDi request id accepted")
	}

	if _, err := a.connector(context.Background(), "actions.do",
		json.RawMessage(`{"name":"pinboard_add","requestid":"x","args":`+baseArgs+`}`)); err == nil {
		t.Fatal("misspelled known envelope key accepted")
	}

	if _, err := a.connector(context.Background(), "actions.do",
		json.RawMessage(`{"name":"pinboard_add","request_id":"x","request_id":"y","args":`+baseArgs+`}`)); err == nil {
		t.Fatal("duplicate envelope key accepted")
	}

	// Empty and null envelopes are allowed for methods that need no params.
	for _, raw := range []json.RawMessage{nil, json.RawMessage(`null`), json.RawMessage(``)} {
		if _, err := a.connector(context.Background(), "status", raw); err != nil {
			t.Fatalf("empty/null envelope rejected: %v", err)
		}
	}
}

func TestRedactionScansRawBytesAndStatus(t *testing.T) {
	secret := "user:s3cr3t"
	message := `Get "https://api.pinboard.in/v1/posts/all?auth_token=user%3As3cr3t&format=json": ` +
		`proxy https://user:p@ssw0rd@proxy.example:8080/x` +
		` Authorization: Bearer ` + secret + ` Proxy-Authorization: Basic Zm9v`
	out := redactNetworkError(message, secret)
	for _, leak := range []string{secret, "user%3As3cr3t", "p@ssw0rd", "Zm9v"} {
		if strings.Contains(out, leak) {
			t.Fatalf("secret %q leaked into redacted message: %s", leak, out)
		}
	}
	if !strings.Contains(out, "proxy.example:8080") {
		t.Fatalf("host should be preserved: %s", out)
	}

	a := &app{client: newClient("https://api.pinboard.in/v1", secret), receipts: newWriteStore("")}
	a.record(a.client, errors.New("transport failed for "+secret))
	st := a.status()
	if errText, _ := st["error"].(string); strings.Contains(errText, secret) {
		t.Fatalf("status error leaked token: %q", errText)
	}
	if runeLen := len([]rune(st["error"].(string))); runeLen > 200 {
		t.Fatalf("status error length=%d > 200", runeLen)
	}
}

func TestRecordIgnoresReplacedClientGeneration(t *testing.T) {
	c1 := newClient("https://api.pinboard.in/v1", "user:one")
	c2 := newClient("https://api.pinboard.in/v1", "user:two")
	a := &app{client: c1, receipts: newWriteStore("")}
	a.install(c2, nil, nil)

	a.record(c1, errors.New("late error from old client"))
	a.mu.RLock()
	lastErr := a.lastErr
	lastOK := a.lastOK
	a.mu.RUnlock()
	if lastErr != nil || !lastOK.IsZero() {
		t.Fatalf("stale client write-back changed state: err=%v ok=%v", lastErr, lastOK)
	}

	a.record(c2, nil)
	a.mu.RLock()
	lastOK = a.lastOK
	a.mu.RUnlock()
	if lastOK.IsZero() {
		t.Fatal("current client success was not recorded")
	}
}
