//go:build windows

package localimage

import (
	"errors"
	"os"
	"path/filepath"

	"golang.org/x/sys/windows"

	"github.com/nwverse/persona/server/internal/localpath"
)

// openedFilePath reads the kernel-resolved path bound directly to f's open Windows handle.
func openedFilePath(f *os.File) (path string, ok bool, requireExact bool, err error) {
	raw, err := f.SyscallConn()
	if err != nil {
		return "", false, false, err
	}
	var out string
	var callErr error
	if err := raw.Control(func(fd uintptr) {
		h := windows.Handle(fd)
		buf := make([]uint16, windows.MAX_PATH)
		for {
			n, err := windows.GetFinalPathNameByHandle(h, &buf[0], uint32(len(buf)), 0)
			if err != nil {
				callErr = err
				return
			}
			if int(n) < len(buf) {
				out = localpath.StripWinExtendedPath(windows.UTF16ToString(buf[:n]))
				return
			}
			if n > 1<<15 {
				callErr = errors.New("opened image file path exceeds maximum length")
				return
			}
			buf = make([]uint16, n+1)
		}
	}); err != nil {
		return "", false, false, err
	}
	if callErr != nil {
		return "", false, false, callErr
	}
	if out == "" || !filepath.IsAbs(out) {
		return "", false, false, errors.New("opened image file has no valid path")
	}
	return filepath.Clean(out), true, false, nil
}
