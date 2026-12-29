//go:build linux

package localimage

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// openedFilePath reads the kernel-resolved dentry path bound directly to f's file descriptor.
// Linux /proc/self/fd/<fd> reflects the exact dentry opened (not an arbitrary sibling hardlink),
// so callers can also require exact match against the opened target path.
func openedFilePath(f *os.File) (path string, ok bool, requireExact bool, err error) {
	raw, err := f.SyscallConn()
	if err != nil {
		return "", false, false, err
	}
	var link string
	var readErr error
	if err := raw.Control(func(fd uintptr) {
		link, readErr = os.Readlink(fmt.Sprintf("/proc/self/fd/%d", fd))
	}); err != nil {
		return "", false, false, err
	}
	if readErr != nil {
		return "", false, false, readErr
	}
	if strings.HasSuffix(link, " (deleted)") || !filepath.IsAbs(link) {
		return "", false, false, errors.New("opened image file is no longer linked at a valid path")
	}
	return filepath.Clean(link), true, true, nil
}
