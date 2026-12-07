package noderunner

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
)

// unixSocketSafeLen is the conservative maximum length of an AF_UNIX socket path we bind. Linux's sun_path holds
// 108 bytes and macOS's 104; staying at or below 100 leaves room for the NUL terminator and platform differences.
const unixSocketSafeLen = 100

// conventionalRoot is the directory every runner name for a data directory lives under in the standard layout:
// <dataDir>/run/runners.
func conventionalRoot(dataDir string) string {
	return filepath.Join(dataDir, "run", "runners")
}

// mirrorName is the deterministic short directory name (hash of the conventional root) used for the mirrored root.
func mirrorName(conventional string) string {
	sum := sha256.Sum256([]byte(conventional))
	return "pr-" + hex.EncodeToString(sum[:6])
}

// mirrorBases are the short private roots a mirrored runner directory may live under, in preference order:
// XDG_RUNTIME_DIR is a user-private (0700), very short Linux runtime directory and is independent of a test
// overriding HOME; the user cache directory is the cross-platform fallback. Both are per-user private locations,
// never a fixed name directly under the shared os.TempDir (which archguard TestNoFixedNamesUnderTempDir forbids).
func mirrorBases() []string {
	var bases []string
	if xdg := os.Getenv("XDG_RUNTIME_DIR"); xdg != "" {
		bases = append(bases, xdg)
	}
	if base, err := os.UserCacheDir(); err == nil && base != "" {
		bases = append(bases, base)
	}
	return bases
}

// runnerRoot returns the directory all of conv's runner names (control socket, metadata, spill directory, exit
// evidence, gate and bootstrap sockets) live in. The conventional layout is kept whenever the longest socket name we
// bind for the conversation — the bootstrap rendezvous <conv>.sock.boot, five bytes longer than the control
// <conv>.sock — fits the AF_UNIX safe limit. When it does not (long temp data directories in tests, or an unusually
// long custom home), the whole name set is placed under a deterministic short mirror root under one of mirrorBases,
// chosen so the longest socket name still fits. The mapping is a pure function of the path/environment, so the node,
// the runner process, adoption, reconnect and cleanup all resolve the same root; the directory itself is created by
// the write/bind call sites (Prepare, the runner host, runnerGateSocket), never by a read-only scan.
func runnerRoot(dataDir, conv string) string {
	conventional := conventionalRoot(dataDir)
	if len(filepath.Join(conventional, conv+".sock.boot")) <= unixSocketSafeLen {
		return conventional
	}
	name := mirrorName(conventional)
	for _, base := range mirrorBases() {
		root := filepath.Join(base, name)
		if len(filepath.Join(root, conv+".sock.boot")) <= unixSocketSafeLen {
			return root
		}
	}
	// No short private base fits (an unusual environment): keep the conventional root so the bind surfaces the
	// length error as before rather than writing somewhere unexpected.
	return conventional
}

// runnerRoots is every root a scan for runner names must enumerate: the conventional root and the deterministic
// mirror under each candidate base (which may not exist yet; callers tolerate os.ErrNotExist).
func runnerRoots(dataDir string) []string {
	conventional := conventionalRoot(dataDir)
	roots := []string{conventional}
	name := mirrorName(conventional)
	for _, base := range mirrorBases() {
		roots = append(roots, filepath.Join(base, name))
	}
	return roots
}

// ErrSocketPathTooLong: no directory a data directory can use holds a conversation's runner socket names within the
// system's limit: the conventional root is too long, and so is every short mirror (runnerRoot). Binding one would
// only fail with a bare "invalid argument".
var ErrSocketPathTooLong = errors.New("runner socket path too long")

// maxSocketPath is the longest AF_UNIX path this system binds: sun_path less its terminating NUL, 108 bytes on Linux and
// Windows, 104 on macOS and the BSDs.
func maxSocketPath() int {
	switch runtime.GOOS {
	case "linux", "android", "windows":
		return 107
	default:
		return 103
	}
}

// CheckSocketPaths says whether conv's runner socket names under dataDir can be bound, before anything binds one: the
// longest, the bootstrap rendezvous <conv>.sock.boot, in the root runnerRoot picks. It fails with ErrSocketPathTooLong
// when even that root is too long. The limit is the system's own, not unixSocketSafeLen: a conventional root a little
// over the safe length still binds, as it did before the mirror.
func CheckSocketPaths(dataDir, conv string) error {
	if !validID.MatchString(conv) {
		return errors.New("invalid runner conversation id")
	}
	longest := filepath.Join(runnerRoot(dataDir, conv), conv+".sock.boot")
	if len(longest) > maxSocketPath() {
		return fmt.Errorf("%w: %s is %d bytes, at most %d", ErrSocketPathTooLong, longest, len(longest), maxSocketPath())
	}
	return nil
}
