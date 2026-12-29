//go:build unix

package office

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

// probeOutputTarget checks whether abs is an existing writable regular file
// without following a symlink or blocking on a FIFO across the Lstat-to-Open
// window. A symlink or non-regular entry returns (nil, nil) so replaceFile
// atomically replaces the directory entry without opening its target.
func probeOutputTarget(abs string) (*os.FileMode, error) {
	st, err := os.Lstat(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	if st.IsDir() {
		return nil, fmt.Errorf("%s is a directory", abs)
	}
	if !st.Mode().IsRegular() {
		return nil, nil
	}
	f, err := os.OpenFile(abs, syscall.O_WRONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		// Concurrently replaced with a symlink, FIFO without a reader, or removed:
		// let replaceFile treat it as a fresh replacement without touching any link target.
		if errors.Is(err, syscall.ELOOP) || errors.Is(err, syscall.ENXIO) || errors.Is(err, os.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() || !os.SameFile(st, fi) {
		return nil, nil
	}
	perm := fi.Mode().Perm()
	return &perm, nil
}
