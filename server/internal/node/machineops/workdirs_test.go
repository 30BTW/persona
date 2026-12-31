package machineops

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
)

func realTempDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		t.Fatalf("EvalSymlinks(%q): %v", dir, err)
	}
	return real
}

func TestWorkDirsUnset(t *testing.T) {
	home := realTempDir(t)
	state := filepath.Join(home, ".persona")
	_ = os.Unsetenv(identity.WorkDirEnv)
	_ = os.Unsetenv("JARVIS_WORK_DIR")

	var wr WorkRoots
	dirs, err := wr.Dirs(home, state)
	if err != nil || len(dirs) != 0 {
		t.Fatalf("Dirs unset: got (%v, %v), want (nil, nil)", dirs, err)
	}
	if wr.IsConfiguredWorkScratch(foldPath(filepath.Join(home, "other", "scratch")), home, state) {
		t.Fatal("IsConfiguredWorkScratch must be false when unset")
	}
	if rels, failed := wr.InWorkDirs(foldPath(filepath.Join(home, "other", "repos", "r")), home, state); rels != nil || failed {
		t.Fatalf("InWorkDirs unset: got (%v, %v), want (nil, false)", rels, failed)
	}
}

func TestWorkDirsConfiguredGuards(t *testing.T) {
	home := realTempDir(t)
	state := filepath.Join(home, ".persona")
	work := filepath.Join(realTempDir(t), "persona-work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(identity.WorkDirEnv, work)

	var wr WorkRoots
	// task-workspaces and repos under work root are secret; scratch is not.
	for _, secret := range []string{
		filepath.Join(work, "task-workspaces"),
		filepath.Join(work, "task-workspaces", "abc", "receipt.json"),
		filepath.Join(work, "repos"),
		filepath.Join(work, "repos", "repo1.git", "config"),
	} {
		rels, failed := wr.InWorkDirs(foldPath(secret), home, state)
		if failed {
			t.Fatalf("unexpected failed=true for valid workDir on %q", secret)
		}
		matched := false
		for _, r := range rels {
			if WorkSecret(r) {
				matched = true
			}
		}
		if !matched {
			t.Errorf("expected %q to be treated as work secret (rels=%v)", secret, rels)
		}
	}
	for _, nonSecret := range []string{
		work,
		filepath.Join(work, "scratch"),
		filepath.Join(work, "scratch", "todo_1", "notes.md"),
	} {
		rels, failed := wr.InWorkDirs(foldPath(nonSecret), home, state)
		if failed {
			t.Fatalf("unexpected failed=true for %q", nonSecret)
		}
		for _, r := range rels {
			if WorkSecret(r) {
				t.Errorf("unexpected work secret for %q (rel=%q)", nonSecret, r)
			}
		}
	}

	// Write-guard predicates: only <work>/scratch and descendants are scratch-writable.
	if !wr.IsConfiguredWorkScratch(foldPath(filepath.Join(work, "scratch")), home, state) {
		t.Error("work/scratch should satisfy IsConfiguredWorkScratch")
	}
	if !wr.IsConfiguredWorkScratch(foldPath(filepath.Join(work, "scratch", "todo_1", "a.txt")), home, state) {
		t.Error("work/scratch/todo_1/a.txt should satisfy IsConfiguredWorkScratch")
	}
	for _, denied := range []string{
		work,
		filepath.Join(work, "task-workspaces"),
		filepath.Join(work, "repos"),
		filepath.Join(work, "other"),
	} {
		if wr.IsConfiguredWorkScratch(foldPath(denied), home, state) {
			t.Errorf("%q must not satisfy IsConfiguredWorkScratch", denied)
		}
	}

	// Subtree protection: work dir itself, ancestors, and scratch root are protected; todo subdir is not.
	dummyHomeRel := func(p, h string) (string, bool) {
		rel, ok := strings.CutPrefix(p, foldPath(h)+"/")
		return rel, ok
	}
	for _, protected := range []string{
		filepath.Dir(work),
		work,
		filepath.Join(work, "scratch"),
	} {
		if !wr.HasProtectedWorkDescendant(foldPath(protected), "", false, home, state, dummyHomeRel) {
			t.Errorf("%q must be protected from subtree moves/deletes", protected)
		}
	}
	if wr.HasProtectedWorkDescendant(foldPath(filepath.Join(work, "scratch", "todo_1")), "", false, home, state, dummyHomeRel) {
		t.Error("work/scratch/todo_1 should not trigger HasProtectedWorkDescendant")
	}

	// StateAndWorkDirs appends workDir when valid and caches the slice.
	sw := wr.StateAndWorkDirs(home, state)
	found := false
	for _, d := range sw {
		if filepath.Clean(d) == filepath.Clean(work) {
			found = true
		}
	}
	if !found {
		t.Fatalf("StateAndWorkDirs(%q) missing configured workDir %q", sw, work)
	}
}

func TestWorkDirsInvalidFailsClosed(t *testing.T) {
	home := realTempDir(t)
	state := filepath.Join(home, ".persona")

	// Relative path: error cached, no scratch writability granted.
	t.Setenv(identity.WorkDirEnv, "relative/work")
	var wrRel WorkRoots
	if _, err := wrRel.Dirs(home, state); err == nil {
		t.Fatal("expected error for relative PERSONA_WORK_DIR")
	}
	if wrRel.IsConfiguredWorkScratch(foldPath(filepath.Join(home, "scratch")), home, state) {
		t.Fatal("invalid PERSONA_WORK_DIR must not grant scratch writability")
	}

	// Invalid absolute path (inside state or linked): InWorkDirs fails closed for paths under raw value.
	badAbs := filepath.Join(state, "nested-work")
	t.Setenv(identity.WorkDirEnv, badAbs)
	var wrAbs WorkRoots
	if _, err := wrAbs.Dir(home, state); err == nil {
		t.Fatal("expected error for state-overlapping PERSONA_WORK_DIR")
	}
	target := foldPath(filepath.Join(badAbs, "repos", "r1.git", "config"))
	if _, failed := wrAbs.InWorkDirs(target, home, state); !failed {
		t.Fatalf("InWorkDirs must fail closed (failed=true) for path under invalid raw absolute PERSONA_WORK_DIR")
	}
	if wrAbs.IsConfiguredWorkScratch(foldPath(filepath.Join(badAbs, "scratch", "t1")), home, state) {
		t.Fatal("invalid absolute PERSONA_WORK_DIR must never grant scratch writability")
	}
	if !wrAbs.IsInConfiguredWorkDir(target, home, state) {
		t.Fatal("IsInConfiguredWorkDir must stay true for paths under failed raw absolute PERSONA_WORK_DIR")
	}

	// Symlink / NTFS junction fails closed.
	realDir := filepath.Join(realTempDir(t), "real")
	if err := os.MkdirAll(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS == "windows" {
		junction := filepath.Join(realTempDir(t), "junction")
		if out, err := exec.Command("cmd", "/c", "mklink", "/J", junction, realDir).CombinedOutput(); err != nil {
			t.Fatalf("mklink /J failed: %v: %s", err, out)
		}
		t.Cleanup(func() { _ = os.Remove(junction) })
		t.Setenv(identity.WorkDirEnv, junction)
		var wrJunc WorkRoots
		if _, err := wrJunc.Dirs(home, state); err == nil {
			t.Fatal("expected error for NTFS junction PERSONA_WORK_DIR")
		}
		if _, failed := wrJunc.InWorkDirs(foldPath(filepath.Join(junction, "repos", "r")), home, state); !failed {
			t.Fatal("InWorkDirs must fail closed for NTFS junction PERSONA_WORK_DIR")
		}
	} else {
		link := filepath.Join(realTempDir(t), "link")
		if err := os.Symlink(realDir, link); err == nil {
			t.Setenv(identity.WorkDirEnv, link)
			var wrLink WorkRoots
			if _, err := wrLink.Dirs(home, state); err == nil {
				t.Fatal("expected error for symlinked PERSONA_WORK_DIR")
			}
			if _, failed := wrLink.InWorkDirs(foldPath(filepath.Join(link, "repos", "r")), home, state); !failed {
				t.Fatal("InWorkDirs must fail closed for symlinked PERSONA_WORK_DIR")
			}
		}
	}
}
