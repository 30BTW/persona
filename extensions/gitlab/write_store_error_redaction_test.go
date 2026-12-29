package main

import (
	"errors"
	"fmt"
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

	t.Run("open when an ancestor of the data directory is a file", func(t *testing.T) {
		parent := t.TempDir()
		existing := filepath.Join(parent, "blocker")
		if err := os.WriteFile(existing, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(existing, "nested", "data")
		_, err := openWriteStore(dir)
		if err == nil {
			t.Fatal("openWriteStore accepted a data directory under a file")
		}
		msg := err.Error()
		for _, leak := range []string{existing, parent, "blocker", filepath.Base(parent)} {
			if strings.Contains(msg, leak) {
				t.Fatalf("openWriteStore error exposed host path %q: %s", leak, msg)
			}
		}
		if !strings.Contains(msg, "not a directory") {
			t.Fatalf("openWriteStore error lost its reason: %s", msg)
		}
	})

	t.Run("link error redacts temporary and target paths", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "gitlab-data")
		tmp := filepath.Join(dir, ".write-receipts.json.123.tmp")
		target := filepath.Join(dir, "write-receipts.json")
		linkErr := &os.LinkError{Op: "rename", Old: tmp, New: target, Err: errors.New("device busy")}
		got := redactStoreError(fmt.Errorf("save failed: %w", linkErr))
		if got == nil {
			t.Fatal("redactStoreError returned nil for a link error")
		}
		msg := got.Error()
		for _, leak := range []string{dir, "gitlab-data", "write-receipts.json", "123.tmp"} {
			if strings.Contains(msg, leak) {
				t.Fatalf("link error exposed host path %q: %s", leak, msg)
			}
		}
		if !strings.Contains(msg, "save failed") || !strings.Contains(msg, "device busy") {
			t.Fatalf("link error lost its reason: %s", msg)
		}
	})

	t.Run("Windows escaped ancestor path", func(t *testing.T) {
		dir := `C:\Users\person\AppData\persona\gitlab\nested\data\deeper`
		msg := `open "C:\\Users\\person\\AppData\\persona\\gitlab\\nested\\.tmp-file": device busy`
		got := redactStoreError(errors.New(msg), dir)
		if got == nil {
			t.Fatal("redactStoreError returned nil")
		}
		out := got.Error()
		for _, leak := range []string{`Users`, `person`, `AppData`, `gitlab`, `nested`} {
			if strings.Contains(out, leak) {
				t.Fatalf("escaped Windows ancestor path %q leaked: %s", leak, out)
			}
		}
		if !strings.Contains(out, "device busy") {
			t.Fatalf("escaped Windows error lost its reason: %s", out)
		}
	})

	t.Run("root paths are not replaced", func(t *testing.T) {
		msg := "open /: permission denied"
		got := redactStoreError(errors.New(msg), "/", `C:\`, "C:")
		if got == nil || got.Error() != msg {
			t.Fatalf("root path redaction changed the error: %v", got)
		}
	})
}
