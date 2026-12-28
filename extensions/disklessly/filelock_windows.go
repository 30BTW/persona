//go:build windows

package main

import (
	"os"
	"runtime"
	"syscall"
	"unsafe"
)

var (
	kernel32         = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = kernel32.NewProc("LockFileEx")
	procUnlockFileEx = kernel32.NewProc("UnlockFileEx")
)

const lockfileExclusiveLock = 0x00000002

// lockFileExclusive waits for an exclusive lock on f. Closing f releases it.
func lockFileExclusive(f *os.File) error { return lockFileEx(f, 0) }

// unlockFile releases a lock taken by lockFileExclusive.
func unlockFile(f *os.File) error {
	defer runtime.KeepAlive(f)
	var ol syscall.Overlapped
	r1, _, err := procUnlockFileEx.Call(f.Fd(), 0, 1, 0, uintptr(unsafe.Pointer(&ol)))
	if r1 == 0 {
		if errno, ok := err.(syscall.Errno); ok && errno == 0 {
			return syscall.EINVAL
		}
		return err
	}
	return nil
}

func lockFileEx(f *os.File, flags uintptr) error {
	defer runtime.KeepAlive(f)
	var ol syscall.Overlapped
	r1, _, err := procLockFileEx.Call(
		f.Fd(),
		lockfileExclusiveLock|flags,
		0,
		1,
		0,
		uintptr(unsafe.Pointer(&ol)),
	)
	if r1 == 0 {
		if errno, ok := err.(syscall.Errno); ok && errno == 0 {
			return syscall.EINVAL
		}
		return err
	}
	return nil
}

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
