//go:build !windows

package sandboxmedia

import (
	"os"

	"golang.org/x/sys/unix"
)

// openHostFile opens a host source file without following its final symlink.
// The descriptor is non-blocking and close-on-exec, matching the sandboxed
// extension's own open flags.
func openHostFile(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}

// openStagedFile opens a file the hub created itself. It still rejects a
// final symlink so a swapped staging entry cannot be read.
func openStagedFile(path string) (*os.File, error) {
	fd, err := unix.Open(path, unix.O_RDONLY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}
