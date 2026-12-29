//go:build windows

//persona:layer library
package main

import "os"

// Windows is not a supported runtime target for hub-backup (see persona-extension.json).
// These stubs keep the package buildable for cross-platform vet and test compilation.
func lockFileExclusive(_ *os.File) error { return nil }

func unlockFile(_ *os.File) {}

func isFileLockBusy(_ error) bool { return false }
