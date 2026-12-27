package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func writeReceiptFile(t *testing.T, dir, raw string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), []byte(raw), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestReceiptKeyIsDigestAndLegacyPlaintextReplays(t *testing.T) {
	f := newFakeKimai(t)
	dir := t.TempDir()
	store, err := openWriteStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	a := f.app()
	a.receipts = store
	args := []byte(`{"timesheet_id":42}`)
	if _, err := a.doAction(t.Context(), "digest-1", "kimai_stop_timesheet", args); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(store.path)
	if err != nil {
		t.Fatal(err)
	}
	var saved map[string]writeReceipt
	if err := json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(saved["digest-1"].Key, "sha256:") {
		t.Fatalf("persisted key %q is not a SHA-256 digest", saved["digest-1"].Key)
	}

	// A receipt written by the previous version stores the verbatim action key.
	key := "kimai_stop_timesheet:" + string(args)
	now := time.Now().UTC().Format(time.RFC3339Nano)
	legacy := `{"legacy-1":{"key":` + jsonString(key) + `,"status":"done","started_at":` + jsonString(now) + `,"text":"Stopped Kimai timer #42"}}`
	writeReceiptFile(t, dir, legacy)
	legacyStore, err := openWriteStore(dir)
	if err != nil {
		t.Fatalf("legacy plaintext receipt must stay readable: %v", err)
	}
	a.receipts = legacyStore
	f.stops = 0
	if _, err := a.doAction(t.Context(), "legacy-1", "kimai_stop_timesheet", args); err != nil {
		t.Fatal(err)
	}
	if f.stops != 0 {
		t.Fatalf("legacy receipt replay performed %d remote writes", f.stops)
	}
}

func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

func TestOpenWriteStoreRejectsUnsafeReceiptFiles(t *testing.T) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	valid := `{"r1":{"key":"k","status":"done","started_at":` + jsonString(now) + `}}`

	t.Run("unknown field", func(t *testing.T) {
		dir := t.TempDir()
		writeReceiptFile(t, dir, `{"r1":{"key":"k","status":"done","started_at":`+jsonString(now)+`,"extra":1}}`)
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("accepted receipt with unknown field")
		}
	})
	t.Run("folded field", func(t *testing.T) {
		dir := t.TempDir()
		writeReceiptFile(t, dir, `{"r1":{"Key":"k","status":"done","started_at":`+jsonString(now)+`}}`)
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("accepted case-folded receipt field")
		}
	})
	t.Run("duplicate top-level id", func(t *testing.T) {
		dir := t.TempDir()
		one := `{"key":"k","status":"done","started_at":` + jsonString(now) + `}`
		writeReceiptFile(t, dir, `{"r1":`+one+`,"r1":`+one+`}`)
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("accepted duplicate top-level receipt id")
		}
	})
	t.Run("invalid utf8", func(t *testing.T) {
		dir := t.TempDir()
		writeReceiptFile(t, dir, `{"r1":{"key":"k","status":"done","started_at":`+jsonString(now)+`,"text":"bad\xff"}}`)
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("accepted invalid UTF-8 receipt bytes")
		}
	})
	t.Run("symlink file", func(t *testing.T) {
		dir := t.TempDir()
		target := filepath.Join(t.TempDir(), "real.json")
		if err := os.WriteFile(target, []byte(valid), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(target, filepath.Join(dir, "write-receipts.json")); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("accepted symlinked receipt file")
		}
	})
}
