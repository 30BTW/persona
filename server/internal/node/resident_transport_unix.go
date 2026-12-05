//go:build unix

package node

import (
	"fmt"
	"net"
	"os"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/osproc"
)

// This descriptor ticket is valid only in the same PID after exec, and is consumed before starting any child.
const residentHandoverEnv = "PERSONA_NODE_HANDOVER"

// residentSocketsEnv hands node.sock's and runtime.sock's kept listeners (sockkeep.go) to the next image too:
// "<pid>:<node.sock fd>:<runtime.sock fd>", 0 for one not handed over. It is separate from residentHandoverEnv, whose
// three fields an older image checks exactly, and set only for an image whose node-update-check says socket_handover.
const residentSocketsEnv = "PERSONA_NODE_HANDOVER_SOCKETS"

const ResidentHandoverSupported = true

// SpawnHandoverSupported: Unix hands sessions over in place at the exec (ResidentHandoverSupported), never through a
// supervisor's restart of a new process.
const SpawnHandoverSupported = false

// SocketHandoverSupported: this image takes node.sock and runtime.sock through an exec (residentSocketsEnv).
const SocketHandoverSupported = true

type ResidentFiles struct {
	listener, lock *os.File
	// sockets are node.sock's and runtime.sock's listeners in residentSocketsEnv's order; nil for one not handed over.
	sockets [2]*os.File
}

// handedSocketPaths are the paths residentSocketsEnv's descriptors listen on, in its order.
func handedSocketPaths() [2]string { return [2]string{nodeclient.SocketPath(), RuntimeSocketPath()} }

// inheritedSockets adopts the kept sockets an exec handed over (residentSocketsEnv). One that does not check out is
// closed and its path is bound anew as before: a socket handover is never a reason not to start.
func inheritedSockets() {
	ticket := os.Getenv(residentSocketsEnv)
	_ = os.Unsetenv(residentSocketsEnv)
	if ticket == "" {
		return
	}
	parts := strings.Split(ticket, ":")
	if len(parts) != 3 {
		return
	}
	if pid, err := strconv.Atoi(parts[0]); err != nil || pid != os.Getpid() {
		return
	}
	paths := handedSocketPaths()
	for i, field := range parts[1:] {
		fd, err := strconv.Atoi(field)
		if err != nil || fd == 0 {
			continue
		}
		if fd <= 2 {
			continue
		}
		f := os.NewFile(uintptr(fd), "kept-socket")
		if f == nil {
			continue
		}
		ln, err := osproc.FileListener(f)
		_ = f.Close()
		if err != nil {
			continue
		}
		if err := adoptKept(paths[i], ln); err != nil {
			_ = ln.Close()
			fmt.Fprintf(os.Stderr, "node: handed-over %s not adopted: %v\n", paths[i], err)
		}
	}
}

func inheritedResidentTransport(path string) (*ResidentTransport, bool, error) {
	ticket := os.Getenv(residentHandoverEnv)
	_ = os.Unsetenv(residentHandoverEnv)
	if ticket == "" {
		_ = os.Unsetenv(residentSocketsEnv) // only ever valid with the listener handover
		return nil, false, nil
	}
	parts := strings.Split(ticket, ":")
	invalid := func() (*ResidentTransport, bool, error) {
		return nil, true, fmt.Errorf("invalid resident listener handover")
	}
	if len(parts) != 3 {
		return invalid()
	}
	pid, e1 := strconv.Atoi(parts[0])
	listenerFD, e2 := strconv.Atoi(parts[1])
	lockFD, e3 := strconv.Atoi(parts[2])
	if e1 != nil || e2 != nil || e3 != nil || pid != os.Getpid() || listenerFD <= 2 || lockFD <= 2 || listenerFD == lockFD {
		return invalid()
	}
	listener := os.NewFile(uintptr(listenerFD), "resident-listener")
	lock := os.NewFile(uintptr(lockFD), "resident-lock")
	if listener == nil || lock == nil {
		return invalid()
	}
	defer listener.Close()
	ln, err := osproc.FileListener(listener)
	if err != nil {
		_ = lock.Close()
		return invalid()
	}
	file, statErr := lock.Stat()
	at, pathErr := os.Stat(path + ".run")
	address, ok := ln.Addr().(*net.UnixAddr)
	if !ok || address.Name != path || statErr != nil || pathErr != nil || !os.SameFile(file, at) || !file.Mode().IsRegular() {
		_ = ln.Close()
		_ = lock.Close()
		return invalid()
	}
	if err := unix.Flock(lockFD, unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = ln.Close()
		_ = lock.Close()
		return invalid()
	}
	// SealInherited normally did this already. Keep it explicit for direct callers and tests.
	syscall.CloseOnExec(lockFD)
	ln.(*osproc.UnixListener).SetUnlinkOnClose(false)
	inheritedSockets()
	return &ResidentTransport{Listener: ln, lock: lock}, true, nil
}

