//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package causaltrace

import (
	"os"
	"syscall"
)

// Hub slots and the built-in manager can share a home. Lock the stable
// directory inode across the size check, rename and append.
func lockSampleDir(dir string) (func(), error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		f.Close()
		return nil, err
	}
	return func() { f.Close() }, nil
}
