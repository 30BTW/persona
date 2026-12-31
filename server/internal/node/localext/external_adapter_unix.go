//go:build !windows

package localext

import (
	"os"

	"golang.org/x/sys/unix"
)

func externalAdapterPlatformSupported() bool { return true }

// Production always checks from the OS root. A test may substitute its own owned
// fixture root when the host's root or non-sticky temporary directory is untrusted.
var externalAdapterTrustRoot = "/"

// The final registry file must not be a symlink. Ancestors (including macOS's
// /var and /tmp aliases), fixed programs and fixed script paths may be links,
// but every link and every directory traversed must still be locally trusted.
func externalAdapterTrustedPath(name string, executable, finalLink bool) (string, error) {
	return TrustedPath(name, externalAdapterTrustRoot, executable, finalLink)
}

// OpenTrustedConfig opens a local configuration file whose whole path is trusted, and returns its canonical path. The
// descriptor is checked again after opening, so a file swapped in between is refused.
func OpenTrustedConfig(name string) (*os.File, string, error) {
	canonical, err := externalAdapterTrustedPath(name, false, false)
	if err != nil {
		return nil, "", err
	}
	fd, err := unix.Open(canonical, unix.O_RDONLY|unix.O_CLOEXEC|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return nil, "", ExternalAdapterFailure("adapter_config_conflict")
	}
	f := os.NewFile(uintptr(fd), canonical)
	info, err := f.Stat()
	pathInfo, pathErr := os.Lstat(canonical)
	if err != nil || pathErr != nil || !TrustedInfo(info, false, false) || !os.SameFile(info, pathInfo) {
		f.Close()
		return nil, "", ExternalAdapterFailure("adapter_config_conflict")
	}
	return f, canonical, nil
}
