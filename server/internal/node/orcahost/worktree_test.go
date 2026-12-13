package orcahost

import (
	"testing"

	"github.com/nwverse/persona/server/internal/orcart"
)

// Only Orca's own shape counts: "::workspace:" after the returned path but without a UUID after it is no
// directory-level workspace, and neither is a workspace marker after some other path.
func TestOrcaDirectoryWorkspaceIDShape(t *testing.T) {
	const id = "eec1dd91-0000-4000-8000-000000000001"
	for _, c := range []struct {
		id, path string
		want     bool
	}{
		{"repo1::/r/proj::workspace:" + id, "/r/proj", true},
		{"repo1::/r/a::workspace:b/proj", "/r/a::workspace:b/proj", false},
		{"repo1::/r/proj::workspace:not-a-uuid", "/r/proj", false},
		{"repo1::/r/other::workspace:" + id, "/r/proj", false},
		{"::/r/proj::workspace:" + id, "/r/proj", false},
	} {
		if got := orcaDirectoryWorkspace(&orcart.CreatedWorktree{ID: c.id, Path: c.path}, "/src"); got != c.want {
			t.Errorf("orcaDirectoryWorkspace(%q, %q) = %v, want %v", c.id, c.path, got, c.want)
		}
	}
}
