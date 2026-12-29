package node

import (
	"os"
	"path/filepath"
	"testing"

	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
)

func TestDirsAndResolveHomePaths(t *testing.T) {
	home := t.TempDir()
	project := filepath.Join(home, "project")
	if err := os.Mkdir(project, 0o700); err != nil {
		t.Fatal(err)
	}
	n := &Node{home: home}
	paths := []string{"~/project", project}
	if filepath.Separator == '\\' {
		paths = append(paths, `~\project`)
	}
	for _, path := range paths {
		listed, err := filelocal.ListDirs(n.home, path, n.recentDirs())
		if err != nil {
			t.Fatalf("dirs(%q): %v", path, err)
		}
		if listed.Path != project || listed.Parent != home {
			t.Errorf("dirs(%q) = %+v, want %q under %q", path, listed, project, home)
		}
		if got := n.resolvePath(path, ""); got != project {
			t.Errorf("resolvePath(%q) = %q, want %q", path, got, project)
		}
	}
	if got := n.resolvePath("~", ""); got != home {
		t.Errorf("home = %q, want %q", got, home)
	}
	if got := n.resolvePath("project", ""); got != "" {
		t.Errorf("a relative path without cwd resolved to %q", got)
	}
	if filepath.Separator != '\\' {
		if got := n.resolvePath(`~\project`, home); got != filepath.Join(home, `~\project`) {
			t.Errorf("POSIX backslash path changed: %q", got)
		}
	}
}
