//go:build unix

package hubedge

import (
	"bufio"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/nwverse/persona/server/internal/procs"
)

// slotHandle abstracts a hub slot's control transport and lifecycle across edge-spawned subprocesses and
// externally managed container slots registering over the control Unix socket.
type slotHandle interface {
	Name() string
	Sockets() map[string]string
	Messages() <-chan Msg
	Exited() <-chan struct{}
	Send(Msg) error
	Kill()
	Alive() bool
	Released() bool
	MarkReleased()
	PID() int
	IsExternal() bool
}

var _ slotHandle = (*proc)(nil)

// proc is one slot: either a hub subprocess the edge started or an external slot registered over Control.
type proc struct {
	name, binary string
	cmd          *exec.Cmd
	conn         net.Conn
	external     bool
	out          *lineWriter
	msgs         chan Msg // closed once the slot's pipe or control connection ends
	exited       chan struct{}
	exitCode     int
	helloMu      sync.Mutex
	hello        Msg
	sockets      map[string]string      // port -> path
	found        map[string]os.FileInfo // path -> the file already there when the slot started (not its own)
	started      time.Time
	released     atomic.Bool // the edge asked it to stop (release) or held traffic ahead of external stop
	standbyReady atomic.Bool // external standby reported MsgStandby
	standbyCh    chan struct{}
	failReason   string
}

func (p *proc) Name() string               { return p.name }
func (p *proc) Sockets() map[string]string { return p.sockets }
func (p *proc) Messages() <-chan Msg       { return p.msgs }
func (p *proc) Exited() <-chan struct{}    { return p.exited }
func (p *proc) Send(m Msg) error           { return p.out.send(m) }
func (p *proc) Released() bool             { return p.released.Load() }
func (p *proc) MarkReleased()              { p.released.Store(true) }
func (p *proc) IsExternal() bool           { return p.external }
func (p *proc) Alive() bool                { return p.alive() }

func (p *proc) setHello(m Msg) {
	p.helloMu.Lock()
	p.hello = m
	p.helloMu.Unlock()
}

func (p *proc) helloMsg() Msg {
	p.helloMu.Lock()
	defer p.helloMu.Unlock()
	return p.hello
}

func (p *proc) PID() int {
	if p.cmd != nil && p.cmd.Process != nil {
		return p.cmd.Process.Pid
	}
	return p.helloMsg().PID
}

func (p *proc) Kill() {
	if p == nil || !p.alive() {
		return
	}
	if p.external {
		if p.conn != nil {
			_ = p.conn.Close()
		}
		<-p.exited
		return
	}
	if p.cmd != nil && p.cmd.Process != nil {
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
	}
	<-p.exited
}

func (p *proc) send(m Msg) { _ = p.out.send(m) }

func (p *proc) alive() bool {
	if p.exited == nil {
		return false
	}
	select {
	case <-p.exited:
		return false
	default:
		return true
	}
}

func (e *edge) slotSockets(name string) (map[string]string, map[string]os.FileInfo, string) {
	sockets := map[string]string{}
	found := map[string]os.FileInfo{}
	var socks string
	for _, ln := range e.o.Listeners {
		_, port, _ := net.SplitHostPort(ln.Addr().String())
		path := filepath.Join(e.o.RunDir, "slot-"+name+"-"+port+".sock")
		sockets[port] = path
		if fi, err := os.Lstat(path); err == nil {
			found[path] = fi
		}
		if socks != "" {
			socks += ";"
		}
		socks += port + "=" + path
	}
	return sockets, found, socks
}

func (e *edge) newExternalProc(name string, reg Msg, c net.Conn, br *bufio.Reader) *proc {
	sockets, found, _ := e.slotSockets(name)
	p := &proc{
		name:      name,
		external:  true,
		conn:      c,
		out:       &lineWriter{w: c},
		msgs:      make(chan Msg, 16),
		exited:    make(chan struct{}),
		standbyCh: make(chan struct{}),
		hello:     reg,
		sockets:   sockets,
		found:     found,
		started:   time.Now(),
	}
	go func() {
		defer func() {
			_ = c.Close()
			p.removeSockets()
			close(p.exited)
		}()
		readMsgs(br, p.msgs)
	}()
	return p
}

