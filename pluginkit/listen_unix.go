//go:build unix

package pluginkit

import (
	"fmt"
	"net"
	"os"
	"sync"
	"syscall"
)

// listenUnixMu serializes process-global syscall.Umask swaps across concurrent
// listenUnix calls so overlapping callers cannot bind under a permissive umask
// or leave the process umask permanently set to 0o077.
var listenUnixMu sync.Mutex

// Test hooks for deterministic concurrency and fail-closed socket checks.
var (
	listenUnixAfterUmask func()
	listenUnixLstat      = os.Lstat
	listenUnixChmod      = os.Chmod
)

// listenUnix creates the unix domain socket with a 0077 umask so the node is
// born with no group/other bits (0700 on Linux), verifies the path still refers
// to a socket, and narrows owner bits to 0600 as defense in depth.
func listenUnix(path string) (net.Listener, error) {
	listenUnixMu.Lock()
	defer listenUnixMu.Unlock()

	old := syscall.Umask(0o077)
	defer syscall.Umask(old)

	if listenUnixAfterUmask != nil {
		listenUnixAfterUmask()
	}

	ln, err := net.Listen("unix", path)
	if err != nil {
		return nil, err
	}

	fi, err := listenUnixLstat(path)
	if err != nil {
		disableUnixUnlink(ln)
		_ = ln.Close()
		return nil, fmt.Errorf("pluginkit: stat unix socket %q: %w", path, err)
	}
	if fi.Mode()&os.ModeSocket == 0 {
		disableUnixUnlink(ln)
		_ = ln.Close()
		return nil, fmt.Errorf("pluginkit: %q is not a unix socket (mode %v)", path, fi.Mode())
	}
	if err := listenUnixChmod(path, 0o600); err != nil {
		// Disable automatic unlink on Close and only remove path if it still
		// refers to the exact socket inode we bound, avoiding unlinking a
		// replacement file swapped in after the initial Lstat.
		disableUnixUnlink(ln)
		_ = ln.Close()
		if cur, lerr := listenUnixLstat(path); lerr == nil && cur.Mode()&os.ModeSocket != 0 && os.SameFile(fi, cur) {
			_ = os.Remove(path)
		}
		return nil, fmt.Errorf("pluginkit: chmod unix socket %q: %w", path, err)
	}
	return ln, nil
}

func disableUnixUnlink(ln net.Listener) {
	if ul, ok := ln.(*net.UnixListener); ok {
		ul.SetUnlinkOnClose(false)
	}
}
