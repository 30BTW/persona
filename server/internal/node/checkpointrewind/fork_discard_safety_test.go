package checkpointrewind

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"

	"pgregory.net/rapid"
)

func TestWithinDirAndDiscardRejectSymlinkEscapes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink test")
	}
	dir, port := newRepo(t)
	port.write("a.txt", "base\n")
	mustGit(t, port, "add", "-A")
	mustGit(t, port, "commit", "-q", "-m", "base")
	port.snapshot(1)

	outside := t.TempDir()
	if err := os.MkdirAll(port.base, 0o755); err != nil {
		t.Fatal(err)
	}
	escapeLink := filepath.Join(port.base, "escape")
	if err := os.Symlink(outside, escapeLink); err != nil {
		t.Fatal(err)
	}

	mustGit(t, port, "branch", "persona/fork/sess/1-abc")
	escapedMissing := filepath.Join(escapeLink, ForkFolderPrefix+"deadbeef")
	if withinDir(port.base, escapedMissing) {
		t.Fatalf("withinDir(%q, %q) = true for non-existent target through escaping symlink", port.base, escapedMissing)
	}
	if _, err := DiscardWorktree(context.Background(), port, escapedMissing, "persona/fork/sess/1-abc", dir); err == nil {
		t.Fatalf("DiscardWorktree accepted symlink-escaped missing path %q", escapedMissing)
	}
	if exists, err := branchExists(context.Background(), port.Git, dir, "persona/fork/sess/1-abc"); err != nil || !exists {
		t.Fatalf("fork branch was deleted through symlink-escaped path (exists=%v err=%v)", exists, err)
	}
}

func TestForkToWorktreeRejectsSymlinkIntoRepoBase(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink test")
	}
	dir, port := newRepo(t)
	port.write("a.txt", "base\n")
	mustGit(t, port, "add", "-A")
	mustGit(t, port, "commit", "-q", "-m", "base")
	port.snapshot(1)

	outside := t.TempDir()
	repoLink := filepath.Join(outside, "repo-link")
	if err := os.Symlink(dir, repoLink); err != nil {
		t.Fatal(err)
	}
	// Non-existent worktree base under a symlink pointing into the repository must be refused.
	port.base = filepath.Join(repoLink, "forks")
	if _, err := ForkToWorktree(context.Background(), port, "session-1", 1, dir, ""); err == nil {
		t.Fatalf("ForkToWorktree accepted non-existent base %q inside symlinked repo", port.base)
	}
	// Worktree base equal to the repository root itself must also be refused.
	port.base = dir
	if _, err := ForkToWorktree(context.Background(), port, "session-1", 1, dir, ""); err == nil {
		t.Fatalf("ForkToWorktree accepted base equal to repository root %q", port.base)
	}
}

func TestWithinDirSymlinkEscapeProperty(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlink test")
	}
	base := t.TempDir()
	outside := t.TempDir()
	link := filepath.Join(base, "sublink")
	if err := os.Symlink(outside, link); err != nil {
		t.Fatal(err)
	}
	rapid.Check(t, func(t *rapid.T) {
		depth := rapid.IntRange(1, 3).Draw(t, "depth")
		parts := []string{link}
		for i := 0; i < depth; i++ {
			seg := rapid.SampledFrom([]string{"fork-1", "a", "nested", "leaf"}).Draw(t, "seg")
			parts = append(parts, seg)
		}
		target := filepath.Join(parts...)
		if withinDir(base, target) {
			t.Fatalf("withinDir(%q, %q) = true for symlink escape", base, target)
		}
		safeTarget := filepath.Join(base, ForkFolderPrefix+rapid.SampledFrom([]string{"aa11", "bb22", "cc33"}).Draw(t, "tok"))
		if !withinDir(base, safeTarget) {
			t.Fatalf("withinDir(%q, %q) = false for valid non-existent child", base, safeTarget)
		}
	})
}

type lockProbePort struct {
	root           string
	worktree       string
	commonDir      string
	worktreeGitDir string
	base           string
	branch         string
	inMutation     chan struct{}
	release        chan struct{}
	worktreeRm     atomic.Bool
	branchDeleted  atomic.Bool
}

func (p *lockProbePort) signalAndWait() {
	if p.inMutation != nil {
		select {
		case p.inMutation <- struct{}{}:
		default:
		}
	}
	if p.release != nil {
		<-p.release
	}
}

