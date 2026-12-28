package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func paddedReceiptFile(t *testing.T, target int) []byte {
	t.Helper()
	prefix := `{"req-1":{"key":"k","status":"done","started_at":"2026-01-01T00:00:00Z","text":"`
	suffix := `"}}`
	if target < len(prefix)+len(suffix) {
		t.Fatalf("target %d is smaller than the receipt skeleton", target)
	}
	raw := []byte(prefix + strings.Repeat("a", target-len(prefix)-len(suffix)) + suffix)
	if len(raw) != target {
		t.Fatalf("padded receipt length = %d, want %d", len(raw), target)
	}
	return raw
}

// The read and write limits of the receipt file are the same number: a file at the limit loads and a write at the limit
// saves, while one byte over is refused without replacing an existing readable file or leaving a temporary file.
func TestWriteStoreCapacitySymmetry(t *testing.T) {
	t.Run("read limit includes the exact maximum", func(t *testing.T) {
		dir := t.TempDir()
		path := filepath.Join(dir, "write-receipts.json")
		if err := os.WriteFile(path, paddedReceiptFile(t, maxReceiptFileBytes), 0o600); err != nil {
			t.Fatal(err)
		}
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("store at exact maximum size was refused: %v", err)
		}
		if _, ok := store.entries["req-1"]; !ok {
			t.Fatal("store at exact maximum size lost its entry")
		}

		overDir := t.TempDir()
		overPath := filepath.Join(overDir, "write-receipts.json")
		if err := os.WriteFile(overPath, paddedReceiptFile(t, maxReceiptFileBytes+1), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(overDir); err == nil {
			t.Fatal("store one byte over the maximum was accepted")
		}
	})

	t.Run("write limit includes the exact maximum", func(t *testing.T) {
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		receipt := writeReceipt{Key: "k", Status: "done", StartedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Text: "a"}
		store.entries["req-1"] = receipt
		base, err := json.Marshal(store.entries)
		if err != nil {
			t.Fatal(err)
		}
		pad := maxReceiptFileBytes - len(base)
		if pad <= 0 {
			t.Fatalf("receipt skeleton %d already reaches the limit", len(base))
		}
		receipt.Text = "a" + strings.Repeat("a", pad)
		store.entries["req-1"] = receipt
		if err := store.writeLocked(); err != nil {
			t.Fatalf("write at exact maximum size was refused: %v", err)
		}
		info, err := os.Lstat(store.path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() != maxReceiptFileBytes {
			t.Fatalf("written file size = %d, want %d", info.Size(), maxReceiptFileBytes)
		}
		if _, err := openWriteStore(dir); err != nil {
			t.Fatalf("store written at exact maximum size failed to reload: %v", err)
		}
	})

	t.Run("oversized write keeps the readable file and leaves no temporary file", func(t *testing.T) {
		dir := t.TempDir()
		store, err := openWriteStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := store.commit("req-keep", "key-keep", func() (string, error) { return "kept", nil }); err != nil {
			t.Fatal(err)
		}
		before, err := os.ReadFile(store.path)
		if err != nil {
			t.Fatal(err)
		}
		store.entries["req-huge"] = writeReceipt{Key: "k", Status: "done", StartedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), Text: strings.Repeat("a", maxReceiptFileBytes)}
		err = store.writeLocked()
		if err == nil || !strings.Contains(err.Error(), "exceed maximum size") {
			t.Fatalf("oversized write error = %v, want exceed maximum size", err)
		}
		after, err := os.ReadFile(store.path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(before, after) {
			t.Fatal("oversized write changed the existing receipt file")
		}
		reloaded, err := openWriteStore(dir)
		if err != nil {
			t.Fatalf("existing readable file failed to reload after refused write: %v", err)
		}
		if _, ok := reloaded.entries["req-keep"]; !ok || len(reloaded.entries) != 1 {
			t.Fatalf("reloaded entries = %+v, want only req-keep", reloaded.entries)
		}
		entries, err := os.ReadDir(dir)
		if err != nil {
			t.Fatal(err)
		}
		if len(entries) != 1 || entries[0].Name() != "write-receipts.json" {
			t.Fatalf("directory holds extra files after refused write: %v", entries)
		}
	})
}
