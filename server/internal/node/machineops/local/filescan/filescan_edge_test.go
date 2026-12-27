package filescan

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func TestWalkSkipsHomeLibraryWithUncleanedRootPath(t *testing.T) {
	home := t.TempDir()
	writeFile(t, filepath.Join(home, "notes.txt"), "n")
	writeFile(t, filepath.Join(home, "Library", "Preferences", "p.plist"), "p")

	s := NewScanner(home, nil)
	for _, rawRoot := range []string{
		home + string(os.PathSeparator),
		filepath.Join(home, ".") + string(os.PathSeparator),
	} {
		res := s.walkFiles(context.Background(), rawRoot, MaxFiles)
		if slices.Contains(res.Files(), "Library/Preferences/p.plist") {
			t.Fatalf("walkFiles(%q) entered ~/Library: %v", rawRoot, res.Files())
		}
		if !slices.Contains(res.Files(), "notes.txt") {
			t.Fatalf("walkFiles(%q) missed notes.txt: %v", rawRoot, res.Files())
		}
	}
}

func TestGitFilesMarksTruncatedOnScannerError(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX fake git script")
	}
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.txt"), "a")

	binDir := t.TempDir()
	fakeGit := filepath.Join(binDir, "git")
	script := "#!/bin/sh\nprintf 'a.txt\\0'\nhead -c 1100000 /dev/zero | tr '\\0' 'x'\n"
	if err := os.WriteFile(fakeGit, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	s := NewScanner("", nil)
	res := s.gitFiles(context.Background(), dir, MaxFiles)
	if res == nil {
		t.Fatal("gitFiles returned nil, want partial truncated result")
	}
	if !res.Truncated() {
		t.Fatalf("gitFiles on bufio.ErrTooLong returned Truncated()=false (files=%v), want true", res.Files())
	}
	if !slices.Equal(res.Files(), []string{"a.txt"}) {
		t.Fatalf("gitFiles partial files = %v, want [a.txt]", res.Files())
	}
}

func TestScannerHandlesNilContextAndNilReceiver(t *testing.T) {
	root := t.TempDir()
	writeFile(t, filepath.Join(root, "a.txt"), "a")

	var nilScanner *Scanner
	res := nilScanner.List(nil, root, MaxFiles)
	if res == nil || !slices.Equal(res.Files(), []string{"a.txt"}) {
		t.Fatalf("nil Scanner.List(nil) = %+v, want [a.txt]", res)
	}
	res = NewScanner("", nil).walkFiles(nil, root, MaxFiles)
	if res == nil || !slices.Equal(res.Files(), []string{"a.txt"}) {
		t.Fatalf("walkFiles(nil) = %+v, want [a.txt]", res)
	}
}
