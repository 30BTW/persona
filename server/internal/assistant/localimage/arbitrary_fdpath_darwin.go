//go:build darwin

package localimage

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"unsafe"
)

// openedFilePath reads the kernel-resolved path bound directly to f's file descriptor via F_GETPATH.
func openedFilePath(f *os.File) (path string, ok bool, requireExact bool, err error) {
	raw, err := f.SyscallConn()
	if err != nil {
		return "", false, false, err
	}
	var buf [1024]byte
	var errno syscall.Errno
	if err := raw.Control(func(fd uintptr) {
		_, _, errno = syscall.Syscall(syscall.SYS_FCNTL, fd, syscall.F_GETPATH, uintptr(unsafe.Pointer(&buf[0])))
	}); err != nil {
		return "", false, false, err
	}
	if errno != 0 {
		return "", false, false, errno
	}
	n := bytes.IndexByte(buf[:], 0)
	if n <= 0 {
		return "", false, false, errors.New("opened image file has no valid path")
	}
	p := string(buf[:n])
	if !filepath.IsAbs(p) {
		return "", false, false, errors.New("opened image file path is not absolute")
	}
	return filepath.Clean(p), true, false, nil
}
