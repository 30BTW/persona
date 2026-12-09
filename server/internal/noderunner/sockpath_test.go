package noderunner

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A normal short data directory keeps the conventional <dataDir>/run/runners layout.
func TestRunnerRootKeepsConventionalLayout(t *testing.T) {
	dir := filepath.Join(string(filepath.Separator), "p", "d")
	wantRoot := filepath.Join(dir, "run", "runners")
	root := runnerRoot(dir, "conv-1234")
	if root != wantRoot {
		t.Fatalf("runnerRoot = %q, want conventional %q", root, wantRoot)
	}
	socket, meta, err := paths(dir, "conv-1234")
	if err != nil {
		t.Fatal(err)
	}
	if socket != filepath.Join(wantRoot, "conv-1234.sock") || meta != filepath.Join(wantRoot, "conv-1234.json") {
		t.Fatalf("paths = %q, %q under %q", socket, meta, wantRoot)
	}
}

// The fallback decision must judge against the longest socket name we bind: the bootstrap rendezvous
// <conv>.sock.boot is five bytes longer than the control <conv>.sock. A conventional control path at the safe
// limit (100 bytes) with a 105-byte bootstrap path must still move to the mirror, and the mirrored bootstrap path
// must fit the safe limit.
func TestRunnerRootFallsBackWhenBootSocketExceedsSafeLen(t *testing.T) {
	// Pin a short XDG runtime root so the preference path and the length assertion are stable regardless of the
	// test process's HOME or the gate environment.
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1000")
	conv := "c" // single-char id keeps the length arithmetic exact
	// For conv "c": <dataDir>/run/runners/c.sock has len(dataDir)+19; set it to exactly 100 -> dataDir is 81 chars.
	dataDir := strings.Repeat("d", 81)
	control := filepath.Join(conventionalRoot(dataDir), conv+".sock")
	boot := control + ".boot"
	if len(control) != unixSocketSafeLen || len(boot) != unixSocketSafeLen+5 {
		t.Fatalf("boundary setup lengths: control=%d boot=%d, want %d and %d", len(control), len(boot), unixSocketSafeLen, unixSocketSafeLen+5)
	}

	root := runnerRoot(dataDir, conv)
	if root == conventionalRoot(dataDir) {
		t.Fatal("expected the short mirror root when the .sock.boot path exceeds the safe limit")
	}
	if !strings.HasPrefix(root, "/run/user/1000/") {
		t.Fatalf("mirror root %q should prefer the pinned XDG_RUNTIME_DIR", root)
	}
	socket, _, err := paths(dataDir, conv)
	if err != nil {
		t.Fatal(err)
	}
	if got := len(socket + ".boot"); got > unixSocketSafeLen {
		t.Fatalf("mirrored bootstrap socket is %d bytes, want <= %d: %s", got, unixSocketSafeLen, socket+".boot")
	}
}

