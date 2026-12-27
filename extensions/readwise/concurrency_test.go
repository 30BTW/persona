package main

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

type commitResult struct {
	text string
	err  error
}

func waitCommitResult(t *testing.T, ch <-chan commitResult, what string) commitResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatalf("%s did not finish while another request was blocked", what)
		return commitResult{}
	}
}

func TestWriteStoreAllowsIndependentIDsAndImmediateKeyConflict(t *testing.T) {
	dir := t.TempDir()
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	leader := make(chan commitResult, 1)
	leaderDone := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() {
		releaseOnce.Do(func() { close(release) })
		<-leaderDone
	})

	go func() {
		defer close(leaderDone)
		text, err := s.commit("leader-id", "leader-key", func() (string, error) {
			close(started)
			<-release
			return "leader result", nil
		})
		leader <- commitResult{text, err}
	}()
	<-started

	other := make(chan commitResult, 1)
	go func() {
		text, err := s.commit("other-id", "other-key", func() (string, error) {
			return "other result", nil
		})
		other <- commitResult{text, err}
	}()
	if r := waitCommitResult(t, other, "independent request"); r.err != nil || r.text != "other result" {
		t.Fatalf("independent request result = %+v", r)
	}

	conflict := make(chan commitResult, 1)
	go func() {
		text, err := s.commit("leader-id", "different-key", func() (string, error) {
			return "should not run", nil
		})
		conflict <- commitResult{text, err}
	}()
	r := waitCommitResult(t, conflict, "in-flight key conflict")
	if r.err == nil || !strings.Contains(r.err.Error(), "different") {
		t.Fatalf("in-flight key conflict = %+v", r)
	}

	releaseOnce.Do(func() { close(release) })
	lr := <-leader
	if lr.err != nil || lr.text != "leader result" {
		t.Fatalf("leader result = %+v", lr)
	}
}

func TestWriteStoreSameKeyWaitersShareOneExecution(t *testing.T) {
	dir := t.TempDir()
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	started := make(chan struct{})
	release := make(chan struct{})
	leader := make(chan commitResult, 1)
	leaderDone := make(chan struct{})
	var releaseOnce sync.Once
	t.Cleanup(func() {
		releaseOnce.Do(func() { close(release) })
		<-leaderDone
	})

	var calls int32
	go func() {
		defer close(leaderDone)
		text, err := s.commit("same-id", "same-key", func() (string, error) {
			calls++
			close(started)
			<-release
			return "shared result", nil
		})
		leader <- commitResult{text, err}
	}()
	<-started

	results := make(chan commitResult, 2)
	for range 2 {
		go func() {
			text, err := s.commit("same-id", "same-key", func() (string, error) {
				calls++
				return "should not run", nil
			})
			results <- commitResult{text, err}
		}()
	}
	releaseOnce.Do(func() { close(release) })
	lr := <-leader
	if lr.err != nil || lr.text != "shared result" {
		t.Fatalf("leader = %+v", lr)
	}
	for range 2 {
		r := <-results
		if r.err != nil || r.text != "shared result" {
			t.Fatalf("waiter = %+v", r)
		}
	}
	if calls != 1 {
		t.Fatalf("write ran %d times, want 1", calls)
	}
}

func TestWriteStoreTerminalWriteFailureRollsBackToPending(t *testing.T) {
	dir := t.TempDir()
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.commit("rollback-id", "rollback-key", func() (string, error) {
		if err := os.Remove(s.path); err != nil {
			return "", err
		}
		if err := os.Mkdir(s.path, 0o700); err != nil {
			return "", err
		}
		return "completed externally", nil
	})
	if err == nil {
		t.Fatal("terminal persistence failure was not reported")
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	got := s.entries["rollback-id"]
	if got.Status != "pending" {
		t.Fatalf("memory status = %q, want pending after terminal write failure", got.Status)
	}
}

func TestWriteStoreRecoversPanicAndWakesCaller(t *testing.T) {
	dir := t.TempDir()
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	var panicked any
	var callErr error
	func() {
		defer func() { panicked = recover() }()
		_, callErr = s.commit("panic-id", "panic-key", func() (string, error) {
			panic("simulated panic")
		})
	}()
	if panicked != nil {
		t.Fatalf("panic escaped store: %v", panicked)
	}
	if callErr == nil || !strings.Contains(callErr.Error(), "inspect") {
		t.Fatalf("panic error = %v, want unknown-outcome error", callErr)
	}
}

func TestOpenWriteStoreRejectsSymlinkedReceiptFile(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "real.json")
	if err := os.WriteFile(real, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(dir, "write-receipts.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("accepted symlinked receipt file")
	}
}

func TestUILongDraftIDCannotPersistRequestIDOverLimit(t *testing.T) {
	f := newFakeReader(t)
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := f.app()
	a.receipts = store
	st := pageState{
		Mode:    "save",
		DraftID: strings.Repeat("d", 128),
		SaveURL: "https://example.com/too-long-draft",
	}
	_, err = a.action(t.Context(), &ext.UIRequest{UIParams: wire.UIParams{
		Locale: "en", UIVersion: 6, Action: "save", State: ext.EncodeState(st),
	}})
	if err == nil {
		t.Fatal("action accepted a draft id that makes the request id exceed 128 bytes")
	}
	if _, err := openWriteStore(dir); err != nil {
		t.Fatalf("receipt store was bricked by the rejected draft: %v", err)
	}
}

func TestRenderIsSafeDuringInitReplacement(t *testing.T) {
	dir := t.TempDir()
	a := newApp()
	info := wire.ExtensionInfo{DataDir: dir}
	in := &ext.Init{InitializeParams: wire.InitializeParams{Extension: &info}}
	ready := make(chan struct{})
	go func() {
		defer close(ready)
		for range 100 {
			if _, err := a.init(context.Background(), in, nil); err != nil {
				t.Errorf("init: %v", err)
				return
			}
		}
	}()
	for range 100 {
		if _, err := a.render(context.Background(), &ext.UIRequest{UIParams: wire.UIParams{Locale: "en", UIVersion: 6}}); err != nil {
			t.Fatal(err)
		}
	}
	<-ready
}

func TestDocumentIDValidationRejectsTraversalAndUnicodeControls(t *testing.T) {
	for _, id := range []string{"..", "../doc", "doc\t1", "doc‮1", "\xff"} {
		if err := validDocumentID(id); err == nil {
			t.Fatalf("accepted invalid document ID %q", id)
		}
	}
}

func TestTokenValidationRejectsHeaderInjectionAndBidirectional(t *testing.T) {
	dir := t.TempDir()
	a := newApp()
	info := wire.ExtensionInfo{DataDir: dir}
	for _, token := range []string{"tok\r\nX-Evil: 1", "tok space", "tok‮"} {
		in := &ext.Init{InitializeParams: wire.InitializeParams{
			Extension: &info,
			Secrets:   map[string]string{"access_token": token},
		}}
		if _, err := a.init(context.Background(), in, nil); err == nil {
			t.Fatalf("accepted unsafe token %q", token)
		}
	}
}

func TestUnknownToolNameIsReportedBeforeArgumentDecoding(t *testing.T) {
	a := newFakeReader(t).app()
	_, err := a.callTool(context.Background(), "readwise_unknown", json.RawMessage(`{`))
	if err == nil || !strings.Contains(err.Error(), "no tool") {
		t.Fatalf("err = %v, want unknown tool", err)
	}
}
