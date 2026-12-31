// Package fullclient runs the web's full herdr view (docs/integrations/terminal.md "Full herdr UI"): on request it runs
// the host's own client in a PTY (herdr: `herdr session attach`) and relays its bytes to the hub (herdr.client.data);
// keys, resizes and acks come back as events. One client per browser view. Whatever ends a view — the hub says so, its
// lease runs out, the connection to the hub ends, the browser stops reading, the client quits — ends the client process
// too; nothing is left running on the computer.
//
// It also keeps the herdr focus and the views in step (focus.go).
//
//persona:layer application
package fullclient

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/herdr"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/secretref/scrub"
)

const (
	// maxClients: full clients at once on this machine (each is a herdr client process and a PTY).
	maxClients = 4
	// window: bytes given to the hub and not acknowledged by the browser yet; past it the PTY is not read, so the
	// client blocks on a full terminal buffer instead of this process buffering without bound.
	window = 256 << 10
	// inputQueue: keys and pastes waiting to be written to the client; a client that takes none is dropped.
	inputQueue = 256
	// maxCols and maxRows bound the grid a browser may ask for.
	maxCols, maxRows = 500, 300
)

var (
	// stallAfter: how long a full window may wait for an ack before the browser counts as gone.
	stallAfter = 60 * time.Second
	// leaseTime: a client the hub said nothing about for this long is closed (the hub sends herdr.client.keepalive every
	// 20 s), in case the hub lost track of it.
	leaseTime = 75 * time.Second
)

var errNoFullClient = fmt.Errorf("%w: this machine has no host that can run a full client (herdr on Linux or macOS)", host.ErrUnsupported)

// Site is what only the computer around the views can say.
type Site interface {
	// Pane is the pane a terminal call is about: a "pane:" address, a session's pane, or the shell its agent left.
	Pane(ctx context.Context, id string) (string, error)
	// SessionOfPane is the agent session bound to a pane, "" for a plain shell.
	SessionOfPane(pane string) string
}

// Link is the node connection the views run over: its peer (nil without a hub), the engines it drives and what hides
// secrets in a client's output.
type Link struct {
	peer  *rpc.Peer
	hosts *host.Registry
	scrub *scrub.SecretScrubber
}

// NewLink builds the connection's values.
func NewLink(peer *rpc.Peer, hosts *host.Registry, hide *scrub.SecretScrubber) Link {
	return Link{peer: peer, hosts: hosts, scrub: hide}
}

// notify tells the hub, when there is one.
func (l Link) notify(event string, payload any) {
	if l.peer != nil {
		_ = l.peer.Notify(event, payload)
	}
}

// hide is b with the values handed to Agent starts hidden. A value split between two pieces is not found.
func (l Link) hide(b []byte) []byte {
	if !l.scrub.Active() {
		return b
	}
	return l.scrub.Bytes(bytes.Clone(b))
}

// fullHost is the host that can run a full client on this machine.
func (l Link) fullHost() host.FullClienter {
	for _, h := range l.hosts.All() {
		if f, ok := h.(host.FullClienter); ok && f.CanFullClient() {
			return f
		}
	}
	return nil
}

// Views are the full clients of one node connection, by the client id the hub gave them, and their focus sync. It owns
// both with their locks. The zero value is ready.
//
// mu is innermost: nothing else is called or locked while it is held.
type Views struct {
	mu    sync.Mutex
	byID  map[string]*client
	focus focusBook
}

// of is the client of id, nil when it has none.
func (v *Views) of(id string) *client {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.byID[id]
}

// all are the clients running now.
func (v *Views) all() []*client {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.Collect(maps.Values(v.byID))
}

// add registers f under its id, unless the id is taken or the machine runs as many as it may.
func (v *Views) add(f *client) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	switch {
	case v.byID[f.id] != nil:
		return errors.New("this client id is in use")
	case len(v.byID) >= maxClients:
		return &rpc.Error{Code: "too_many", Message: fmt.Sprintf("this computer already runs %d full herdr views", maxClients)}
	}
	if v.byID == nil {
		v.byID = map[string]*client{}
	}
	v.byID[f.id] = f
	return nil
}

// removeIfCurrent drops f when it still is the client of its id.
func (v *Views) removeIfCurrent(f *client) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.byID[f.id] == f {
		delete(v.byID, f.id)
	}
}

// Manager runs the views over one connection.
type Manager struct {
	views *Views
	link  Link
	site  Site
}

