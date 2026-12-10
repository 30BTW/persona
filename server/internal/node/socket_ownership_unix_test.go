//go:build unix

package node

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/rpc"
)

func socketFile(t *testing.T, path string) os.FileInfo {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi
}

// Hold the stale inode through unlink so a new bind cannot reuse its number.
func holdSocketEntry(t *testing.T, path string) {
	t.Helper()
	if err := os.Link(path, path+".held"); err != nil {
		t.Fatal(err)
	}
}

func fixtureSocket(t *testing.T, path string) *net.UnixListener {
	t.Helper()
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	t.Cleanup(func() { _ = ln.Close() })
	return ln
}

func TestSocketWatchPathReplacement(t *testing.T) {
	for _, tc := range []struct {
		name   string
		repair bool
	}{
		{name: "same inode"},
		{name: "missing", repair: true},
		{name: "dead replacement", repair: true},
		{name: "live replacement"},
		{name: "regular file"},
		{name: "symlink to a socket"},
		{name: "permission denied"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name == "permission denied" && (goruntime.GOOS != "linux" || os.Geteuid() == 0) {
				t.Skip("requires Linux socket mode enforcement and an unprivileged user")
			}
			path := filepath.Join(shortHome(t), "runtime.sock")
			o := openTestResident(t).sockets
			w := &socketWatch{ctx: t.Context(), owner: o, path: path}
			if err := w.check(0); err != nil {
				t.Fatal(err)
			}
			old := w.view
			t.Cleanup(func() { _ = w.view.Close() })
			if tc.name != "same inode" {
				if err := os.Rename(path, path+".old"); err != nil {
					t.Fatal(err)
				}
			}
			switch tc.name {
			case "dead replacement":
				_ = fixtureSocket(t, path).Close()
				holdSocketEntry(t, path)
			case "live replacement":
				fixtureSocket(t, path) // Connect succeeds even without a runtime protocol response.
			case "regular file":
				if err := os.WriteFile(path, []byte("keep"), 0o600); err != nil {
					t.Fatal(err)
				}
			case "symlink to a socket":
				if err := os.Symlink(path+".old", path); err != nil {
					t.Fatal(err)
				}
			case "permission denied":
				fixtureSocket(t, path)
				if err := os.Chmod(path, 0); err != nil {
					t.Fatal(err)
				}
			}
			var before os.FileInfo
			if tc.name != "missing" {
				before = socketFile(t, path)
			}

			err := w.check(0)
			switch {
			case tc.repair:
				if err != nil || w.view == old || !w.view.matchesPath() || os.SameFile(before, socketFile(t, path)) {
					t.Fatalf("did not repair %s: %v", tc.name, err)
				}
				if _, err := old.Accept(); !errors.Is(err, net.ErrClosed) {
					t.Fatalf("retired listener still accepts: %v", err)
				}
				c := sendLine(t, path, "new")
				defer c.Close()
				if got := acceptLine(t, w.view); got != "new\n" {
					t.Fatalf("new listener read %q", got)
				}
			case tc.name == "same inode":
				if err != nil || w.view != old {
					t.Fatalf("healthy listener changed: %v", err)
				}
				// No accept loop ran. A probe would be first in the queue.
				c := sendLine(t, path, "first")
				defer c.Close()
				if got := acceptLine(t, w.view); got != "first\n" {
					t.Fatalf("health check queued a connection before the client: %q", got)
				}
			default:
				if err == nil || w.view != old || !os.SameFile(before, socketFile(t, path)) {
					t.Fatalf("changed %s instead of reporting it: %v", tc.name, err)
				}
				if tc.name == "permission denied" && !errors.Is(err, os.ErrPermission) {
					t.Fatalf("expected a dial permission error, got %v", err)
				}
			}
		})
	}
}

func TestSocketRepairRechecksEntryAndCancellationAfterProbe(t *testing.T) {
	for _, changed := range []bool{true, false} {
		name := "owner canceled"
		if changed {
			name = "entry changed"
		}
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(shortHome(t), "runtime.sock")
			_ = fixtureSocket(t, path).Close()
			before := socketFile(t, path)
			o := openTestResident(t).sockets
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			err := o.write(ctx, 0, func() error {
				_, err := o.listenLocked(ctx, path, false, nil, nil, func() {
					if changed {
						if err := os.Rename(path, path+".old"); err != nil {
							t.Fatal(err)
						}
						fixtureSocket(t, path)
						before = socketFile(t, path)
					} else {
						cancel()
					}
				})
				return err
			})
			if err == nil || !os.SameFile(before, socketFile(t, path)) || o.kept[path] != nil {
				t.Fatalf("obsolete check changed the endpoint: %v", err)
			}
		})
	}
}

