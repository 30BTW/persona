package larkgate

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLarkDownloadRejectsConfiguredWorkDir(t *testing.T) {
	home := t.TempDir()
	state := filepath.Join(home, ".persona")
	work := filepath.Join(t.TempDir(), "persona-work")
	repoDir := filepath.Join(work, "repos", "repo1.git")
	if err := os.MkdirAll(repoDir, 0o700); err != nil {
		t.Fatal(err)
	}
	opts := LarkDownloadOpts{
		RelaxedPath: true,
		Cwd:         home,
		Home:        home,
		StateDirs:   []string{state, work},
	}
	for _, target := range []string{
		filepath.Join(repoDir, "config"),
		filepath.Join(work, "task-workspaces", "abcd", "receipt.json"),
		filepath.Join(work, "scratch", "todo_1", "out.png"),
	} {
		if SafeRelaxedLarkDownloadOutput(target, opts) {
			t.Errorf("SafeRelaxedLarkDownloadOutput allowed writing into configured workDir target %q", target)
		}
	}
}