// NewManager runs views over link on the computer site describes.
func NewManager(views *Views, link Link, site Site) *Manager {
	return &Manager{views: views, link: link, site: site}
}

// client is one running client.
type client struct {
	views *Views
	link  Link
	id    string
	ctx   context.Context
	end   context.CancelFunc

	in    chan []byte   // keys for the client, written in order off the event loop
	acked chan struct{} // signalled when the browser acknowledged something
	gone  chan struct{} // closed when the client is stopped and its process is gone

	mu    sync.Mutex
	hc    host.FullClient
	sent  int64
	ack   int64
	lease time.Time
	// activeAt: when the user last did something in the client (keys, a click; not the mouse passing over it), which
	// is how a focus change is attributed to it (focus.go).
	activeAt time.Time
	once     sync.Once

	// leaseFor is leaseTime when the client opened: watch outlives the call that opened it, so it does not read the
	// package variable again.
	leaseFor time.Duration

	// session is the herdr session the client is attached to ("" the own server): it shows that server's panes only
	// (#2196, focusSession).
	session string
}

// Open starts a full client for the hub's herdr.client.open and answers its grid: client_id names it in every later
// message; with a session or pane address and focus, the host shows that pane's tab first.
func (m *Manager) Open(ctx context.Context, params json.RawMessage) (map[string]int, error) {
	var a struct {
		ClientID  string `json:"client_id"`
		SessionID string `json:"session_id"`
		Cols      int    `json:"cols"`
		Rows      int    `json:"rows"`
		Focus     bool   `json:"focus"`
	}
	if err := json.Unmarshal(params, &a); err != nil || a.ClientID == "" || len(a.ClientID) > 64 {
		return nil, errors.New("bad params")
	}
	if a.Cols < 1 || a.Rows < 1 || a.Cols > maxCols || a.Rows > maxRows {
		return nil, fmt.Errorf("bad size %dx%d", a.Cols, a.Rows)
	}
	fh := m.link.fullHost()
	if fh == nil {
		return nil, errNoFullClient
	}
	opts := host.FullClientOptions{Cols: a.Cols, Rows: a.Rows}
	if a.Focus && a.SessionID != "" {
		if pane, err := m.site.Pane(ctx, a.SessionID); err == nil {
			if h, ref := m.link.hosts.Pane(pane); h != nil {
				opts.Pane = &ref
			}
		}
	}

	cctx, cancel := context.WithCancel(context.Background())
	f := &client{views: m.views, link: m.link, id: a.ClientID, ctx: cctx, end: cancel, in: make(chan []byte, inputQueue),
		acked: make(chan struct{}, 1), gone: make(chan struct{}), lease: time.Now(), leaseFor: leaseTime}
	if opts.Pane != nil && opts.Pane.Kind == host.Herdr {
		f.session, _ = herdr.SplitID(opts.Pane.ID)
	}
	if err := m.views.add(f); err != nil {
		cancel()
		return nil, err
	}

	hc, err := fh.StartFullClient(ctx, opts, f.emit)
	if err != nil {
		f.stop("", false)
		return nil, err
	}
	f.mu.Lock()
	f.hc = hc
	f.mu.Unlock()
	if cctx.Err() != nil { // stopped while it was starting: stop saw no client to close
		hc.Close()
		return nil, errors.New("closed while starting")
	}
	go f.writeLoop()
	go f.watch()
	return map[string]int{"cols": a.Cols, "rows": a.Rows}, nil
}

// emit is the client's output on its way to the hub. It waits while the browser is a window behind, which is what
// stops the client (the PTY is not read meanwhile).
func (f *client) emit(b []byte) {
	for {
		f.mu.Lock()
		room := f.sent-f.ack < window
		f.mu.Unlock()
		if room {
			break
		}
		select {
		case <-f.acked:
		case <-f.ctx.Done():
			return
		case <-time.After(stallAfter):
			go f.stop("the browser stopped reading the terminal", true)
			return
		}
	}
	b = f.link.hide(b) // base64 below: the connection's own hiding cannot see into it
	f.mu.Lock()
	f.sent += int64(len(b)) // what goes, as the browser counts it
	f.mu.Unlock()
	f.link.notify("herdr.client.data", clientData{ClientID: f.id, Data: base64.StdEncoding.EncodeToString(b)})
}

// clientData is herdr.client.data's payload: what the client drew, in base64.
type clientData struct {
	ClientID string `json:"client_id"`
	Data     string `json:"data"`
}

// clientEnd is herdr.client.end's payload: the client ended here, and why.
type clientEnd struct {
	ClientID string `json:"client_id"`
	Error    string `json:"error"`
}

