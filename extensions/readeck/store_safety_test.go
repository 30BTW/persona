package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The receipt file and data directory must be real, non-symlink entries so a
// planted link cannot make the extension read or replace data outside its dir.
func TestReceiptStoreRejectsSymlinksAndNonRegularFiles(t *testing.T) {
	dir := t.TempDir()

	// Symlink receipt file at the expected path is rejected on load.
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

	// A directory at the receipt path is rejected.
	dir2 := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir2, "write-receipts.json"), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(dir2); err == nil {
		t.Fatal("openWriteStore accepted a directory as the receipt file")
	}

	// A symlinked data directory is rejected before any write.
	realDir := t.TempDir()
	linkDir := filepath.Join(t.TempDir(), "data-link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	if _, err := openWriteStore(linkDir); err == nil {
		t.Fatal("openWriteStore accepted a symlinked data directory")
	}

	// write() refuses to replace a symlinked or non-regular target.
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

	// A regular file still loads and writes normally.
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

// The on-disk receipt file must be read through a bounded limit and must reject
// duplicate top-level receipt keys as well as Unicode/case-folded field keys.
func TestReceiptStoreRejectsDuplicateAndFoldedKeys(t *testing.T) {
	started := "2026-01-01T00:00:00Z"
	doneReceipt := func(key, statusField string) string {
		return fmt.Sprintf(`{"key":"%s","%s":"done","started_at":%q,"text":"x"}`, key, statusField, started)
	}

	t.Run("duplicate receipt id", func(t *testing.T) {
		dir := t.TempDir()
		raw := `{"r1":{"key":"k","status":"done","started_at":"` + started + `"},"r1":{"key":"k2","status":"done","started_at":"` + started + `"}}`
		if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), []byte(raw), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("openWriteStore accepted a duplicate receipt key")
		}
	})

	t.Run("folded nested field key", func(t *testing.T) {
		for _, field := range []string{"STATUS", "StAtUs", "Text"} {
			dir := t.TempDir()
			raw := `{"r1":` + doneReceipt("k", field) + `}`
			if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), []byte(raw), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := openWriteStore(dir); err == nil {
				t.Fatalf("openWriteStore accepted folded field %q", field)
			}
		}
	})

	t.Run("oversized file is bounded", func(t *testing.T) {
		dir := t.TempDir()
		// A valid envelope whose text payload exceeds the store size cap.
		big := `{"r1":{"key":"k","status":"done","started_at":"` + started + `","text":"` + strings.Repeat("a", maxReceiptStoreSize+16) + `"}}`
		if err := os.WriteFile(filepath.Join(dir, "write-receipts.json"), []byte(big), 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := openWriteStore(dir); err == nil {
			t.Fatal("openWriteStore accepted an oversized receipt file")
		}
	})
}