type socketRecoveryCount struct{ count atomic.Int32 }

func (r *socketRecoveryCount) Write(line []byte) (int, error) {
	if bytes.HasPrefix(line, []byte("recovered socket listener at ")) {
		r.count.Add(1)
	}
	return len(line), nil
}

func TestRuntimeSocketWakeRepairsPathWithoutDroppingStreams(t *testing.T) {
	shortHome(t)
	tr := openTestResident(t)
	ctx, cancel := context.WithCancel(t.Context())
	rh := NewRuntimeHost("test", "")
	recoveries := &socketRecoveryCount{}
	rh.logger = log.New(recoveries, "", 0)
	w := rh.runtimeSocket(ctx, tr.sockets)
	if err := w.check(0); err != nil {
		cancel()
		t.Fatal(err)
	}
	rh.startSocket(w)
	t.Cleanup(func() {
		cancel()
		<-rh.socketDone
		rh.waitDone()
		if got := recoveries.count.Load(); got != 1 {
			t.Errorf("concurrent wakeups produced %d repairs, want one", got)
		}
	})
	hello := dshHello()
	hello["runtime"] = "antigravity"
	hello["instance"] = "old"
	old := dialRuntimeAt(t, rh.path, hello)
	if err := os.Rename(rh.path, rh.path+".old"); err != nil {
		t.Fatal(err)
	}
	_ = fixtureSocket(t, rh.path).Close()
	holdSocketEntry(t, rh.path)
	stale := socketFile(t, rh.path)

	var calls sync.WaitGroup
	for range 40 {
		calls.Go(rh.RequestSocketCheck)
	}
	calls.Wait()
	waitFor(t, "dead runtime path to be repaired", func() bool {
		fi, err := os.Lstat(rh.path)
		return err == nil && !os.SameFile(stale, fi)
	})
	dialRuntimeAt(t, rh.path, dshHello())
	if err := old.peer.Notify("runtime.sessions", map[string]any{"sessions": []map[string]any{{"session_id": "old-stream", "status": "done"}}}); err != nil {
		t.Fatalf("the runtime that was connected before recovery lost its stream: %v", err)
	}
	waitFor(t, "session from the original stream", func() bool {
		return len(rh.reg.appendSessions(nil)) == 1
	})
}

func TestStandaloneContendersClaimWholePair(t *testing.T) {
	shortHome(t)
	ctx := t.Context()
	type contender struct {
		hook, rt *socketWatch
		err      error
	}
	newContender := func() *contender {
		o := &socketOwner{lockPath: AttachSocketPath() + ".run"}
		return &contender{
			hook: &socketWatch{ctx: ctx, owner: o, path: nodeclient.SocketPath(), hook: true},
			rt:   &socketWatch{ctx: ctx, owner: o, path: RuntimeSocketPath()},
		}
	}
	start := make(chan struct{})
	var callers sync.WaitGroup
	a, b := newContender(), newContender()
	for _, c := range []*contender{a, b} {
		callers.Go(func() {
			<-start
			c.err = claimStandaloneSockets(c.hook, c.rt)
		})
	}
	close(start)
	callers.Wait()
	if a.err != nil {
		a, b = b, a
	}
	if a.err != nil || b.err == nil || b.hook.view != nil || b.rt.view != nil {
		t.Fatalf("expected one full pair and one refusal: %v / %v", a.err, b.err)
	}
	for _, w := range []*socketWatch{a.hook, a.rt} {
		t.Cleanup(func() { _ = w.view.Close() })
		if !w.view.matchesPath() {
			t.Fatalf("winner lost %s", w.path)
		}
	}

	// A resident can acquire .run while the standalone pair still listens.
	openTestResident(t)
	for _, w := range []*socketWatch{a.hook, a.rt} {
		if !w.view.matchesPath() {
			t.Fatalf("late resident changed %s", w.path)
		}
	}
}

