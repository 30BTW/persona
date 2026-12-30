package node

import (
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestCodexProjectRootBoundsBlockedCwd(t *testing.T) {
	blockedDir := filepath.Join(t.TempDir(), "blocked-mount")
	healthyDir := t.TempDir()

	entered := make(chan struct{})
	release := make(chan struct{})
	var enterOnce, releaseOnce sync.Once
	oldResolve := codexProjectResolve
	codexProjectRoots.Lock()
	oldWait := codexProjectRoots.probeWait
	codexProjectRoots.probeWait = 30 * time.Millisecond
	codexProjectRoots.Unlock()

	codexProjectResolve = func(clean string) (string, string) {
		if clean == filepath.Clean(blockedDir) {
			enterOnce.Do(func() { close(entered) })
			<-release
			return clean, clean
		}
		return oldResolve(clean)
	}
	t.Cleanup(func() {
		releaseOnce.Do(func() { close(release) })
		// Drain pending worker for blockedDir cleanly.
		codexProjectRoots.Lock()
		p := codexProjectRoots.pending[filepath.Clean(blockedDir)]
		codexProjectRoots.probeWait = oldWait
		codexProjectRoots.Unlock()
		if p != nil {
			<-p.done
		}
		codexProjectResolve = oldResolve
	})

	start := time.Now()
	if got := codexProjectRoot(blockedDir, map[string]string{}); got != filepath.Clean(blockedDir) {
		t.Fatalf("first blocked lookup = %q, want %q", got, filepath.Clean(blockedDir))
	}
	if took := time.Since(start); took > time.Second {
		t.Fatalf("first blocked lookup stalled for %v", took)
	}
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("blocked resolve never started")
	}

	// Second call skips immediately without waiting again, and healthy dirs still resolve.
	secondStart := time.Now()
	if got := codexProjectRoot(blockedDir, map[string]string{}); got != filepath.Clean(blockedDir) {
		t.Fatalf("second blocked lookup = %q", got)
	}
	if took := time.Since(secondStart); took > 100*time.Millisecond {
		t.Fatalf("already-stalled cwd waited %v", took)
	}
	if got := codexProjectRoot(healthyDir, map[string]string{}); got != realPath(healthyDir) {
		t.Fatalf("healthy dir = %q, want %q", got, realPath(healthyDir))
	}
}
