package localpath

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
)

func TestProtectedFoldersAndFilesByIdentity(t *testing.T) {
	home := t.TempDir()
	rels := []string{".ssh", ".netrc"}
	for _, p := range []string{".ssh/config", ".netrc", "notes/a.txt"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(home, p)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(home, p), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Link(filepath.Join(home, ".netrc"), filepath.Join(home, "notes", "copy")); err != nil {
		t.Fatal(err)
	}
	stat := func(rel string) os.FileInfo {
		st, err := os.Lstat(filepath.Join(home, rel))
		if err != nil {
			t.Fatal(err)
		}
		return st
	}
	for rel, want := range map[string]bool{".ssh": true, ".netrc": true, "notes/copy": true, "notes/a.txt": false, "notes": false} {
		if got := IsProtected(stat(rel), home, rels); got != want {
			t.Errorf("IsProtected(%s) = %v, want %v", rel, got, want)
		}
	}
	if HomeUnresolved(home, rels) || !HomeUnresolved(filepath.Join(home, "gone"), rels) {
		t.Error("HomeUnresolved")
	}
	for p, want := range map[string]bool{"/x/.ssh": true, "/x/.ssh/config": true, "/x/.netrc": true, "/x/notes/a.txt": false, "/x/a.ssh": false} {
		if got := NamedAnywhere(identity.FoldName(p), rels); got != want {
			t.Errorf("NamedAnywhere(%s) = %v, want %v", p, got, want)
		}
	}
}
