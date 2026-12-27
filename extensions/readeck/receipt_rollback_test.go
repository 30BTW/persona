package main

import (
	"os"
	"strings"
	"testing"
)

// TestReceiptDoneWriteFailureRollsBackToPending pins the two-phase receipt
// invariant: when the external write succeeded but persisting the "done"
// receipt failed, in-memory state must roll back to "pending" so it matches the
// on-disk pending receipt. A same-process retry must then fail closed instead
// of replaying a cached success while the durable receipt is still pending.
func TestReceiptDoneWriteFailureRollsBackToPending(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}

	text, err := store.commit("rollback-1", "k1", func() (string, error) {
		// Deterministic, root-safe failure: the pending receipt exists, then the
		// target path is replaced by a directory so the atomic done-write fails.
		if err := os.RemoveAll(store.path); err != nil {
			return "", err
		}
		if err := os.Mkdir(store.path, 0o700); err != nil {
			return "", err
		}
		return "Saved", nil
	})
	if err == nil {
		t.Fatalf("expected done-write failure, got text=%q", text)
	}
	if got := store.entries["rollback-1"].Status; got != "pending" {
		t.Fatalf("in-memory status after failed done-write = %q, want pending", got)
	}

	calls := 0
	retryText, retryErr := store.commit("rollback-1", "k1", func() (string, error) {
		calls++
		return "must not run", nil
	})
	if calls != 0 {
		t.Fatalf("external write re-executed after rollback: calls=%d", calls)
	}
	if retryErr == nil {
		t.Fatalf("retry after rolled-back persist failure succeeded with %q; want unknown-outcome error", retryText)
	}
	if !strings.Contains(retryErr.Error(), "unknown outcome") && !strings.Contains(retryErr.Error(), "may have completed") {
		t.Fatalf("retry error = %v, want unknown-outcome guidance", retryErr)
	}
}

// TestReceiptPendingWriteFailureRemovesEntry pins the reserve-write rollback:
// if the pending receipt cannot be persisted, no entry may remain in memory.
func TestReceiptPendingWriteFailureRemovesEntry(t *testing.T) {
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	// Make the receipt path a child of a regular file: the parent is not a
	// directory, so the pending write fails deterministically for every user
	// (no chmod reliance).
	blocker := dir + "/not-a-directory"
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	store.path = blocker + "/write-receipts.json"

	if _, err := store.commit("reserve-1", "k1", func() (string, error) {
		t.Fatal("fn must not run when the pending receipt cannot be saved")
		return "", nil
	}); err == nil {
		t.Fatal("expected pending-write error")
	}
	if _, ok := store.entries["reserve-1"]; ok {
		t.Fatal("entry remained after failed pending write")
	}
}
