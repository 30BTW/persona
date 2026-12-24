package heavydisk

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

func TestPathForDefaultsToTheDataDirectory(t *testing.T) {
	dir := t.TempDir()
	if got, want := PathFor(dir, nil), filepath.Join(dir, FileName); got != want {
		t.Fatalf("PathFor(nil getenv) = %q, want %q", got, want)
	}
	empty := func(string) string { return "" }
	if got, want := PathFor(dir, empty), filepath.Join(dir, FileName); got != want {
		t.Fatalf("PathFor(empty override) = %q, want %q", got, want)
	}
}

func TestPathForHonorsTheEnvironmentOverride(t *testing.T) {
	override := filepath.Join(t.TempDir(), "host", "..", "shared.lock")
	getenv := func(key string) string {
		if key != EnvPath {
			t.Fatalf("PathFor read %q, want %q", key, EnvPath)
		}
		return override
	}
	if got, want := PathFor(t.TempDir(), getenv), filepath.Clean(override); got != want {
		t.Fatalf("PathFor(override) = %q, want %q", got, want)
	}
}

func TestTryAcquireHonorsACancelledContextWithoutTouchingTheDisk(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := New(path).TryAcquire(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("TryAcquire(cancelled) = %v, want context.Canceled", err)
	}
	if _, err := os.Stat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a cancelled TryAcquire created the lock file: %v", err)
	}
	if _, err := New(path).Begin(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("Begin(cancelled) = %v, want context.Canceled", err)
	}
}

func TestNilSessionAndHoldAreNoOps(t *testing.T) {
	var s *Session
	s.Pause()
	s.End()
	if err := s.Resume(context.Background()); err != nil {
		t.Fatalf("nil Session.Resume = %v, want nil", err)
	}
	if s.Held() {
		t.Fatal("nil Session reports Held")
	}
	var h *Hold
	h.Release()
	ctx := context.Background()
	if WithSession(ctx, nil) != ctx {
		t.Fatal("WithSession(nil) wrapped the context")
	}
	if SessionFrom(ctx) != nil {
		t.Fatal("SessionFrom(empty context) returned a session")
	}
}

func TestSessionTravelsOnTheContext(t *testing.T) {
	s, err := New(filepath.Join(t.TempDir(), FileName)).Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer s.End()
	if got := SessionFrom(WithSession(context.Background(), s)); got != s {
		t.Fatalf("SessionFrom(WithSession(s)) = %p, want %p", got, s)
	}
}

func TestHoldersInOneProcessShareOneHold(t *testing.T) {
	l := New(filepath.Join(t.TempDir(), FileName))
	ctx := context.Background()
	a, err := l.TryAcquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b, err := l.TryAcquire(ctx)
	if err != nil {
		t.Fatalf("a second holder in the same process: %v", err)
	}
	a.Release()
	a.Release() // a second release of the same share does nothing
	if got := holders(l); got != 1 {
		t.Fatalf("holders after one release = %d, want 1", got)
	}
	b.Release()
	if got := holders(l); got != 0 {
		t.Fatalf("holders after both releases = %d, want 0", got)
	}
}

func TestConcurrentHoldersAndSessionsAreRaceFree(t *testing.T) {
	l := New(filepath.Join(t.TempDir(), FileName))
	ctx := context.Background()
	start := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for j := 0; j < 50; j++ {
				s, err := l.Begin(ctx)
				if err != nil {
					errs <- err
					return
				}
				s.Pause()
				if err := s.Resume(ctx); err != nil {
					errs <- err
				}
				_ = s.Held()
				s.End()
				s.End()
			}
		}()
	}
	close(start)
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("concurrent holder: %v", err)
	}
	if got := holders(l); got != 0 {
		t.Fatalf("holders after every session ended = %d, want 0", got)
	}
}

func holders(l *Lock) int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.holders
}

// The name is part of the contract with host tools and is repeated where the Manager's packages may not be linked
// (operations/backup, which the hub links; the runtime-path registry and the scheduled backup's classification).
func TestFileNameIsTheRegisteredRuntimePath(t *testing.T) {
	if FileName != ".heavy-disk.lock" {
		t.Fatalf("FileName = %q: change operations/backup's kbHeavyDiskLock, server/internal/update/webdev.py, "+
			"scripts/operations/persona_backup.py and docs/operations/runtime-layout.md with it", FileName)
	}
}