func TestStandaloneDoesNotRepairWhileResidentHoldsRunLock(t *testing.T) {
	shortHome(t)
	owner := &socketOwner{lockPath: AttachSocketPath() + ".run"}
	hook := &socketWatch{ctx: t.Context(), owner: owner, path: nodeclient.SocketPath(), hook: true}
	rt := &socketWatch{ctx: t.Context(), owner: owner, path: RuntimeSocketPath()}
	if err := claimStandaloneSockets(hook, rt); err != nil {
		t.Fatal(err)
	}
	openTestResident(t)
	for _, w := range []*socketWatch{hook, rt} {
		t.Cleanup(func() { _ = w.view.Close() })
		if err := os.Rename(w.path, w.path+".old"); err != nil {
			t.Fatal(err)
		}
		_ = fixtureSocket(t, w.path).Close()
		holdSocketEntry(t, w.path)
		before := socketFile(t, w.path)
		if err := w.check(0); !errors.Is(err, link.ErrLocked) {
			t.Fatalf("standalone check bypassed the resident lock for %s: %v", w.path, err)
		}
		if !os.SameFile(before, socketFile(t, w.path)) {
			t.Fatalf("standalone wrote %s while the resident held the lock", w.path)
		}
	}
}

func TestRelayReportsUnresponsiveRunLockHolder(t *testing.T) {
	oldRestart, oldReply := residentRestartWait, residentReplyWait
	residentRestartWait, residentReplyWait = 80*time.Millisecond, 80*time.Millisecond
	t.Cleanup(func() { residentRestartWait, residentReplyWait = oldRestart, oldReply })
	for _, state := range []string{"missing", "refused", "hung after accept"} {
		t.Run(state, func(t *testing.T) {
			shortHome(t)
			path := AttachSocketPath()
			if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
				t.Fatal(err)
			}
			release, err := link.LockFile(path+".run", false)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(release)
			done := make(chan struct{})
			if state != "missing" {
				ln := fixtureSocket(t, path)
				if state == "refused" {
					_ = ln.Close()
				} else {
					stop := make(chan struct{})
					t.Cleanup(func() { close(stop); _ = ln.Close(); <-done })
					go func() {
						defer close(done)
						c, err := ln.Accept()
						if err == nil {
							defer c.Close()
							<-stop
						}
					}()
				}
			}

			ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
			defer cancel()
			relayed, err := Relay(ctx, strings.NewReader("{}\n"), io.Discard)
			if !relayed || err == nil || !strings.Contains(err.Error(), "resident node") || ctx.Err() != nil {
				t.Fatalf("wanted a bounded failure instead of standalone: relayed=%v, err=%v", relayed, err)
			}
			for _, path := range []string{nodeclient.SocketPath(), RuntimeSocketPath()} {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("relay created %s: %v", path, err)
				}
			}
		})
	}
}

func TestResidentRetainsRuntimeHostAfterInitialBindFails(t *testing.T) {
	shortHome(t)
	tr := openTestResident(t)
	foreign := fixtureSocket(t, RuntimeSocketPath())
	before := socketFile(t, RuntimeSocketPath())
	holdSocketEntry(t, RuntimeSocketPath())
	n, err := New("test")
	if err != nil {
		t.Fatal(err)
	}
	n.logger.SetOutput(io.Discard)
	rh := NewRuntimeHost("test", "")

	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- AttachWithTransport(ctx, func() (*Node, error) { return n, nil }, nil, rh, tr) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
		rh.waitDone()
	})
	manager, err := net.DialTimeout("unix", AttachSocketPath(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = manager.Close() })
	peer := rpc.New("hub", manager)
	go func() { _ = peer.Serve(ctx, manager) }()
	callCtx, callCancel := context.WithTimeout(ctx, 5*time.Second)
	defer callCancel()
	if err := peer.Call(callCtx, "node.info", nil, nil); err != nil {
		t.Fatal(err)
	}
	if rh.current() != n || !os.SameFile(before, socketFile(t, rh.path)) {
		t.Fatal("manager connection replaced the resident RuntimeHost or the live socket")
	}

	_ = foreign.Close()
	rh.RequestSocketCheck()
	waitFor(t, "resident to repair its startup conflict", func() bool {
		fi, err := os.Lstat(rh.path)
		return err == nil && !os.SameFile(before, fi)
	})
	rt := dialRuntimeAt(t, rh.path, dshHello())
	if hub, _ := rt.helloR["hub"].(bool); !hub {
		t.Fatal("the recovered runtime socket lost the current manager")
	}
}
