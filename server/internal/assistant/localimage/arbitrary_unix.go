//go:build unix

package localimage

import (
	"errors"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

// openArbitraryResolved walks every path component of an already-resolved absolute path from "/"
// using openat with O_NOFOLLOW so neither an ancestor directory nor the leaf can be swapped to a
// symlink during open. O_NONBLOCK keeps a raced-in FIFO or device from blocking before fstat.
func openArbitraryResolved(resolvedAbs string) (*os.File, error) {
	clean := filepath.Clean(resolvedAbs)
	if !filepath.IsAbs(clean) || clean == "/" {
		return nil, errNotRegularArbitrary
	}
	parts := strings.FieldsFunc(clean, func(r rune) bool { return r == '/' })
	if len(parts) == 0 {
		return nil, errNotRegularArbitrary
	}
	const baseFlags = unix.O_RDONLY | unix.O_CLOEXEC | unix.O_NOFOLLOW | unix.O_NONBLOCK
	fd, err := unix.Open("/", unix.O_RDONLY|unix.O_CLOEXEC|unix.O_DIRECTORY, 0)
	if err != nil {
		return nil, err
	}
	for i, part := range parts {
		flags := baseFlags
		if i < len(parts)-1 {
			flags |= unix.O_DIRECTORY
		}
		next, err := unix.Openat(fd, part, flags, 0)
		_ = unix.Close(fd)
		if err != nil {
			if i < len(parts)-1 && (errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR)) {
				return nil, &arbitraryPathChangedError{err: err}
			}
			return nil, err
		}
		fd = next
	}
	return os.NewFile(uintptr(fd), clean), nil
}

func isSymlinkOpenError(err error) bool {
	return errors.Is(err, unix.ELOOP) || errors.Is(err, errSymlinkArbitrary)
}
