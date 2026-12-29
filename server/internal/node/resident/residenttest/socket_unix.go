//go:build unix

package residenttest

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/link"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/osproc"
	"golang.org/x/sys/unix"
)

type Sockets struct {
	AttachPath, RuntimePath func() string
	WaitFor                 func(*testing.T, string, func() bool)
}

type socketExecProcess struct {
	attachPath func() string
	t          *testing.T
	cmd        *exec.Cmd
	input      io.WriteCloser
	output     *bufio.Scanner
	stderr     *LogBuffer
}

func (f Sockets) startSocketExec(t *testing.T, version string) *socketExecProcess {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	cmd := exec.CommandContext(ctx, self, "-test.run=^TestSocketExecChild$")
	cmd.Env = append(os.Environ(), "PERSONA_TEST_SOCKET_EXEC="+version)
	stderr := &LogBuffer{}
	cmd.Stderr = io.MultiWriter(os.Stderr, stderr)
	input, err := cmd.StdinPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	p := &socketExecProcess{attachPath: f.AttachPath, t: t, cmd: cmd, input: input, output: bufio.NewScanner(output), stderr: stderr}
	t.Cleanup(func() {
		cancel()
		if p.cmd != nil {
			_ = cmd.Wait()
		}
	})
	p.ready(version)
	return p
}

func (p *socketExecProcess) ready(version string) {
	p.t.Helper()
	p.expect(fmt.Sprintf("ready %s %d", version, p.cmd.Process.Pid))
	release, err := link.LockFile(p.attachPath()+".run", false)
	if err == nil {
		release()
	}
	if !errors.Is(err, link.ErrLocked) {
		p.t.Fatalf("the resident did not retain its run lock: %v", err)
	}
}

func (p *socketExecProcess) send(command string) {
	p.t.Helper()
	if _, err := fmt.Fprintln(p.input, command); err != nil {
		p.t.Fatal(err)
	}
}

func (p *socketExecProcess) expect(want string) {
	p.t.Helper()
	if !p.output.Scan() || p.output.Text() != want {
		p.t.Fatalf("child output %q (%v), want %q", p.output.Text(), p.output.Err(), want)
	}
}

func (p *socketExecProcess) finish() {
	p.t.Helper()
	p.send("quit")
	// Drain the test harness's final output before Wait closes the pipe.
	for p.output.Scan() {
	}
	if err := p.cmd.Wait(); err != nil {
		p.t.Fatal(err)
	}
	p.cmd = nil
}

func QueueSocketClient(t *testing.T, path string) net.Conn {
	t.Helper()
	c, err := net.DialTimeout("unix", path, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = c.Close() })
	_ = c.SetDeadline(time.Now().Add(15 * time.Second))
	return c
}

const (
	QueuedAttach = "attach client"
	queuedPing   = `{"kind":"ping"}`
	queuedMCP    = `{"kind":"mcp.tools","session_id":"77656272-6576-0000-0000-000000000000"}`
	queuedHello  = `{"id":"pending","method":"runtime.hello","params":{"runtime":"antigravity","instance":"queued"}}`
)

func socketExecReply(t *testing.T, c net.Conn, request string) map[string]any {
	t.Helper()
	defer c.Close()
	if _, err := fmt.Fprintln(c, request); err != nil {
		t.Fatal(err)
	}
	var reply map[string]any
	if err := json.NewDecoder(c).Decode(&reply); err != nil {
		t.Fatal(err)
	}
	return reply
}

func (p *socketExecProcess) serveAttach(c net.Conn, version string) {
	p.t.Helper()
	defer c.Close()
	if _, err := fmt.Fprintln(c, QueuedAttach); err != nil {
		p.t.Fatal(err)
	}
	p.send("serve attach 1")
	line, err := bufio.NewReader(c).ReadString('\n')
	if err != nil || line != version+"\n" {
		p.t.Fatalf("attach replied %q, %v", line, err)
	}
	p.expect("served")
}

func (p *socketExecProcess) serveRuntime(c net.Conn, version string) {
	p.t.Helper()
	p.send("serve runtime 1")
	reply := socketExecReply(p.t, c, queuedHello)
	result, _ := reply["result"].(map[string]any)
	if reply["id"] != "pending" || result["node_version"] != version {
		p.t.Fatalf("runtime received %v from the wrong image", reply)
	}
	p.expect("served")
}

func (p *socketExecProcess) serveHook(hook, mcp net.Conn, version string) {
	p.t.Helper()
	p.send("serve hook 2")
	if reply := socketExecReply(p.t, hook, queuedPing); reply["version"] != version || reply["ok"] != true {
		p.t.Fatalf("hook received %v from the wrong image", reply)
	}
	if reply := socketExecReply(p.t, mcp, queuedMCP); reply["tools"] == nil {
		p.t.Fatalf("MCP connection did not get a tools reply: %v", reply)
	}
	p.expect("served")
}