func (p *lockProbePort) Git(_ context.Context, dir string, _ []string, args ...string) (string, error) {
	joined := strings.Join(args, " ")
	switch {
	case joined == "rev-parse --show-toplevel":
		if dir == p.worktree {
			return p.worktree + "\n", nil
		}
		return p.root + "\n", nil
	case joined == "rev-parse --absolute-git-dir":
		if dir == p.worktree {
			return p.worktreeGitDir + "\n", nil
		}
		return p.commonDir + "\n", nil
	case joined == "rev-parse --git-common-dir":
		return p.commonDir + "\n", nil
	case joined == "branch --show-current":
		return p.branch + "\n", nil
	case joined == "worktree list --porcelain":
		return "worktree " + p.root + "\nbranch refs/heads/main\n", nil
	case strings.HasPrefix(joined, "worktree remove --force -- "):
		p.worktreeRm.Store(true)
		p.signalAndWait()
		return "", nil
	case strings.HasPrefix(joined, "show-ref --verify --quiet "):
		return "", nil
	case strings.HasPrefix(joined, "branch -D "):
		p.branchDeleted.Store(true)
		if p.worktree == "" {
			p.signalAndWait()
		}
		return "", nil
	default:
		return "", nil
	}
}

func (p *lockProbePort) GitDir(cwd string) (string, error) { return cwd, nil }
func (p *lockProbePort) SessionCwd(string) string          { return "" }
func (p *lockProbePort) GitInput(context.Context, string, []string, io.Reader, ...string) (string, error) {
	return "", nil
}
func (p *lockProbePort) WorktreeBase(string) string { return p.base }

func isRepoLockHeld(repo string) bool {
	repoLocks.mu.Lock()
	mu := repoLocks.m[repo]
	repoLocks.mu.Unlock()
	if mu == nil {
		return false
	}
	if mu.TryLock() {
		mu.Unlock()
		return false
	}
	return true
}

func TestDiscardWorktreeSerializesWithRepoLock(t *testing.T) {
	t.Run("missing worktree path holds repo lock during branch deletion", func(t *testing.T) {
		dir := t.TempDir()
		base := t.TempDir()
		commonDir := filepath.Join(dir, ".git")
		missingPath := filepath.Join(base, ForkFolderPrefix+"locked")
		branch := ForkBranchPrefix + "sess/1-a"
		port := &lockProbePort{
			root:       dir,
			commonDir:  commonDir,
			base:       base,
			branch:     branch,
			inMutation: make(chan struct{}, 1),
			release:    make(chan struct{}),
		}

		done := make(chan error, 1)
		go func() {
			_, err := DiscardWorktree(context.Background(), port, missingPath, branch, dir)
			done <- err
		}()
		<-port.inMutation
		held := isRepoLockHeld(commonDir)
		close(port.release)
		if err := <-done; err != nil {
			t.Fatalf("DiscardWorktree failed: %v", err)
		}
		if !held {
			t.Fatalf("DiscardWorktree deleted branch without holding Lock(%q)", commonDir)
		}
		if isRepoLockHeld(commonDir) {
			t.Fatalf("DiscardWorktree leaked Lock(%q) after returning", commonDir)
		}
		if !port.branchDeleted.Load() {
			t.Fatalf("DiscardWorktree did not delete branch")
		}
	})

	t.Run("existing worktree path holds repo lock during worktree removal", func(t *testing.T) {
		dir := t.TempDir()
		base := t.TempDir()
		commonDir := filepath.Join(dir, ".git")
		wtPath := filepath.Join(base, ForkFolderPrefix+"existing")
		if err := os.MkdirAll(wtPath, 0o755); err != nil {
			t.Fatal(err)
		}
		branch := ForkBranchPrefix + "sess/1-b"
		port := &lockProbePort{
			root:           dir,
			worktree:       wtPath,
			commonDir:      commonDir,
			worktreeGitDir: filepath.Join(commonDir, "worktrees", "fork-existing"),
			base:           base,
			branch:         branch,
			inMutation:     make(chan struct{}, 1),
			release:        make(chan struct{}),
		}

		done := make(chan error, 1)
		go func() {
			_, err := DiscardWorktree(context.Background(), port, wtPath, branch, dir)
			done <- err
		}()
		<-port.inMutation
		held := isRepoLockHeld(commonDir)
		close(port.release)
		if err := <-done; err != nil {
			t.Fatalf("DiscardWorktree failed: %v", err)
		}
		if !held {
			t.Fatalf("DiscardWorktree removed worktree without holding Lock(%q)", commonDir)
		}
		if isRepoLockHeld(commonDir) {
			t.Fatalf("DiscardWorktree leaked Lock(%q) after returning", commonDir)
		}
		if !port.worktreeRm.Load() || !port.branchDeleted.Load() {
			t.Fatalf("DiscardWorktree did not complete removal (wt=%v branch=%v)", port.worktreeRm.Load(), port.branchDeleted.Load())
		}
	})
}
