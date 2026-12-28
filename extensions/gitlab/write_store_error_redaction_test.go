package main

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// Storage errors never carry the host path of the extension's data directory.
func TestWriteStoreErrorsDoNotRevealHostPaths(t *testing.T) {
	t.Run("open when the data directory is a file", func(t *testing.T) {
		parent := t.TempDir()
		dir := filepath.Join(parent, "gitlab-data")
		if err := os.WriteFile(dir, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		_, err := openWriteStore(dir)
		if err == nil {
			t.Fatal("openWriteStore accepted a regular file as its data directory")
		}
		if strings.Contains(err.Error(), dir) || strings.Contains(err.Error(), parent) {
			t.Fatalf("openWriteStore error exposed a host path: %v", err)
		}
	})

	t.Run("commit into a removed data directory", func(t *testing.T) {
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(dir); err != nil {
			t.Fatal(err)
		}
		_, err = store.commit("req-missing-dir", "key-1", func() (string, error) { return "ok", nil })
		if err == nil {
			t.Fatal("commit succeeded without a data directory")
		}
		if strings.Contains(err.Error(), dir) {
			t.Fatalf("commit error exposed a host path: %v", err)
		}
	})

	t.Run("final persist failure", func(t *testing.T) {
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		var writes atomic.Int32
		store.persist = func(path string, data []byte) error {
			if writes.Add(1) == 1 {
				return os.WriteFile(path, data, 0o600)
			}
			return os.WriteFile(filepath.Join(dir, "missing", "write-receipts.json"), data, 0o600)
		}
		_, err = store.commit("req-persist-fail", "key-2", func() (string, error) { return "Approved MR !42", nil })
		if err == nil || !strings.Contains(err.Error(), "inspect") {
			t.Fatalf("expected unknown-outcome error, got %v", err)
		}
		if strings.Contains(err.Error(), dir) {
			t.Fatalf("persist error exposed a host path: %v", err)
		}
	})

	t.Run("quoted Windows style path", func(t *testing.T) {
		dir := `C:\Users\person\AppData\persona\gitlab`
		quoted := `create temporary file in "C:\\Users\\person\\AppData\\persona\\gitlab": denied`
		got := redactStoreError(errors.New(quoted), dir)
		if got == nil || strings.Contains(got.Error(), `Users`) || strings.Contains(got.Error(), `gitlab`) {
			t.Fatalf("redacted error still names the host path: %v", got)
		}
	})
}
