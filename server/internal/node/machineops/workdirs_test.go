package machineops

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/identity"
)

func TestWorkDirsUnset(t *testing.T) {
	home := t.TempDir()
	state := filepath.Join(home, ".persona")
	_ = os.Unsetenv(identity.WorkDirEnv)
	_ = os.Unsetenv("JARVIS_WORK_DIR")

	dirs, err := WorkDirs(home, state)
	if err != nil || len(dirs) != 0 {
		t.Fatalf("WorkDirs unset: got (%v, %v), want (nil, nil)", dirs, err)
	}
	if IsConfiguredWorkScratch(foldPath(filepath.Join(home, "other", "scratch")), home, state) {
		t.Fatal("IsConfiguredWorkScratch must be false when unset")
	}
	if InWorkDirs(foldPath(filepath.Join(home, "other", "repos", "r")), home, state) != nil {
		t.Fatal("InWorkDirs must be nil when unset")
	}
}

func TestWorkDirsConfiguredGuards(t *testing.T) {
	home := t.TempDir()
	state := filepath.Join(home, ".persona")
	work := filepath.Join(t.TempDir(), "persona-work")
	if err := os.MkdirAll(work, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv(identity.WorkDirEnv, work)

	// task-workspaces and repos under work root are secret; scratch is not.
	for _, secret := range []string{
		filepath.Join(work, "task-workspaces"),
		filepath.Join(work, "task-workspaces", "abc", "receipt.json"),
		filepath.Join(work, "repos"),
		filepath.Join(work, "repos", "repo1.git", "config"),
	} {
		rels := InWorkDirs(foldPath(secret), home, state)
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
		for _, r := range InWorkDirs(foldPath(nonSecret), home, state) {
			if WorkSecret(r) {
				t.Errorf("unexpected work secret for %q (rel=%q)", nonSecret, r)
			}
		}
	}

	// Write-guard predicates: only <work>/scratch and descendants are scratch-writable.
	if !IsConfiguredWorkScratch(foldPath(filepath.Join(work, "scratch")), home, state) {
		t.Error("work/scratch should satisfy IsConfiguredWorkScratch")
	}
	if !IsConfiguredWorkScratch(foldPath(filepath.Join(work, "scratch", "todo_1", "a.txt")), home, state) {
		t.Error("work/scratch/todo_1/a.txt should satisfy IsConfiguredWorkScratch")
	}
	for _, denied := range []string{
		work,
		filepath.Join(work, "task-workspaces"),
		filepath.Join(work, "repos"),
		filepath.Join(work, "other"),
	} {
		if IsConfiguredWorkScratch(foldPath(denied), home, state) {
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
		if !HasProtectedWorkDescendant(foldPath(protected), "", false, home, state, dummyHomeRel) {
			t.Errorf("%q must be protected from subtree moves/deletes", protected)
		}
	}
	if HasProtectedWorkDescendant(foldPath(filepath.Join(work, "scratch", "todo_1")), "", false, home, state, dummyHomeRel) {
		t.Error("work/scratch/todo_1 should not trigger HasProtectedWorkDescendant")
	}

	// StateAndWorkDirs appends workDir when valid.
	sw := StateAndWorkDirs(home, state)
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
	home := t.TempDir()
	state := filepath.Join(home, ".persona")
	bad := "relative/work"
	t.Setenv(identity.WorkDirEnv, bad)
	if _, err := WorkDirs(home, state); err == nil {
		t.Fatal("expected error for relative PERSONA_WORK_DIR")
	}
	if IsConfiguredWorkScratch(foldPath(filepath.Join(home, "scratch")), home, state) {
		t.Fatal("invalid PERSONA_WORK_DIR must not grant scratch writability")
	}
	if runtime.GOOS != "windows" {
		realDir := filepath.Join(t.TempDir(), "real")
		_ = os.MkdirAll(realDir, 0o700)
		link := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(realDir, link); err == nil {
			t.Setenv(identity.WorkDirEnv, link)
			if _, err := WorkDirs(home, state); err == nil {
				t.Fatal("expected error for symlinked PERSONA_WORK_DIR")
			}
		}
	}
}
