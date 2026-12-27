package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestWriteStoreAtomicPersistsPrivateFile pins the shared atomic persistence
// contract for the write-receipt store: the data directory is created with
// mode 0700, the receipt file is written with mode 0600, the JSON round-trips,
// and no temporary file is left behind.
func TestWriteStoreAtomicPersistsPrivateFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private", "data")
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.entries["request-1"] = writeReceipt{Key: "key-1", Status: "done", Text: "saved"}
	if err := s.write(); err != nil {
		t.Fatal(err)
	}

	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := dirInfo.Mode().Perm(); got != 0o700 {
		t.Fatalf("directory mode = %o, want 0700", got)
	}

	info, err := os.Stat(s.path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Fatalf("file mode = %o, want 0600", got)
	}

	data, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]writeReceipt
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("persisted file is not valid receipts JSON: %v: %s", err, data)
	}
	if rec := got["request-1"]; rec.Status != "done" || rec.Key != "key-1" {
		t.Fatalf("receipt did not round-trip: %+v", rec)
	}

	assertNoAtomicTempFiles(t, dir)
}

// TestWriteStoreAtomicFailurePreservesFile pins the failure path: when the
// destination's parent path is a regular file, the write fails, the previously
// persisted file is left untouched, and no temporary file remains.
func TestWriteStoreAtomicReadOnlyDirPreservesFile(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "private", "data")
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	s.entries["request-1"] = writeReceipt{Key: "key-1", Status: "done"}
	if err := s.write(); err != nil {
		t.Fatal(err)
	}
	original, err := os.ReadFile(s.path)
	if err != nil {
		t.Fatal(err)
	}

	blocker := filepath.Join(dir, "parent-is-a-file")
	if err := os.WriteFile(blocker, []byte("not a directory"), 0o600); err != nil {
		t.Fatal(err)
	}
	s.path = filepath.Join(blocker, "write-receipts.json")
	s.entries["request-2"] = writeReceipt{Key: "key-2", Status: "pending"}
	if err := s.write(); err == nil {
		t.Fatal("expected the write to fail when the parent path is a regular file")
	}

	after, err := os.ReadFile(filepath.Join(dir, "write-receipts.json"))
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(original) {
		t.Fatalf("existing receipt file changed after a failed write")
	}
	assertNoAtomicTempFiles(t, dir)
}

// assertNoAtomicTempFiles fails when the directory holds a leftover temporary
// file from the shared atomic writer or any legacy temp-name pattern.
func assertNoAtomicTempFiles(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		name := entry.Name()
		if strings.HasPrefix(name, ".") || strings.Contains(name, ".tmp") {
			t.Fatalf("temporary file left behind in %s: %s", dir, name)
		}
	}
}

func TestWriteStoreReceiptIDsRemainCaseSensitiveAndNestedFoldRejected(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "write-receipts.json")
	mixed := `{
		"Req-1": {"key":"one","status":"done"},
		"req-1": {"key":"two","status":"done"}
	}`
	if err := os.WriteFile(path, []byte(mixed), 0o600); err != nil {
		t.Fatal(err)
	}
	s, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("case-sensitive receipt IDs should coexist: %v", err)
	}
	if len(s.entries) != 2 {
		t.Fatalf("loaded %d receipts, want 2", len(s.entries))
	}

	exactDuplicate := `{
		"Req-1": {"status":"done"},
		"Req-1": {"status":"done"}
	}`
	if err := os.WriteFile(path, []byte(exactDuplicate), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("exact duplicate top-level receipt key was accepted")
	}

	nestedFold := `{
		"Req-1": {"status":"done", "ſtatus":"done"}
	}`
	if err := os.WriteFile(path, []byte(nestedFold), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir); err == nil {
		t.Fatal("nested folded duplicate receipt key was accepted")
	}
}
