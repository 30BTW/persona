package main

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
)

const windowsErrorPrivilegeNotHeld = syscall.Errno(1314)

// symlinkCreationUnavailable reports a symlink call refused only because the environment lacks the
// privilege (unprivileged Windows, or a restricted filesystem), not a test bug.
func symlinkCreationUnavailable(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, os.ErrPermission) || os.IsPermission(err) {
		return true
	}
	var errno syscall.Errno
	return runtime.GOOS == "windows" && errors.As(err, &errno) && errno == windowsErrorPrivilegeNotHeld
}

// symlinksAvailable probes symlink creation once so a test skips only its symlink step where the
// platform refuses it.
func symlinksAvailable(t *testing.T) bool {
	t.Helper()
	dir := t.TempDir()
	target := filepath.Join(dir, "target")
	if err := os.WriteFile(target, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "link")); err != nil {
		if symlinkCreationUnavailable(err) {
			return false
		}
		t.Fatalf("symlink probe failed: %v", err)
	}
	return true
}

// createSymlink creates target -> link, returning false only when the platform refuses symlinks for
// lack of privilege; any other failure fails the test.
func createSymlink(t *testing.T, target, link string) bool {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		if symlinkCreationUnavailable(err) {
			return false
		}
		t.Fatalf("create symlink %s -> %s: %v", link, target, err)
	}
	return true
}