// An over-long data directory (the shape t.TempDir() takes in the node tests, with the long test name) would put the
// conventional socket past the Linux AF_UNIX 108-byte sun_path limit. The resolver must map every name to the same
// deterministic short mirror root, and that socket must still bind, accept reconnects and be reclaimed.
func TestLongDataDirSocketFallbackBindsReconnectsAndReclaims(t *testing.T) {
	longDir := filepath.Join(t.TempDir(), strings.Repeat("d", 90), ".persona")
	conv := "47000000-0000-4000-8000-0000000000a7"

	conventional := filepath.Join(conventionalRoot(longDir), conv+".sock")
	if len(conventional) <= 108 {
		t.Fatalf("test setup must exceed AF_UNIX limit: conventional path is %d bytes", len(conventional))
	}

	socket, meta, err := paths(longDir, conv)
	if err != nil {
		t.Fatal(err)
	}
	if len(socket) > unixSocketSafeLen {
		t.Fatalf("fallback socket path still %d bytes: %s", len(socket), socket)
	}
	if socket == conventional {
		t.Fatal("the over-long conventional path was not shortened")
	}
	// Deterministic: a restarted node resolving the same data directory gets the identical path.
	if again, _, err := paths(longDir, conv); err != nil || again != socket {
		t.Fatalf("path resolution not deterministic: first %q again %q err %v", socket, again, err)
	}
	if filepath.Dir(socket) != filepath.Dir(meta) {
		t.Fatalf("socket and metadata must share the resolved root: %q vs %q", socket, meta)
	}

	if err := os.MkdirAll(filepath.Dir(socket), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(filepath.Dir(socket)) })
	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatalf("bind on the shortened socket failed: %v", err)
	}
	defer ln.Close()
	accepted := make(chan struct{}, 2)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			accepted <- struct{}{}
			_ = c.Close()
		}
	}()
	dial := func() {
		t.Helper()
		c, err := net.DialTimeout("unix", socket, 2*time.Second)
		if err != nil {
			t.Fatalf("dial the shortened socket: %v", err)
		}
		_ = c.Close()
	}
	dial() // first connection
	select {
	case <-accepted:
	case <-time.After(2 * time.Second):
		t.Fatal("listener did not accept the first connection")
	}
	dial() // reconnect after the first client closed
	select {
	case <-accepted:
	case <-time.After(2 * time.Second):
		t.Fatal("listener did not accept the reconnect")
	}

	// While the listener is still alive, Reclaim must report the endpoint in use.
	if _, err := Reclaim(context.Background(), longDir, conv); !errors.Is(err, ErrEndpointInUse) {
		t.Fatalf("Reclaim while live = %v, want %v", err, ErrEndpointInUse)
	}
	// Close the listener without unlinking to leave a real stale socket, then reclaim through production Reclaim.
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	_ = ln.Close()
	if got, err := Reclaim(context.Background(), longDir, conv); err != nil || got != ReclaimStale {
		t.Fatalf("Reclaim = (%q, %v), want (%q, nil)", got, err, ReclaimStale)
	}
	if _, err := os.Lstat(socket); !os.IsNotExist(err) {
		t.Fatalf("short socket name still present after Reclaim: stat err=%v", err)
	}
}

// CheckSocketPaths judges by the system's own limit in the root runnerRoot picks: a short data directory fits; a long
// one fits through a short mirror base; a long one with only long bases (no XDG_RUNTIME_DIR, a long HOME and cache
// directory) does not, and says so with ErrSocketPathTooLong instead of leaving it to the bind.
func TestCheckSocketPathsByTheSystemLimit(t *testing.T) {
	const conv = "0f8fad5b-d9cb-469f-a165-70867728950e"
	long := filepath.Join(string(filepath.Separator), "tmp", strings.Repeat("d", 90))
	if err := CheckSocketPaths(filepath.Join(string(filepath.Separator), "p", "d"), conv); err != nil {
		t.Fatalf("short data directory: %v", err)
	}
	t.Setenv("XDG_RUNTIME_DIR", "/run/user/1000")
	if err := CheckSocketPaths(long, conv); err != nil {
		t.Fatalf("long data directory with a short runtime directory: %v", err)
	}
	t.Setenv("XDG_RUNTIME_DIR", "")
	t.Setenv("HOME", long)
	t.Setenv("XDG_CACHE_HOME", filepath.Join(long, ".cache"))
	err := CheckSocketPaths(long, conv)
	if !errors.Is(err, ErrSocketPathTooLong) {
		t.Fatalf("long data directory and long bases: %v, want ErrSocketPathTooLong", err)
	}
	if err := CheckSocketPaths(long, "../x"); err == nil || errors.Is(err, ErrSocketPathTooLong) {
		t.Fatalf("an invalid id: %v", err)
	}
	// A conventional root over the safe length but within the system's limit still binds, so it is not refused.
	near := filepath.Join(string(filepath.Separator), "tmp", strings.Repeat("n", maxSocketPath()-len("/tmp//run/runners/"+conv+".sock.boot")))
	if got := len(filepath.Join(conventionalRoot(near), conv+".sock.boot")); got != maxSocketPath() {
		t.Fatalf("test arithmetic: %d bytes, want %d", got, maxSocketPath())
	}
	if err := CheckSocketPaths(near, conv); err != nil {
		t.Fatalf("a path exactly at the system's limit: %v", err)
	}
}
