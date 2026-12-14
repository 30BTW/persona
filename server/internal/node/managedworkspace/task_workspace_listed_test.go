package managedworkspace

import (
	"path/filepath"
	"testing"
)

// Cleanup asks whether Git still registers a checkout whose directory is
// already gone. Git for Windows lists it with forward slashes; that listing
// must keep it registered rather than mark it removed (#21550).
func TestWorkspaceStillListedReadsGitSpellingOfMissingCheckout(t *testing.T) {
	base := t.TempDir()
	gone := filepath.Join(base, "workspace", "task-gone")
	other := filepath.Join(base, "workspace", "task-other")
	if !StillListed([]string{"branch refs/heads/persona/x", "worktree " + filepath.ToSlash(gone)}, gone) {
		t.Errorf("missing %s not listed in Git's spelling", gone)
	}
	if !StillListed([]string{"worktree " + gone}, gone) {
		t.Errorf("missing %s not listed in native spelling", gone)
	}
	if StillListed([]string{"worktree " + filepath.ToSlash(other), "worktree ", "worktree " + filepath.ToSlash(gone) + "-x"}, gone) {
		t.Error("another checkout or an empty entry listed as this one")
	}
}
