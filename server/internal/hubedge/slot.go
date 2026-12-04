package hubedge

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// What the edge tells a slot it starts, in its environment (cleared once read, so nothing the slot starts sees it).
const (
	EnvSlot    = "PERSONA_HUB_SLOT"         // the slot's name: a or b
	EnvRole    = "PERSONA_HUB_SLOT_ROLE"    // standby (wait for activate) or active (serve at once)
	EnvSockets = "PERSONA_HUB_SLOT_SOCKETS" // port=path;port=path: where to listen for each of the edge's ports
)

// The slot's ends of the two pipes: fd 3 reads what the edge says, fd 4 writes to it.
const (
	slotReadFD  = 3
	slotWriteFD = 4
)

// RespawnCode is the exit code with which a slot asks the edge to start it again at once, on the same binary path:
// it restored the binary that ran before an update (selfupdate.go boot) and that one should run instead.
const RespawnCode = 75

// ErrReleased: the edge told the slot to stop (or went away) before it was activated.
var ErrReleased = errors.New("hubedge: released")

// ErrNoSocket: the edge holds no port for that address (it was not in hub.json when the service started, or the edge
// could not listen on it: a LAN address DHCP has moved).
var ErrNoSocket = errors.New("hubedge: the edge has no socket for this port")

// Slot is a hub process the edge started: its end of the edge's pipes and the sockets it serves on.
type Slot struct {
	Name    string
	Standby bool              // started as a standby: StandbyReady before serving
	sockets map[string]string // port -> socket path

	out      *lineWriter
	closeFn  func() error
	activate chan struct{}
	released chan struct{}
	failed   chan string // switch_failed reasons

	mu           sync.Mutex
	serving      bool
	actOnce      sync.Once
	relOnce      sync.Once
	edgeReleased atomic.Bool
	switchMu     sync.Mutex
}

// FromEnv is the slot this process is, or nil when the edge did not start it.
func FromEnv() (*Slot, error) {
	name := os.Getenv(EnvSlot)
	if name == "" {
		return nil, nil
	}
	s := &Slot{Name: name, Standby: os.Getenv(EnvRole) == "standby",
		sockets: map[string]string{}, activate: make(chan struct{}), released: make(chan struct{}), failed: make(chan string, 1)}
	for _, kv := range strings.Split(os.Getenv(EnvSockets), ";") {
		if port, path, ok := strings.Cut(kv, "="); ok && port != "" && path != "" {
			s.sockets[port] = path
		}
	}
	for _, k := range []string{EnvSlot, EnvRole, EnvSockets} {
		_ = os.Unsetenv(k)
	}
	in, out, err := slotPipes()
	if err != nil {
		return nil, err
	}
	s.out = &lineWriter{w: out}
	msgs := make(chan Msg, 8)
	go readMsgs(in, msgs)
	go s.dispatch(msgs)
	return s, nil
}

// Register connects an externally managed slot (such as a sibling container) to a running ExternalSlots edge over
// its control socket, receives its assigned role and socket paths, and keeps the connection open as its control channel.
func Register(ctx context.Context, control, name string, standby bool, version string, build int64) (*Slot, error) {
	if name == "" {
		return nil, errors.New("hubedge: slot name is required")
	}
	for {
		c, err := net.DialTimeout("unix", control, 2*time.Second)
		if err != nil {
			select {
			case <-ctx.Done():
				return nil, fmt.Errorf("hubedge: register slot %s on %s: %w", name, control, ctx.Err())
			case <-time.After(200 * time.Millisecond):
				continue
			}
		}
		_ = c.SetDeadline(time.Now().Add(10 * time.Second))
		w := &lineWriter{w: c}
		if err := w.send(Msg{
			T: MsgRegister, Proto: Proto, Slot: name, Standby: standby,
			Version: version, Build: build, PID: os.Getpid(),
		}); err != nil {
			_ = c.Close()
			return nil, fmt.Errorf("hubedge: send register: %w", err)
		}
		br := bufio.NewReader(c)
		line, err := br.ReadBytes('\n')
		if err != nil {
			_ = c.Close()
			return nil, fmt.Errorf("hubedge: read registered reply: %w", err)
		}
		var reply Msg
		if err := json.Unmarshal(line, &reply); err != nil || reply.T != MsgRegistered {
			_ = c.Close()
			return nil, errors.New("hubedge: unexpected register response from edge")
		}
		if !reply.OK {
			_ = c.Close()
			return nil, fmt.Errorf("hubedge: register slot %s refused: %s", name, reply.Reason)
		}
		_ = c.SetDeadline(time.Time{})
		sockets := map[string]string{}
		for port, path := range reply.Sockets {
			sockets[port] = path
		}
		s := &Slot{
			Name:     reply.Slot,
			Standby:  reply.Standby,
			sockets:  sockets,
			out:      w,
			closeFn:  c.Close,
			activate: make(chan struct{}),
			released: make(chan struct{}),
			failed:   make(chan string, 1),
		}
		msgs := make(chan Msg, 8)
		go readMsgs(br, msgs)
		go s.dispatch(msgs)
		return s, nil
	}
}