// spawn starts binary as the next slot: standby waits for activate, otherwise it serves at once. It takes the name the
// slot that served last is not using, so a standby never shares the serving slot's sockets (nor removes them as it
// exits), however many standbys failed before it.
func (e *edge) spawn(binary string, standby bool) (*proc, error) {
	name := "a"
	e.mu.Lock()
	if e.served == "a" {
		name = "b"
	}
	e.mu.Unlock()
	sockets, found, socks := e.slotSockets(name)
	p := &proc{name: name, binary: binary, msgs: make(chan Msg, 8), exited: make(chan struct{}),
		sockets: sockets, found: found}
	toSlotR, toSlotW, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	fromSlotR, fromSlotW, err := os.Pipe()
	if err != nil {
		_ = toSlotR.Close()
		_ = toSlotW.Close()
		return nil, err
	}
	role := "active"
	if standby {
		role = "standby"
	}
	env := procs.ChildEnv(append(os.Environ(), EnvSlot+"="+name, EnvRole+"="+role, EnvSockets+"="+socks))
	cmd := exec.Command(binary, e.o.Args...)
	cmd.Env = env
	cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
	cmd.ExtraFiles = []*os.File{toSlotR, fromSlotW}       // fds 3 and 4 (slot.go)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} // its own group: what it started goes with it (kill)
	err = cmd.Start()
	_ = toSlotR.Close()
	_ = fromSlotW.Close()
	if err != nil {
		_ = toSlotW.Close()
		_ = fromSlotR.Close()
		return nil, err
	}
	p.cmd, p.out, p.started = cmd, &lineWriter{w: toSlotW}, time.Now()
	go func() {
		defer fromSlotR.Close()
		readMsgs(fromSlotR, p.msgs)
	}()
	go func() {
		_ = cmd.Wait()
		p.exitCode = cmd.ProcessState.ExitCode()
		_ = toSlotW.Close()
		p.removeSockets()
		close(p.exited)
	}()
	e.logf("hub edge: slot %s started (%s, %s, pid %d)", name, binary, role, cmd.Process.Pid)
	return p, nil
}

// removeSockets removes the socket files p left behind, and only those: a file that was already there when p started
// and is still the same one (same inode and modification time: a file system may hand a freed inode out again) is not
// p's, since p never listened, so it stays.
func (p *proc) removeSockets() {
	for _, path := range p.sockets {
		now, err := os.Lstat(path)
		if err != nil {
			continue
		}
		if was, ok := p.found[path]; ok && os.SameFile(was, now) && was.ModTime().Equal(now.ModTime()) {
			continue
		}
		_ = os.Remove(path)
	}
}

var errSlotTimeout = errors.New("slot timed out")

// await reads p's messages until want: hello is kept on the way. A failed message, the slot exiting or the time
// running out is the error.
func (e *edge) await(p *proc, want string, within time.Duration) error {
	var deadline <-chan time.Time
	if within > 0 {
		t := time.NewTimer(within)
		defer t.Stop()
		deadline = t.C
	}
	for {
		select {
		case m, ok := <-p.msgs:
			if !ok {
				<-p.exited
				return fmt.Errorf("it exited (code %d)", p.exitCode)
			}
			switch m.T {
			case MsgHello:
				p.setHello(m)
			case MsgFailed:
				return errors.New(m.Reason)
			}
			if m.T == want {
				return nil
			}
		case <-deadline:
			return fmt.Errorf("no %s within %s: %w", want, within, errSlotTimeout)
		case <-e.ctx.Done():
			return e.ctx.Err()
		}
	}
}

func (e *edge) awaitActivation(p *proc, controlled bool) error {
	err := e.await(p, MsgReady, e.activationWait(controlled))
	if err == nil {
		return nil
	}
	if e.ctx.Err() == nil && e.o.ClaimActivationRollback != nil {
		if blocked := e.o.ClaimActivationRollback(p.helloMsg().Build, controlled); blocked != nil {
			if errors.Is(err, errSlotTimeout) {
				// The candidate owns the commit boundary. Hold traffic until it reports readiness or exits.
				e.logf("hub edge: slot %s is still activating and rollback is blocked: %v", p.name, blocked)
				err = e.await(p, MsgReady, 0)
				if err == nil {
					return nil
				}
				if e.ctx.Err() != nil {
					e.release(p)
					return e.ctx.Err()
				}
			}
			return fmt.Errorf("%w: %w", errUpdateRecovery, errors.Join(err, blocked))
		}
	}
	e.kill(p)
	return err
}

// kill ends p and what it started, at once.
func (e *edge) kill(p *proc) {
	if p == nil {
		return
	}
	p.Kill()
}

// release asks p to stop the way a planned stop does and waits for it; past ReleaseWait it is killed.
func (e *edge) release(p *proc) {
	if p == nil || !p.alive() {
		return
	}
	p.released.Store(true)
	p.send(Msg{T: MsgRelease})
	select {
	case <-p.exited:
	case <-time.After(e.o.ReleaseWait):
		e.logf("hub edge: slot %s did not stop within %s: killed", p.name, e.o.ReleaseWait)
		e.kill(p)
	}
}

// startActive runs binary as a slot that serves at once and waits until it does.
func (e *edge) startActive(binary string) (*proc, error) {
	var controlled bool
	if e.o.AdmitStart != nil {
		var err error
		controlled, err = e.o.AdmitStart(binary)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", errUpdateRecovery, err)
		}
	}
	p, err := e.spawn(binary, false)
	if err != nil {
		return nil, err
	}
	if err := e.awaitActivation(p, controlled); err != nil {
		return nil, err
	}
	h := p.helloMsg()
	e.logf("hub edge: slot %s serving (%s, build %d)", p.name, h.Version, h.Build)
	return p, nil
}
