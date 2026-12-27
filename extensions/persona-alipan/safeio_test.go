package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestWritePrivateFileAtomicAndPrivate(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "token.json")
	data := []byte(`{"access_token":"x"}`)
	if err := writePrivateFile(path, data, maxTokenFileBytes); err != nil {
		t.Fatal(err)
	}
	got, err := readRegularFile(path, maxTokenFileBytes)
	if err != nil || string(got) != string(data) {
		t.Fatalf("readback=%q err=%v", got, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Fatalf("perm=%o want 0600", perm)
	}
}

func TestOpenAppendPrivateAppendsAndRejectsUnsafe(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "audit.jsonl")
	f, err := openAppendPrivate(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("one\n"); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	f2, err := openAppendPrivate(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f2.WriteString("two\n"); err != nil {
		t.Fatal(err)
	}
	if err := f2.Close(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil || string(raw) != "one\ntwo\n" {
		t.Fatalf("append content=%q err=%v", raw, err)
	}

	// A directory at the file path is rejected.
	dirPath := filepath.Join(dir, "adir")
	if err := os.Mkdir(dirPath, 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := openAppendPrivate(dirPath); err == nil {
		t.Fatal("accepted a directory as an append file")
	}

	// A symlink target is rejected.
	target := filepath.Join(dir, "target.jsonl")
	if err := os.WriteFile(target, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.jsonl")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := openAppendPrivate(link); err == nil {
		t.Fatal("accepted a symlink as an append file")
	}
}
