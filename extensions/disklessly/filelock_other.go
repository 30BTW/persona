//go:build !windows && !(darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd)

package main

import (
	"errors"
	"os"
)

var errLockUnsupported = errors.New("file locking is not supported on this platform")

func lockFileExclusive(*os.File) error { return errLockUnsupported }
func unlockFile(*os.File) error        { return nil }

// openLockFile opens the store's lock file and refuses a non-regular target.
func openLockFile(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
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
