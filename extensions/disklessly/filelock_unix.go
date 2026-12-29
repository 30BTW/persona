//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package main

import (
	"errors"
	"os"
	"syscall"
)

// lockFileExclusive waits for an exclusive advisory lock on f. Closing f releases it.
func lockFileExclusive(f *os.File) error {
	for {
		err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}

// unlockFile releases a lock taken by lockFileExclusive.
func unlockFile(f *os.File) error { return syscall.Flock(int(f.Fd()), syscall.LOCK_UN) }

// openLockFile opens the store's lock file without following a trailing symlink and refuses a
// non-regular target, so a FIFO or device cannot stand in for it.
func openLockFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR|openNoFollowFlag|openNonBlockFlag, 0o600)
	if err != nil {
		if errors.Is(err, syscall.ELOOP) {
			return nil, errNotRegularFile
		}
		return nil, withoutPath(err)
	}
	info, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, withoutPath(err)
	}
	if !info.Mode().IsRegular() {
		_ = f.Close()
		return nil, errNotRegularFile
	}
	return f, nil
}
