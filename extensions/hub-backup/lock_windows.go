//go:build windows

//persona:layer library
package main

import (
	"errors"
	"os"
)

// Windows is not a supported runtime target for hub-backup (see persona-extension.json).
// These stubs keep the package buildable for cross-platform vet and test compilation.
func lockFileExclusive(_ *os.File) error { return nil }

func unlockFile(_ *os.File) {}

func isFileLockBusy(_ error) bool { return false }

func openFileNoFollow(path string, flag int, perm os.FileMode) (*os.File, error) {
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSymlink != 0 {
		return nil, errors.New("refusing to follow symlink")
	}
	return os.OpenFile(path, flag, perm)
}
