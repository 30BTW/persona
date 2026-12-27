package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReceiptStoreRejectsSymlinksAndNonRegularFiles(t *testing.T) {
	// A symlinked receipt file must never be followed.
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte(`{"r1":{"key":"k","status":"done"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "write-receipts.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("openWriteStore accepted a symlinked receipt file")
	}

	// A directory occupying the receipt path is rejected.
	dir2 := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir2, "write-receipts.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir2); err == nil {
		t.Fatal("openWriteStore accepted a directory as the receipt file")
	}

	// A symlinked data directory must not be traversed.
	realDir := t.TempDir()
	linkDir := filepath.Join(t.TempDir(), "data-link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(linkDir); err == nil {
		t.Fatal("openWriteStore accepted a symlinked data directory")
	}

	// write() itself must refuse a symlink path.
	dir3 := t.TempDir()
	linkPath := filepath.Join(dir3, "write-receipts.json")
	if err := os.Symlink(outside, linkPath); err != nil {
		t.Fatal(err)
	}
	s := newWriteStore(linkPath)
	s.entries["r1"] = writeReceipt{Key: "k", Status: "done"}
	if err := s.write(); err == nil {
		t.Fatal("write() accepted a symlinked receipt path")
	}

	// A normal directory round-trips.
	dir4 := t.TempDir()
	ok, err := openWriteStore(dir4)
	if err != nil {
		t.Fatal(err)
	}
	ok.entries["r1"] = writeReceipt{Key: "k", Status: "done"}
	if err := ok.write(); err != nil {
		t.Fatalf("regular receipt write failed: %v", err)
	}
	if _, err := openWriteStore(dir4); err != nil {
		t.Fatalf("regular receipt reload failed: %v", err)
	}
}

func TestReceiptStoreRejectsOversizedHistoryAndFile(t *testing.T) {
	dir := t.TempDir()
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := range maxReceiptEntries {
		if _, err := s.commit(fmt.Sprintf("id-%d", i), "k", func() (string, error) { return "ok", nil }); err != nil {
			t.Fatalf("fill %d: %v", i, err)
		}
	}
	if _, err := s.commit("overflow", "k", func() (string, error) { return "x", nil }); err == nil {
		t.Fatal("history overflow accepted")
	}

	big := filepath.Join(t.TempDir(), "write-receipts.json")
	if err := os.WriteFile(big, make([]byte, maxReceiptStoreSize+1), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(filepath.Dir(big)); err == nil {
		t.Fatal("oversized receipt file accepted")
	}
}

// TestReceiptDoneWriteFailureRollsBackToPending forces the done receipt write
// to fail without permission tricks: replace the file with a directory.
func TestReceiptDoneWriteFailureRollsBackToPending(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = store.commit("rollback-1", "k1", func() (string, error) {
		if err := os.RemoveAll(store.path); err != nil {
			return "", err
		}
		if err := os.Mkdir(store.path, 0o700); err != nil {
			return "", err
		}
		return "Saved", nil
	})
	if err == nil {
		t.Fatal("expected done-write failure")
	}
	if got := store.entries["rollback-1"].Status; got != "pending" {
		t.Fatalf("status after failed done write = %q, want pending", got)
	}
	calls := 0
	_, retryErr := store.commit("rollback-1", "k1", func() (string, error) {
		calls++
		return "must not run", nil
	})
	if calls != 0 {
		t.Fatalf("external write re-executed after rollback: calls=%d", calls)
	}
	if retryErr == nil || !(strings.Contains(retryErr.Error(), "unknown outcome") || strings.Contains(retryErr.Error(), "may have completed")) {
		t.Fatalf("retry error = %v, want fail-closed guidance", retryErr)
	}
}

func TestCommitContainsPanicAndReleasesLock(t *testing.T) {
	dir := t.TempDir()
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	var panicked any
	func() {
		defer func() { panicked = recover() }()
		_, _ = s.commit("panic-1", "k", func() (string, error) { panic("seeded boom") })
	}()
	if panicked != nil {
		t.Fatalf("commit let the panic escape: %v", panicked)
	}
	if got := s.entries["panic-1"].Status; got != "pending" {
		t.Fatalf("panic status = %q, want pending", got)
	}
	if _, err := s.commit("after-panic", "k", func() (string, error) { return "ok", nil }); err != nil {
		t.Fatalf("lock not released after panic: %v", err)
	}
}

func TestDoActionValidatesRequestIDBeforeWrite(t *testing.T) {
	f := newFakeMiniflux(t)
	a := f.app()
	args := []byte(`{"entry_id":42}`)
	for _, id := range []string{"", "   ", strings.Repeat("x", 129)} {
		before := len(a.receipts.entries)
		_, err := a.doAction(context.Background(), id, "miniflux_mark_read", args)
		if err == nil {
			t.Fatalf("invalid request id %q accepted", id)
		}
		if len(a.receipts.entries) != before {
			t.Fatalf("invalid id %q reserved a receipt", id)
		}
	}
}

func TestOpenWriteStoreRejectsInvalidPersistedRequestID(t *testing.T) {
	dir := t.TempDir()
	longID := strings.Repeat("x", 129)
	raw := `{"` + longID + `":{"key":"k","status":"done"}}`
	if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("persisted overlong request id accepted")
	}
}

func TestCommitUnknownKeyConflictIsImmediate(t *testing.T) {
	s := newWriteStore("")
	if _, err := s.commit("c", "k1", func() (string, error) { return "ok", nil }); err != nil {
		t.Fatal(err)
	}
	if _, err := s.commit("c", "k2", func() (string, error) { return "ran", nil }); err == nil {
		t.Fatal("different key for same id accepted")
	}
}
