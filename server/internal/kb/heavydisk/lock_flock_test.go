//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package heavydisk

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// external stands for a host tool: its own descriptor on the same file, locked with flock(2) directly.
type external struct {
	t *testing.T
	f *os.File
}

func openExternal(t *testing.T, path string) *external {
	t.Helper()
	f, err := os.OpenFile(path, os.O_RDONLY, 0)
	if err != nil {
		t.Fatalf("external open: %v", err)
	}
	t.Cleanup(func() { _ = f.Close() })
	return &external{t: t, f: f}
}

func (x *external) try() error {
	return syscall.Flock(int(x.f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
}

func (x *external) lock() {
	x.t.Helper()
	if err := x.try(); err != nil {
		x.t.Fatalf("external LOCK_EX|LOCK_NB: %v", err)
	}
}

func (x *external) unlock() {
	x.t.Helper()
	if err := syscall.Flock(int(x.f.Fd()), syscall.LOCK_UN); err != nil {
		x.t.Fatalf("external LOCK_UN: %v", err)
	}
}

func writeLockFile(t *testing.T, path string, mode os.FileMode) os.FileInfo {
	t.Helper()
	if err := os.WriteFile(path, []byte("host tool marker\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi
}

// sameFileUntouched checks the contract the host tools rely on: one inode, its content and its mode as they were.
func sameFileUntouched(t *testing.T, path string, before os.FileInfo) {
	t.Helper()
	after, err := os.Stat(path)
	if err != nil {
		t.Fatalf("the lock file is gone: %v", err)
	}
	if !os.SameFile(before, after) {
		t.Fatal("the lock file's inode changed")
	}
	if after.Size() != before.Size() {
		t.Fatalf("the lock file's size changed from %d to %d (truncated?)", before.Size(), after.Size())
	}
	if after.Mode() != before.Mode() {
		t.Fatalf("the lock file's mode changed from %v to %v", before.Mode(), after.Mode())
	}
}

func TestTwoDescriptorsOnTheSameInodeExcludeEachOther(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	ctx := context.Background()
	a, b := New(path), New(path) // two Locks: two open file descriptions, as two processes have
	ha, err := a.TryAcquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := b.TryAcquire(ctx); !errors.Is(err, ErrBusy) {
		t.Fatalf("second descriptor while the first holds: %v, want ErrBusy", err)
	}
	ha.Release()
	hb, err := b.TryAcquire(ctx)
	if err != nil {
		t.Fatalf("second descriptor after the first released: %v", err)
	}
	if _, err := a.TryAcquire(ctx); !errors.Is(err, ErrBusy) {
		t.Fatalf("first descriptor while the second holds: %v, want ErrBusy", err)
	}
	hb.Release()
}

func TestAnExternalHolderMakesTryAcquireBusyUntilItUnlocks(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	before := writeLockFile(t, path, 0o600)
	x := openExternal(t, path)
	x.lock()
	l := New(path)
	if _, err := l.TryAcquire(context.Background()); !errors.Is(err, ErrBusy) {
		t.Fatalf("TryAcquire while the host tool holds: %v, want ErrBusy", err)
	}
	if got := holders(l); got != 0 {
		t.Fatalf("a busy TryAcquire left %d holder(s)", got)
	}
	x.unlock()
	h, err := l.TryAcquire(context.Background())
	if err != nil {
		t.Fatalf("TryAcquire after the host tool unlocked: %v", err)
	}
	if err := x.try(); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatalf("host tool while Persona holds: %v, want EWOULDBLOCK", err)
	}
	h.Release()
	x.lock()
	x.unlock()
	sameFileUntouched(t, path, before)
}

func TestOpeningAndReleasingKeepTheInodeAndNeverRemoveTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	before := writeLockFile(t, path, 0o600)
	l := New(path)
	for i := 0; i < 3; i++ {
		s, err := l.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		s.Pause()
		if err := s.Resume(context.Background()); err != nil {
			t.Fatal(err)
		}
		s.End()
		sameFileUntouched(t, path, before)
	}
}

func TestAMissingLockFileIsCreatedPrivateAndKeptAfterRelease(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	h, err := New(path).TryAcquire(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	created, err := os.Stat(path)
	if err != nil {
		t.Fatalf("the lock file was not created: %v", err)
	}
	if perm := created.Mode().Perm(); perm&0o077 != 0 {
		t.Fatalf("the created lock file is readable by others: %v", perm)
	}
	h.Release()
	sameFileUntouched(t, path, created)
}

func TestAnExistingReadOnlyLockFileIsCompatible(t *testing.T) {
	for _, mode := range []os.FileMode{0o600, 0o400} {
		t.Run(mode.String(), func(t *testing.T) {
			dir := t.TempDir()
			path := filepath.Join(dir, FileName)
			before := writeLockFile(t, path, mode)
			// A directory the process may not write: only an open without O_CREATE can succeed.
			if err := os.Chmod(dir, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
			l := New(path)
			h, err := l.TryAcquire(context.Background())
			if err != nil {
				t.Fatalf("TryAcquire on an existing %v file: %v", mode, err)
			}
			x := openExternal(t, path)
			if err := x.try(); !errors.Is(err, syscall.EWOULDBLOCK) {
				t.Fatalf("host tool while Persona holds a read-only descriptor: %v, want EWOULDBLOCK", err)
			}
			h.Release()
			x.lock()
			x.unlock()
			sameFileUntouched(t, path, before)
		})
	}
}

func TestTheLastInProcessHolderUnlocksTheFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	l := New(path)
	ctx := context.Background()
	a, err := l.TryAcquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	b, err := l.TryAcquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	x := openExternal(t, path)
	a.Release()
	if err := x.try(); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatalf("host tool while one in-process holder remains: %v, want EWOULDBLOCK", err)
	}
	b.Release()
	x.lock()
	x.unlock()
}

func TestAPausedSessionLetsTheHostInAndResumeReportsBusy(t *testing.T) {
	path := filepath.Join(t.TempDir(), FileName)
	ctx := context.Background()
	s, err := New(path).Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.End()
	x := openExternal(t, path)
	s.Pause()
	if s.Held() {
		t.Fatal("a paused session reports Held")
	}
	x.lock()
	if err := s.Resume(ctx); !errors.Is(err, ErrBusy) {
		t.Fatalf("Resume while the host tool holds: %v, want ErrBusy", err)
	}
	if s.Held() {
		t.Fatal("a session whose Resume failed reports Held")
	}
	x.unlock()
	if err := s.Resume(ctx); err != nil {
		t.Fatalf("Resume after the host tool unlocked: %v", err)
	}
	if !s.Held() {
		t.Fatal("a resumed session does not report Held")
	}
	if err := x.try(); !errors.Is(err, syscall.EWOULDBLOCK) {
		t.Fatalf("host tool after Resume: %v, want EWOULDBLOCK", err)
	}
	cancelled, cancel := context.WithCancel(ctx)
	cancel()
	if err := s.Resume(cancelled); err != nil {
		t.Fatalf("Resume of a session that holds: %v, want nil", err)
	}
}

func TestCrossProcessOnFlockPlatforms(t *testing.T) {
	if !CrossProcess {
		t.Fatal("flock platforms must exclude other processes")
	}
}