// writeLoop types what the hub forwarded, in order. It is its own goroutine because a client that stopped reading
// would block the write, and the node's event loop must not wait for it.
func (f *client) writeLoop() {
	for {
		select {
		case <-f.ctx.Done():
			return
		case b := <-f.in:
			f.mu.Lock()
			hc := f.hc
			f.mu.Unlock()
			if hc != nil {
				_ = hc.Write(b)
			}
		}
	}
}

// watch ends the client's story: it quit, the hub's lease ran out, or it was stopped from outside.
func (f *client) watch() {
	f.mu.Lock()
	hc := f.hc
	f.mu.Unlock()
	t := time.NewTicker(f.leaseFor / 5)
	defer t.Stop()
	for {
		select {
		case <-f.ctx.Done():
			return
		case <-hc.Done():
			why := "the herdr client ended"
			if err := hc.Err(); err != nil {
				why = err.Error()
			}
			f.stop(why, true)
			return
		case <-t.C:
			f.mu.Lock()
			over := time.Since(f.lease) > f.leaseFor
			f.mu.Unlock()
			if over {
				f.stop("the hub stopped renewing the full herdr view", true)
				return
			}
		}
	}
}

// stop ends the client and its process, once. With tell, the hub is told why (herdr.client.end); a close the hub asked
// for needs no telling.
func (f *client) stop(why string, tell bool) {
	f.once.Do(func() {
		f.end()
		f.views.removeIfCurrent(f)
		f.mu.Lock()
		hc := f.hc
		f.mu.Unlock()
		if hc != nil {
			hc.Close()
		}
		close(f.gone)
		if tell {
			f.link.notify("herdr.client.end", clientEnd{ClientID: f.id, Error: why})
		}
	})
	<-f.gone
}

func (f *client) renew() {
	f.mu.Lock()
	f.lease = time.Now()
	f.mu.Unlock()
}

// CloseAll ends every full client of this hub connection (the connection ended): none outlives it.
func (m *Manager) CloseAll() {
	var wg sync.WaitGroup
	for _, f := range m.views.all() {
		wg.Go(func() { f.stop("", false) })
	}
	wg.Wait()
}

// OnEvent handles what the hub forwards about full clients; true when the event was one. Events come in order.
func (m *Manager) OnEvent(event string, params json.RawMessage) bool {
	switch event {
	case "herdr.client.input", "herdr.client.resize", "herdr.client.ack", "herdr.client.close", "herdr.client.keepalive":
	case "herdr.client.focus": // a view shows another session or pane (focus.go)
		m.requestFocus(params)
		return true
	default:
		return false
	}
	var p struct {
		ClientID  string   `json:"client_id"`
		ClientIDs []string `json:"client_ids"`
		Data      string   `json:"data"`
		B64       string   `json:"b64"`
		Cols      int      `json:"cols"`
		Rows      int      `json:"rows"`
		Bytes     int64    `json:"bytes"`
	}
	if json.Unmarshal(params, &p) != nil {
		return true
	}
	if event == "herdr.client.keepalive" {
		for _, id := range p.ClientIDs {
			if f := m.views.of(id); f != nil {
				f.renew()
			}
		}
		return true
	}
	f := m.views.of(p.ClientID)
	if f == nil {
		return true
	}
	f.renew()
	switch event {
	case "herdr.client.input":
		b := []byte(p.Data)
		if p.B64 != "" {
			var err error
			if b, err = base64.StdEncoding.DecodeString(p.B64); err != nil {
				return true
			}
		}
		if len(b) == 0 {
			return true
		}
		f.markActive(b)
		select {
		case f.in <- b:
		default: // it takes nothing: not a client to keep
			go f.stop("the herdr client takes no input", true)
		}
	case "herdr.client.resize":
		f.mu.Lock()
		hc := f.hc
		f.mu.Unlock()
		if hc != nil && p.Cols > 0 && p.Rows > 0 && p.Cols <= maxCols && p.Rows <= maxRows {
			_ = hc.Resize(p.Cols, p.Rows)
		}
	case "herdr.client.ack":
		f.mu.Lock()
		if p.Bytes > f.ack && p.Bytes <= f.sent { // cumulative, and never more than was sent
			f.ack = p.Bytes
		}
		f.mu.Unlock()
		select {
		case f.acked <- struct{}{}:
		default:
		}
	case "herdr.client.close":
		go f.stop("", false)
	}
	return true
}
