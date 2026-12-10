//go:build unix

package node

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/nodeupdate"
	"github.com/nwverse/persona/server/internal/osproc"
)

func takeSocket(t *testing.T, owner *socketOwner, path string) *socketView {
	t.Helper()
	var view *socketView
	if err := owner.write(t.Context(), 0, func() error {
		var err error
		view, err = owner.listenLocked(t.Context(), path, false, nil, nil, nil)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = view.Close() })
	return view
}

func openTestResident(t *testing.T) *ResidentTransport {
	t.Helper()
	tr, err := OpenResidentTransport(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tr.Close)
	return tr
}

func sendLine(t *testing.T, path, line string) net.Conn {
	t.Helper()
	c, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		t.Fatalf("dial %s: %v (refused while no owner accepts)", path, err)
	}
	if _, err := c.Write([]byte(line + "\n")); err != nil {
		t.Fatal(err)
	}
	return c
}

func acceptLine(t *testing.T, ln net.Listener) string {
	t.Helper()
	type res struct {
		line string
		err  error
	}
	got := make(chan res, 1)
	go func() {
		c, err := ln.Accept()
		if err != nil {
			got <- res{err: err}
			return
		}
		defer c.Close()
		_ = c.SetDeadline(time.Now().Add(2 * time.Second))
		l, err := bufio.NewReader(c).ReadString('\n')
		got <- res{l, err}
	}()
	select {
	case r := <-got:
		if r.err != nil {
			t.Fatalf("accept: %v", r.err)
		}
		return r.line
	case <-time.After(5 * time.Second):
		t.Fatal("nothing accepted")
		return ""
	}
}

// One socket serves every owner in turn: a connection that comes while nobody accepts waits for the next owner, and
// the file at the path never changes.
func TestKeptSocketQueuesBetweenOwners(t *testing.T) {
	path := filepath.Join(shortHome(t), "k.sock")
	owner := openTestResident(t).sockets
	first := takeSocket(t, owner, path)
	before, _ := os.Stat(path)
	c1 := sendLine(t, path, "one")
	defer c1.Close()
	if got := acceptLine(t, first); got != "one\n" {
		t.Fatalf("first owner read %q", got)
	}
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := first.Accept(); err == nil {
		t.Fatal("a closed view still accepts")
	}
	c2 := sendLine(t, path, "two") // between owners
	defer c2.Close()
	next := takeSocket(t, owner, path)
	fi := next.boundFileInfo
	after, _ := os.Stat(path)
	if !os.SameFile(before, after) || !os.SameFile(fi, before) {
		t.Fatal("the socket file was replaced")
	}
	if got := acceptLine(t, next); got != "two\n" {
		t.Fatalf("next owner read %q", got)
	}
	next.Close()
}

// A file that went or was replaced is not kept: the caller binds anew, which replaces (and closes) the old socket.
func TestKeptSocketIsReboundWhenItsFileGoes(t *testing.T) {
	path := filepath.Join(shortHome(t), "k.sock")
	owner := openTestResident(t).sockets
	old := takeSocket(t, owner, path)
	_ = os.Remove(path)
	fresh := takeSocket(t, owner, path)
	if _, err := old.Accept(); err == nil {
		t.Fatal("the replaced socket still accepts")
	}
	c := sendLine(t, path, "x")
	defer c.Close()
	if got := acceptLine(t, fresh); got != "x\n" {
		t.Fatalf("read %q", got)
	}
}

// Without retention (a node serving by itself, or a process that never turned it on) listeners are the plain ones.
func TestWithoutRetentionListenersArePlain(t *testing.T) {
	path := filepath.Join(shortHome(t), "k.sock")
	owner := &socketOwner{lockPath: AttachSocketPath() + ".run"}
	ln := takeSocket(t, owner, path)
	if _, ok := ln.Listener.(*osproc.UnixListener); !ok {
		t.Fatalf("listener %T", ln.Listener)
	}
}

// A view closed while it waits returns promptly, and the socket stays for the next.
func TestClosingAViewEndsItsAccept(t *testing.T) {
	path := filepath.Join(shortHome(t), "k.sock")
	owner := openTestResident(t).sockets
	v := takeSocket(t, owner, path)
	done := make(chan error, 1)
	go func() { _, err := v.Accept(); done <- err }()
	waitAccepting(t, v.Listener)
	v.Close()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("accepted after close")
		}
	case <-time.After(2 * keptPoll):
		t.Fatal("a closed view kept waiting")
	}
	if next := takeSocket(t, owner, path); next.socketBinding != v.socketBinding {
		t.Fatal("closing a view replaced the socket")
	}
}