// Close closes an externally registered slot's control connection. Pipe-based subprocess slots are closed on exit.
func (s *Slot) Close() error {
	if s == nil || s.closeFn == nil {
		return nil
	}
	return s.closeFn()
}

func (s *Slot) dispatch(msgs <-chan Msg) {
	for m := range msgs {
		switch m.T {
		case MsgActivate:
			s.actOnce.Do(func() { close(s.activate) })
		case MsgRelease:
			s.edgeReleased.Store(true)
			s.release()
		case MsgSwitchFailed:
			select {
			case s.failed <- m.Reason:
			default:
			}
		}
	}
	s.release() // the edge is gone: a slot nobody relays to must not go on holding the hub's machines
}

func (s *Slot) release() { s.relOnce.Do(func() { close(s.released) }) }

// Released is closed once the edge says stop, or goes away.
func (s *Slot) Released() <-chan struct{} { return s.released }

func (s *Slot) send(m Msg) {
	if err := s.out.send(m); err != nil {
		s.release()
	}
}

// Hello says who this slot is; first thing, before anything can fail.
func (s *Slot) Hello(version string, build int64) {
	s.send(Msg{T: MsgHello, Proto: Proto, Version: version, Build: build, PID: os.Getpid(), Slot: s.Name})
}

// Ready says the slot listens on its sockets: the route may move to it.
func (s *Slot) Ready() {
	s.mu.Lock()
	s.serving = true
	s.mu.Unlock()
	s.send(Msg{T: MsgReady})
}

// Serving: Ready was said (the slot may hand over to a new binary; before that it can only exit).
func (s *Slot) Serving() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.serving
}

// Failed says the slot cannot start, why; it exits right after.
func (s *Slot) Failed(reason string) { s.send(Msg{T: MsgFailed, Reason: reason}) }

// Confirmed says the update this slot is the result of is confirmed: the edge's own check of it ends.
func (s *Slot) Confirmed() { s.send(Msg{T: MsgConfirmed}) }

// StandbyReady says a standby slot checked itself, then waits for activate. ErrReleased: told to stop instead.
func (s *Slot) StandbyReady(ctx context.Context) error {
	s.send(Msg{T: MsgStandby})
	select {
	case <-s.activate:
		return nil
	case <-s.released:
		return ErrReleased
	case <-ctx.Done():
		return ctx.Err()
	}
}

// Switch asks the edge to replace this slot by binary. It returns nil once the edge releases this slot (the new one
// is taking over: this process stops), or why the new one did not come up (this slot stays active).
func (s *Slot) Switch(ctx context.Context, binary, prev, kind string, expect int64) error {
	return s.switchRequest(ctx, Msg{T: MsgSwitch, Binary: binary, Prev: prev, Kind: kind, Expect: expect})
}

// SwitchControlled holds the Edge's route through the candidate's stopped backup and migration.
func (s *Slot) SwitchControlled(ctx context.Context, binary string, expect int64) error {
	return s.switchRequest(ctx, Msg{T: MsgSwitch, Binary: binary, Kind: KindUpdate, Expect: expect, Controlled: true})
}

func (s *Slot) switchRequest(ctx context.Context, m Msg) error {
	s.switchMu.Lock()
	defer s.switchMu.Unlock()
	select {
	case <-s.failed: // an old answer
	default:
	}
	if err := s.out.send(m); err != nil {
		s.release()
		return fmt.Errorf("hubedge: send switch: %w", err)
	}
	select {
	case <-s.released:
		return s.switchReleaseErr()
	case why := <-s.failed:
		return fmt.Errorf("%s", why)
	case <-ctx.Done():
		// The release ends the hub's context right after it is closed: that is the switch going through, not
		// giving up on it (a caller undoing the update now would put the old binary back under the new slot).
		select {
		case <-s.released:
			return s.switchReleaseErr()
		default:
			return ctx.Err()
		}
	}
}

func (s *Slot) switchReleaseErr() error {
	if s.edgeReleased.Load() {
		return nil
	}
	return errors.New("hubedge: edge connection closed before release")
}

// Listen is the slot's listener for the edge's port at addr (host:port as in hub.json).
func (s *Slot) Listen(addr string) (net.Listener, error) {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return nil, fmt.Errorf("listen %q: %w", addr, err)
	}
	path, ok := s.sockets[port]
	if !ok {
		return nil, fmt.Errorf("listen %q: %w (port %s; restart the hub service after changing its addresses)", addr, ErrNoSocket, port)
	}
	tcp, err := net.ResolveTCPAddr("tcp", addr)
	if err != nil {
		return nil, err
	}
	return ListenSlot(path, tcp)
}