func replaceExecSlot(t *testing.T, path string) os.FileInfo {
	t.Helper()
	if err := os.Rename(path, path+".detached"); err != nil {
		t.Fatal(err)
	}
	_ = FixtureSocket(t, path).Close()
	HoldSocketEntry(t, path)
	return SocketFile(t, path)
}

func (f Sockets) SocketExecKeepsHealthyBacklogs(t *testing.T) {
	p := f.startSocketExec(t, "first")
	hookPath, runtimePath := nodeclient.SocketPath(), f.RuntimePath()
	attachInode, runtimeInode := SocketFile(t, f.AttachPath()), SocketFile(t, runtimePath)

	staleHook := replaceExecSlot(t, hookPath)
	p.send("prepare identity")
	p.expect("prepared false true") // changed before PrepareExec
	runtimeClient := QueueSocketClient(t, runtimePath)
	attachClient := QueueSocketClient(t, f.AttachPath())
	p.send("exec second")
	p.ready("second")
	if !os.SameFile(runtimeInode, SocketFile(t, runtimePath)) || os.SameFile(staleHook, SocketFile(t, hookPath)) {
		t.Fatal("first exec failed to keep runtime and recover hook")
	}
	p.serveRuntime(runtimeClient, "second")
	p.serveAttach(attachClient, "second")

	hookInode := SocketFile(t, hookPath)
	p.send("prepare identity")
	p.expect("prepared true true")
	staleRuntime := replaceExecSlot(t, runtimePath) // changed after PrepareExec
	hookClient, mcpClient := QueueSocketClient(t, hookPath), QueueSocketClient(t, hookPath)
	attachClient = QueueSocketClient(t, f.AttachPath())
	p.send("exec third")
	p.ready("third")
	if !os.SameFile(hookInode, SocketFile(t, hookPath)) || os.SameFile(staleRuntime, SocketFile(t, runtimePath)) ||
		!os.SameFile(attachInode, SocketFile(t, f.AttachPath())) {
		t.Fatal("second exec failed to keep hook and attach and recover runtime")
	}
	p.serveHook(hookClient, mcpClient, "third")
	p.serveAttach(attachClient, "third")
	p.finish()
}

func (f Sockets) SocketExecMixedVersions(t *testing.T) {
	p := f.startSocketExec(t, "legacy")
	hookPath, runtimePath := nodeclient.SocketPath(), f.RuntimePath()
	oldHook, oldRuntime := SocketFile(t, hookPath), SocketFile(t, runtimePath)
	HoldSocketEntry(t, hookPath)
	HoldSocketEntry(t, runtimePath)
	p.send("prepare legacy")
	p.expect("prepared true true")
	oldQueue := QueueSocketClient(t, runtimePath)
	p.send("exec current")
	p.ready("current")
	if os.SameFile(oldHook, SocketFile(t, hookPath)) || os.SameFile(oldRuntime, SocketFile(t, runtimePath)) {
		t.Fatal("new image adopted bare descriptors instead of rebuilding")
	}
	if _, err := oldQueue.Read(make([]byte, 1)); err == nil || os.IsTimeout(err) {
		t.Fatalf("client queued on the unverifiable slot did not get disconnected: %v", err)
	}

	// Roll back to the legacy-format image. The new sender must check the
	// paths but encode bare descriptors that the older receiver accepts.
	hookInode, runtimeInode := SocketFile(t, hookPath), SocketFile(t, runtimePath)
	p.send("prepare legacy")
	p.expect("prepared true true")
	hookClient, mcpClient := QueueSocketClient(t, hookPath), QueueSocketClient(t, hookPath)
	runtimeClient := QueueSocketClient(t, runtimePath)
	p.send("exec legacy")
	p.ready("legacy")
	if !os.SameFile(hookInode, SocketFile(t, hookPath)) || !os.SameFile(runtimeInode, SocketFile(t, runtimePath)) {
		t.Fatal("legacy receiver lost its queued listeners on rollback")
	}
	p.serveHook(hookClient, mcpClient, "legacy")
	p.serveRuntime(runtimeClient, "legacy")
	p.finish()
}

// TestSocketExecRepairsReplacedAttachSocket verifies that replacing node-attach.sock with a dead
// socket either before PrepareExec or between PrepareExec and Exec does not hand a detached
// descriptor into the replacement image: PrepareExec and Exec rebind node-attach.sock so the new
// image accepts clients on the live path.
func (f Sockets) SocketExecRepairsReplacedAttachSocket(t *testing.T) {
	p := f.startSocketExec(t, "first")
	attachPath := f.AttachPath()

	// Replaced before PrepareExec: PrepareExec repairs node-attach.sock before duping it.
	repairLine := fmt.Sprintf("socket %s replaced by one nothing answers on, re-creating", attachPath)
	staleBefore := ReplaceWithDeadSocket(t, attachPath)
	p.send("prepare identity")
	p.expect("prepared true true")
	if os.SameFile(staleBefore, SocketFile(t, attachPath)) {
		t.Fatal("PrepareExec did not repair dead node-attach.sock")
	}
	f.WaitFor(t, "PrepareExec attach repair log", func() bool { return p.stderr.Count(repairLine) >= 1 })
	attachClient := QueueSocketClient(t, attachPath)
	p.send("exec second")
	p.ready("second")
	p.serveAttach(attachClient, "second")

	// Replaced between PrepareExec and Exec: Exec repairs node-attach.sock and hands over the
	// refreshed binding instead of the stale duped descriptor.
	p.send("prepare identity")
	p.expect("prepared true true")
	staleBetween := ReplaceWithDeadSocket(t, attachPath)
	p.send("exec third")
	p.ready("third")
	if os.SameFile(staleBetween, SocketFile(t, attachPath)) {
		t.Fatal("Exec did not repair dead node-attach.sock replaced after PrepareExec")
	}
	afterClient := QueueSocketClient(t, attachPath)
	p.serveAttach(afterClient, "third")
	p.finish()
	if got := p.stderr.Count(repairLine); got != 2 {
		t.Fatalf("attach repair log count = %d, want 2 (once in PrepareExec, once in Exec)\nstderr:\n%s", got, p.stderr.String())
	}
}