// waitAccepting waits until v is in the socket's Accept.
func waitAccepting(t *testing.T, v net.Listener) {
	t.Helper()
	k := v.(*keptListenerView).k
	waitFor(t, "a view accepting", func() bool {
		if k.accept.TryLock() {
			k.accept.Unlock()
			return false
		}
		return true
	})
}

// dupForExec duplicates f's descriptor as exec would hand it on (the old os.File must not own the new number).
func dupForExec(t *testing.T, f *os.File) int {
	t.Helper()
	fd, err := unix.FcntlInt(f.Fd(), unix.F_DUPFD_CLOEXEC, 3)
	if err != nil {
		t.Fatal(err)
	}
	return fd
}

// An image that cannot take the sockets (socket_handover not reported) is handed none: its ticket is the old one.
func TestSocketsAreNotHandedToAnImageWithoutSupport(t *testing.T) {
	shortHome(t)
	transport, err := OpenResidentTransport(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer transport.Close()
	ln := takeSocket(t, transport.sockets, nodeclient.SocketPath())
	defer ln.Close()
	files, err := transport.PrepareExec(nodeupdate.Check{})
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	if files.sockets[0].file != nil || files.sockets[1].file != nil {
		t.Fatal("sockets prepared for an image that cannot take them")
	}
	for _, e := range files.handoverEnv(nil, [4]int{int(files.listener.Fd()), int(files.lock.Fd())}) {
		if _, ok := strings.CutPrefix(e, residentSocketsEnv+"="); ok {
			t.Fatalf("socket ticket for an older image: %s", e)
		}
	}
}

// An older image's ticket (listener and lock only) still starts a new image, which binds its sockets anew; a socket
// ticket that does not check out (another process's, malformed) is dropped without stopping the start.
func TestHandoverWithoutOrWithABadSocketTicketStillStarts(t *testing.T) {
	for name, sockets := range map[string]string{
		"older image": "",
		"other pid":   fmt.Sprintf("%d:7:8", os.Getpid()+1),
		"malformed":   "x:y",
		"low fds":     fmt.Sprintf("%d:1:2", os.Getpid()),
	} {
		t.Run(name, func(t *testing.T) {
			shortHome(t)
			transport, err := OpenResidentTransport(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			files, err := transport.PrepareExec(nodeupdate.Check{SocketHandover: true, SocketHandoverIdentity: true})
			if err != nil {
				t.Fatal(err)
			}
			defer files.Close()
			transport.Listener.Close()
			t.Setenv(residentHandoverEnv, fmt.Sprintf("%d:%d:%d", os.Getpid(), dupForExec(t, files.listener), dupForExec(t, files.lock)))
			if sockets != "" {
				t.Setenv(residentSocketsEnv, sockets)
			}
			next, err := OpenResidentTransport(t.Context())
			if err != nil {
				t.Fatalf("start refused: %v", err)
			}
			defer next.Close()
			if len(next.sockets.kept) != 0 {
				t.Fatal("a socket was adopted from a bad ticket")
			}
			if os.Getenv(residentSocketsEnv) != "" {
				t.Fatal("the socket ticket would reach later children")
			}
		})
	}
}

// A Node and standby share node.sock's kept socket: the Node takes the one standby served, and a hook that arrives as
// the Node goes away waits for standby instead of being refused.
func TestNodeAndStandbyShareTheKeptHookSocket(t *testing.T) {
	shortHome(t)
	path := nodeclient.SocketPath()
	sb := newStandby(nil, t.Logf)
	sb.owner = openTestResident(t).sockets
	sb.want()
	if !sb.listening() {
		t.Fatal("standby does not listen")
	}
	before, _ := os.Stat(path)
	sb.unwant()
	n, _ := testNode(t)
	n.socketOwner = sb.owner
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ln, err := n.listenOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ln.(*keptListenerView); !ok {
		t.Fatalf("the Node bound its own socket (%T)", ln)
	}
	if after, _ := os.Stat(path); !os.SameFile(before, after) {
		t.Fatal("the Node replaced standby's socket")
	}
	cancel()
	ln.Close()                                // as the ctx's goroutine does; something it accepts from now on is left for the next owner
	c := sendLine(t, path, `{"kind":"ping"}`) // between the Node and standby
	defer c.Close()
	sb.want()
	defer sb.unwant()
	_ = c.SetDeadline(time.Now().Add(3 * time.Second))
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil || len(line) < 2 {
		t.Fatalf("hook queued between owners got %q, %v", line, err)
	}
}

// An exec that fails gives the sockets back: views accept again, and their Accept still ends at its deadline (the
// handover's Fd calls left the sockets non-blocking again).
func TestFailedExecGivesTheKeptSocketsBack(t *testing.T) {
	shortHome(t)
	transport, err := OpenResidentTransport(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer transport.Close()
	path := nodeclient.SocketPath()
	v := takeSocket(t, transport.sockets, path)
	files, err := transport.PrepareExec(nodeupdate.Check{SocketHandover: true, SocketHandoverIdentity: true})
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	closed := make(chan error, 1)
	go func() { _, err := v.Accept(); closed <- err }()
	waitAccepting(t, v.Listener)
	if err := files.Exec(filepath.Join(t.TempDir(), "missing"), []string{"missing"}, nil); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("exec of a missing file: %v", err)
	}
	rc, err := files.sockets[0].file.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var flags int
	var flagErr error
	if err := rc.Control(func(fd uintptr) {
		flags, flagErr = unix.FcntlInt(fd, unix.F_GETFD, 0)
	}); err != nil || flagErr != nil || flags&unix.FD_CLOEXEC == 0 {
		t.Fatalf("exec failure did not reseal listener: flags=%x %v %v", flags, err, flagErr)
	}
	v.Close()
	select {
	case <-closed:
	case <-time.After(3 * keptPoll):
		t.Fatal("an Accept after the failed exec never looked at its deadline (blocking socket)")
	}
	next := takeSocket(t, transport.sockets, path)
	if next.socketBinding != v.socketBinding {
		t.Fatal("the socket was lost with the failed exec")
	}
	c := sendLine(t, path, "after")
	defer c.Close()
	if got := acceptLine(t, next); got != "after\n" {
		t.Fatalf("read %q", got)
	}
}

func TestReceiverRejectsOnlyTheChangedSocketBinding(t *testing.T) {
	shortHome(t)
	tr := openTestResident(t)
	hook := takeSocket(t, tr.sockets, nodeclient.SocketPath())
	runtime := takeSocket(t, tr.sockets, RuntimeSocketPath())
	files, err := tr.PrepareExec(nodeupdate.Check{SocketHandover: true, SocketHandoverIdentity: true})
	if err != nil {
		t.Fatal(err)
	}
	defer files.Close()
	if err := os.Rename(hook.path, hook.path+".detached"); err != nil {
		t.Fatal(err)
	}
	live := fixtureSocket(t, hook.path)
	current := socketFile(t, hook.path)
	runtimeClient := queueSocketClient(t, runtime.path)

	// Model a path change after the sender's final check. Only the receiver
	// can observe it. Feed the original socket identities through real fds.
	fds := [4]int{dupForExec(t, files.listener), dupForExec(t, files.lock),
		dupForExec(t, files.sockets[0].file), dupForExec(t, files.sockets[1].file)}
	for _, env := range files.handoverEnv(nil, fds) {
		name, value, _ := strings.Cut(env, "=")
		t.Setenv(name, value)
	}
	tr.Close()
	next := openTestResident(t)
	if next.sockets.kept[hook.path] != nil || next.sockets.kept[runtime.path] == nil {
		t.Fatal("the receiver did not isolate the changed slot")
	}
	if !os.SameFile(current, socketFile(t, hook.path)) {
		t.Fatal("the receiver changed the replacement path")
	}
	_ = live.SetDeadline(time.Now().Add(30 * time.Millisecond))
	if c, err := live.Accept(); !errors.Is(err, os.ErrDeadlineExceeded) {
		if c != nil {
			_ = c.Close()
		}
		t.Fatalf("receiver probed the live replacement: %v", err)
	}
	if _, err := io.WriteString(runtimeClient, "untouched\n"); err != nil {
		t.Fatal(err)
	}
	if got := acceptLine(t, takeSocket(t, next.sockets, runtime.path)); got != "untouched\n" {
		t.Fatalf("receiver altered the healthy slot's backlog: %q", got)
	}
}
