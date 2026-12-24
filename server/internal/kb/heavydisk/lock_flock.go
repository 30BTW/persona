//go:build linux || darwin || freebsd || netbsd || openbsd || dragonfly

package heavydisk

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
)

// CrossProcess reports whether the lock excludes other processes on this platform.
const CrossProcess = true

// tryLock opens the lock file and takes LOCK_EX|LOCK_NB on it. O_RDONLY|O_CREATE never truncates an existing file
// and leaves its mode as it is; a file that exists in a directory this process may not write, or on a read-only
// file system, is opened again without O_CREATE.
func tryLock(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|os.O_CREATE, 0o600)
	if err != nil && (errors.Is(err, fs.ErrPermission) || errors.Is(err, syscall.EROFS)) {
		if g, gerr := os.OpenFile(path, os.O_RDONLY, 0); gerr == nil {
			f, err = g, nil
		}
	}
	if err != nil {
		return nil, err
	}
	for {
		err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if !errors.Is(err, syscall.EINTR) {
			break
		}
	}
	if err != nil {
		_ = f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, ErrBusy
		}
		return nil, &os.PathError{Op: "flock", Path: path, Err: err}
	}
	return f, nil
}

// unlock is LOCK_UN and close: the file stays where it is, with the inode the other processes lock.
func unlock(f *os.File) {
	if f == nil {
		return
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	_ = f.Close()
}
