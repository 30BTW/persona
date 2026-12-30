package codexhierarchy_test

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexhierarchy"
)

func TestCodexRepositoryMarkerSkipsUnreadableAndNonDirPaths(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX chmod permissions")
	}
	if os.Geteuid() == 0 {
		t.Skip("root bypasses chmod 0000")
	}
	root := t.TempDir()
	locked := filepath.Join(root, "locked")
	if err := os.Mkdir(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0o000); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })

	if codexhierarchy.RepositoryMarker(locked) {
		t.Fatal("unreadable directory must not trigger Git repository probe")
	}

	filePath := filepath.Join(root, "plain-file")
	if err := os.WriteFile(filePath, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if codexhierarchy.RepositoryMarker(filePath) {
		t.Fatal("non-directory path must not trigger Git repository probe")
	}
}
