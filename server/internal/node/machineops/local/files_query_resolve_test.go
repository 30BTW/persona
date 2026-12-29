package local

import (
	"path/filepath"
	"testing"
)

// Reads and path stats reject an empty path and a relative path without a
// working directory; only directory listing treats empty as the cwd.
func TestResolvePathRejectsEmptyAndMissingCwd(t *testing.T) {
	home := t.TempDir()
	dir := t.TempDir()
	files := NewFiles(knowledgeTestHost{home: home}, knowledgeTestHost{home: home}, knowledgeTestHost{home: home}, knowledgeTestHost{home: home})

	if got := files.ResolvePath("", dir); got != "" {
		t.Fatalf("empty path resolved to %q, want empty", got)
	}
	if got := files.ResolvePath("a.go", ""); got != "" {
		t.Fatalf("relative path without cwd resolved to %q, want empty", got)
	}
	if got := files.ResolvePath("a.go", dir); got != filepath.Join(dir, "a.go") {
		t.Fatalf("relative path = %q, want %q", got, filepath.Join(dir, "a.go"))
	}
	if got := files.ResolvePath("~/a.go", ""); got != filepath.Join(home, "a.go") {
		t.Fatalf("home path = %q, want %q", got, filepath.Join(home, "a.go"))
	}
}
