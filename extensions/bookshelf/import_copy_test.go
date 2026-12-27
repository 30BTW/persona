package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// forceCopyFallback makes os.Link fail for every candidate, deterministically
// exercising the same-file-system copy path used across file systems.
func forceCopyFallback(t *testing.T) {
	t.Helper()
	original := linkFile
	linkFile = func(_, _ string) error { return errors.New("cross-device link not permitted") }
	t.Cleanup(func() { linkFile = original })
}

// TestImportCopyFallbackStreams verifies the fallback copies bytes (constant
// memory via a bounded stream), removes the upload source, and creates a
// 0600 destination.
func TestImportCopyFallbackStreams(t *testing.T) {
	books := t.TempDir()
	up := t.TempDir()
	src := writeFile(t, up, "book.txt", []byte("cross-device content"))
	forceCopyFallback(t)
	lib := &Library{Dir: books}

	got, err := lib.Import("book.txt", src)
	if err != nil {
		t.Fatal(err)
	}
	if got != "book.txt" {
		t.Fatalf("name = %q, want book.txt", got)
	}
	dst := filepath.Join(books, got)
	raw, err := os.ReadFile(dst)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != "cross-device content" {
		t.Fatalf("copied content = %q", raw)
	}
	if info, err := os.Stat(dst); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("destination mode = %v, want 0600 (err=%v)", info.Mode().Perm(), err)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatal("upload source should be removed after a successful import")
	}
}

// TestImportCopyFallbackHandlesCollision creates the destination exclusively
// first and retries with the next free name instead of overwriting.
func TestImportCopyFallbackHandlesCollision(t *testing.T) {
	books := t.TempDir()
	up := t.TempDir()
	if err := os.WriteFile(filepath.Join(books, "book.txt"), []byte("original"), 0o600); err != nil {
		t.Fatal(err)
	}
	src := writeFile(t, up, "book.txt", []byte("incoming"))
	forceCopyFallback(t)
	lib := &Library{Dir: books}

	got, err := lib.Import("book.txt", src)
	if err != nil {
		t.Fatal(err)
	}
	if got != "book (2).txt" {
		t.Fatalf("name = %q, want book (2).txt", got)
	}
	if raw, _ := os.ReadFile(filepath.Join(books, "book.txt")); string(raw) != "original" {
		t.Fatalf("existing file overwritten: %q", raw)
	}
	if raw, _ := os.ReadFile(filepath.Join(books, got)); string(raw) != "incoming" {
		t.Fatalf("new file content = %q", raw)
	}
}

// TestCopyNewBoundedStreamRejectsOverLimitAndRemovesTarget lowers the copy
// limit and proves the stream is bounded and the exclusively created target is
// removed when it exceeds the cap.
func TestCopyNewBoundedStreamRejectsOverLimitAndRemovesTarget(t *testing.T) {
	old := maxBookSize
	maxBookSize = 8
	t.Cleanup(func() { maxBookSize = old })

	up := t.TempDir()
	src := writeFile(t, up, "big.txt", []byte("0123456789-extra-bytes"))
	dst := filepath.Join(t.TempDir(), "big.txt")

	err := copyNew(src, dst)
	var tooLarge *tooLargeError
	if !errors.As(err, &tooLarge) {
		t.Fatalf("err = %v, want tooLargeError", err)
	}
	if _, statErr := os.Stat(dst); !os.IsNotExist(statErr) {
		t.Fatalf("over-limit target left behind (stat err=%v)", statErr)
	}
}
