package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateLocalAcceptsSymlinkedPackDirectory(t *testing.T) {
	dir := t.TempDir()
	referenceParts(t, dir)
	s, err := New(t.TempDir(), "")
	if err != nil {
		t.Fatal(err)
	}
	res := s.ImportZip(zipTree(t, dir), "ref.zip", "new_pack", "ref", false)
	if res["ok"] != true {
		t.Fatalf("import failed: %v", res["errors"])
	}
	packDir := s.vdir("ref", 1)
	link := filepath.Join(t.TempDir(), "linkpack")
	if err := os.Symlink(packDir, link); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	if err := ValidateLocal(link); err != nil {
		t.Fatalf("ValidateLocal rejected a symlinked pack directory: %v", err)
	}
	// A symlink inside the pack directory is still refused.
	inner := filepath.Join(packDir, "link.png")
	if err := os.Symlink(filepath.Join(packDir, "base.png"), inner); err != nil {
		t.Skipf("symlinks unsupported: %v", err)
	}
	defer os.Remove(inner)
	if err := ValidateLocal(link); err == nil || !strings.Contains(err.Error(), "普通文件") {
		t.Fatalf("ValidateLocal accepted a symlink inside the pack: %v", err)
	}
}