func IsQueuedAttachClient(t *testing.T, c net.Conn) bool {
	t.Helper()
	line, err := bufio.NewReader(c).ReadString('\n')
	if line == "" && errors.Is(err, io.EOF) {
		return false // the receiver's attach probe closes without sending a line
	}
	if err != nil || line != QueuedAttach+"\n" {
		_ = c.Close()
		t.Fatalf("attach client sent %q, %v", line, err)
	}
	return true
}

// Exactly these queued clients must be accepted, including those that had sent
// nothing before exec. Only the attach listener filters out a dial-only probe.
func ServeQueued(t *testing.T, ln *osproc.UnixListener, count int, isClient func(*testing.T, net.Conn) bool, handle func(net.Conn)) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	_ = ln.SetDeadline(deadline)
	for {
		c, err := ln.Accept()
		if count == 0 && errors.Is(err, os.ErrDeadlineExceeded) {
			return
		}
		if err != nil {
			t.Fatal(err)
		}
		_ = c.SetDeadline(deadline)
		if isClient != nil && !isClient(t, c) {
			_ = c.Close()
			continue
		}
		if count == 0 {
			_ = c.Close()
			t.Fatalf("unexpected extra accept on %s", ln.Addr())
		}
		handle(c)
		_ = c.Close()
		count--
		if count == 0 {
			_ = ln.SetDeadline(time.Now().Add(30 * time.Millisecond))
		}
	}
}

func SocketFile(t *testing.T, path string) os.FileInfo {
	t.Helper()
	fi, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return fi
}

// Hold the stale inode through unlink so a new bind cannot reuse its number.
func HoldSocketEntry(t *testing.T, path string) {
	t.Helper()
	if err := os.Link(path, path+".held"); err != nil {
		t.Fatal(err)
	}
}

func FixtureSocket(t *testing.T, path string) *net.UnixListener {
	t.Helper()
	ln, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	ln.SetUnlinkOnClose(false)
	t.Cleanup(func() { _ = ln.Close() })
	return ln
}

func ListenAt(t *testing.T) net.Listener {
	t.Helper()
	path := nodeclient.SocketPath()
	_ = os.MkdirAll(filepath.Dir(path), 0o700)
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				buf := make([]byte, 4096)
				_, _ = c.Read(buf)
				_, _ = c.Write([]byte(`{"live":true}` + "\n"))
			}()
		}
	}()
	return ln
}

func DeadAt(t *testing.T) net.Listener {
	t.Helper()
	path := nodeclient.SocketPath()
	_ = os.Remove(path)
	ln, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	ln.(*net.UnixListener).SetUnlinkOnClose(false)
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			defer c.Close()
		}
	}()
	return ln
}

type LogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *LogBuffer) Logf(format string, args ...any) {
	b.mu.Lock()
	defer b.mu.Unlock()
	fmt.Fprintf(&b.buf, format+"\n", args...)
}

func (b *LogBuffer) Count(substr string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return strings.Count(b.buf.String(), substr)
}

func (b *LogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *LogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func ReplaceWithDeadSocket(t *testing.T, path string) os.FileInfo {
	t.Helper()
	if err := os.Rename(path, path+".replaced-"+fmt.Sprintf("%d", time.Now().UnixNano())); err != nil {
		t.Fatal(err)
	}
	_ = FixtureSocket(t, path).Close()
	hold := path + ".held-" + fmt.Sprintf("%d", time.Now().UnixNano())
	if err := os.Link(path, hold); err != nil {
		t.Fatal(err)
	}
	return SocketFile(t, path)
}

func SendLine(t *testing.T, path, line string) net.Conn {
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

func AcceptLine(t *testing.T, ln net.Listener) string {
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

// DupForExec duplicates f's descriptor as exec would hand it on (the old os.File must not own the new number).
func DupForExec(t *testing.T, f *os.File) int {
	t.Helper()
	fd, err := unix.FcntlInt(f.Fd(), unix.F_DUPFD_CLOEXEC, 3)
	if err != nil {
		t.Fatal(err)
	}
	return fd
}