// PrepareExec duplicates the attach listener and run lock for the next image, and with sockets (the replacement's
// node-update-check said socket_handover) node.sock's and runtime.sock's kept listeners too. A kept socket that cannot
// be duplicated is left out: the next image binds it anew, as without the handover.
func (t *ResidentTransport) PrepareExec(sockets bool) (*ResidentFiles, error) {
	listener, err := t.Listener.(*osproc.UnixListener).File()
	if err != nil {
		return nil, err
	}
	fd, err := unix.FcntlInt(t.lock.Fd(), unix.F_DUPFD_CLOEXEC, 3)
	if err != nil {
		_ = listener.Close()
		return nil, err
	}
	files := &ResidentFiles{listener: listener, lock: os.NewFile(uintptr(fd), "resident-lock")}
	if sockets {
		kept := keptListeners()
		for i, path := range handedSocketPaths() {
			if ln := kept[path]; ln != nil {
				if f, err := ln.File(); err == nil {
					files.sockets[i] = f
				}
			}
		}
	}
	return files, nil
}

func (f *ResidentFiles) Close() {
	_ = f.listener.Close()
	_ = f.lock.Close()
	for _, s := range f.sockets {
		if s != nil {
			_ = s.Close()
		}
	}
}

// handoverEnv is env for the next image: without any earlier ticket, with this one's.
func (f *ResidentFiles) handoverEnv(env []string) []string {
	clean := make([]string, 0, len(env)+2)
	for _, entry := range env {
		if !strings.HasPrefix(entry, residentHandoverEnv+"=") && !strings.HasPrefix(entry, residentSocketsEnv+"=") {
			clean = append(clean, entry)
		}
	}
	clean = append(clean, fmt.Sprintf("%s=%d:%d:%d", residentHandoverEnv, os.Getpid(), f.listener.Fd(), f.lock.Fd()))
	if f.sockets[0] != nil || f.sockets[1] != nil {
		var fds [2]uintptr
		for i, s := range f.sockets {
			if s != nil {
				fds[i] = s.Fd()
			}
		}
		clean = append(clean, fmt.Sprintf("%s=%d:%d:%d", residentSocketsEnv, os.Getpid(), fds[0], fds[1]))
	}
	return clean
}

func (f *ResidentFiles) Exec(path string, args, env []string) error {
	// Nothing in this process accepts on the kept sockets any more: what arrives waits in their backlogs for the
	// next image (an exec that fails gives them back). First, before any Fd below: Fd puts the socket (every copy of
	// it) in blocking mode, and an Accept still waiting on it then would never see its deadline (osproc/accept_darwin.go).
	release := quiesceKept()
	defer func() {
		for _, s := range f.sockets { // only reached when the exec failed: the views accept again, non-blocking
			if s != nil {
				_ = syscall.SetNonblock(int(s.Fd()), true)
			}
		}
		release()
	}()
	clean := f.handoverEnv(env)
	// No other child may inherit the listener or lock between clearing close-on-exec and exec.
	syscall.ForkLock.RLock()
	defer syscall.ForkLock.RUnlock()
	files := []*os.File{f.listener, f.lock}
	for _, s := range f.sockets {
		if s != nil {
			files = append(files, s)
		}
	}
	for _, file := range files {
		if _, err := unix.FcntlInt(file.Fd(), unix.F_SETFD, 0); err != nil {
			for _, seal := range files {
				syscall.CloseOnExec(int(seal.Fd()))
			}
			return err
		}
	}
	err := syscall.Exec(path, args, clean)
	for _, file := range files {
		syscall.CloseOnExec(int(file.Fd()))
	}
	return err
}
