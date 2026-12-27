package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReceiptStoreRejectsSymlinksAndNonRegularFiles(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "outside.json")
	if err := os.WriteFile(outside, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "write-receipts.json")); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("openWriteStore accepted a symlinked receipt file")
	}

	dir2 := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir2, "write-receipts.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir2); err == nil {
		t.Fatal("openWriteStore accepted a directory as the receipt file")
	}

	realDir := t.TempDir()
	linkDir := filepath.Join(t.TempDir(), "data-link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(linkDir); err == nil {
		t.Fatal("openWriteStore accepted a symlinked data directory")
	}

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

func TestReceiptStoreRejectsOversizedHistory(t *testing.T) {
	dir := t.TempDir()
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	for i := range maxReceiptEntries {
		if _, err := s.commit("id-"+itoaTest(i), "k", func() (string, error) { return "ok", nil }); err != nil {
			t.Fatalf("fill %d: %v", i, err)
		}
	}
	if _, err := s.commit("overflow", "k", func() (string, error) { return "x", nil }); err == nil {
		t.Fatal("history overflow accepted")
	}
}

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

func TestReceiptPendingWriteFailureRemovesEntry(t *testing.T) {
	dir := t.TempDir()
	blocker := dir + "/not-a-directory"
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	s := newWriteStore(blocker + "/write-receipts.json")
	if _, err := s.commit("reserve-1", "k1", func() (string, error) {
		t.Fatal("fn must not run when pending receipt cannot be saved")
		return "", nil
	}); err == nil {
		t.Fatal("expected pending-write error")
	}
	if _, ok := s.entries["reserve-1"]; ok {
		t.Fatal("entry remained after failed pending write")
	}
}

func TestCommitContainsPanicAndKeepsLock(t *testing.T) {
	dir := t.TempDir()
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.commit("panic-1", "k", func() (string, error) { panic("seeded boom") })
	if err == nil || !strings.Contains(err.Error(), "unknown") || !strings.Contains(err.Error(), "seeded boom") {
		t.Fatalf("panic not contained: %v", err)
	}
	if got := s.entries["panic-1"].Status; got != "pending" {
		t.Fatalf("panic status = %q, want pending", got)
	}
	// Lock must be released after the recovered panic.
	if _, err := s.commit("after-panic", "k", func() (string, error) { return "ok", nil }); err != nil {
		t.Fatalf("lock not released: %v", err)
	}
}

func TestRequestIDValidationAtDirectEntry(t *testing.T) {
	f := newFakeFreshRSS(t)
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := f.app()
	a.receipts = store
	args := []byte(`{"item_id":"` + itemID + `"}`)
	for _, id := range []string{"", "   ", strings.Repeat("x", 129)} {
		if _, err := a.doAction(t.Context(), id, "freshrss_mark_read", args); err == nil {
			t.Fatalf("invalid request id %q accepted", id)
		}
	}
	if len(store.entries) != 0 {
		t.Fatalf("invalid ids reserved receipts: %+v", store.entries)
	}
	if _, err := openWriteStore(dir); err != nil {
		t.Fatalf("store unloadable: %v", err)
	}
}

func itoaTest(n int) string {
	if n == 0 {
		return "0"
	}
	var b []byte
	for n > 0 {
		b = append([]byte{byte('0' + n%10)}, b...)
		n /= 10
	}
	return string(b)
}

func TestOpenWriteStoreMissingFileStaysEmptyAndWritable(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("missing receipt file should open as empty: %v", err)
	}
	if len(store.entries) != 0 {
		t.Fatalf("entries=%d, want 0", len(store.entries))
	}
	if _, err := os.Stat(store.path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("open must not create the receipt file, stat err=%v", err)
	}
	if _, err := store.commit("first-1", "k", func() (string, error) { return "ok", nil }); err != nil {
		t.Fatalf("first write failed: %v", err)
	}
	reloaded, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("reload failed: %v", err)
	}
	if got := reloaded.entries["first-1"].Status; got != "done" {
		t.Fatalf("reloaded status=%q", got)
	}
}
