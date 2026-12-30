package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/localport"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost"
	"github.com/nwverse/persona/server/internal/node/machineops/local/portscan"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/streams"
)

// The ports the agents listen on (docs/operations/ports.md): each live agent's processes — what runs under it and what else
// runs on its terminal — and the TCP ports they listen on that answer HTTP, with the page's title. They go out with
// the session list; the list is pushed again only when they change.
//
// Process/socket enumeration and the scan state and judgments live in machineops.PortScanner; this file supplies the
// node-only facts (panes, host processes, argv, shell names), keeps the sweep loop and the port.dial / port.probe
// RPC handlers, and the process/listener enumeration adapters the Antigravity domain still reads.

// portSources answers what a port scan asks of the node (machineops.PortSources).
type portSources struct{ n *Node }

func (s portSources) LivePaneIDs() []string {
	var ids []string
	for _, a := range s.n.panes.View().Agents() {
		if a.PaneID != "" {
			ids = append(ids, a.PaneID)
		}
	}
	return ids
}

func (s portSources) PaneProcesses(ctx context.Context, pane string) ([]int, error) {
	return s.n.paneProcesses(ctx, pane)
}

func (s portSources) PanesForPID(pid int) []string          { return s.n.panesOfPID(pid) }
func (s portSources) ProcessArgv(pid int) ([]string, error) { return updateProcessArgv(pid) }
func (s portSources) IsShellCommand(cmd string) bool        { return shellProgram(cmd) }

// panesOfPID are the panes a process's engine pane variables name, as the hosts write PaneIDs.
func (n *Node) panesOfPID(pid int) []string { return n.enginePaneRefs(paneEnvOfPID(pid)) }

// watchPorts scans while the node serves the hub.
func (n *Node) watchPorts(ctx context.Context) {
	t := time.NewTicker(portscan.PortSweep)
	defer t.Stop()
	var last time.Time
	for {
		kicked := false
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-n.ports.KickChan():
			kicked = true
			select {
			case <-ctx.Done():
				return
			case <-time.After(max(500*time.Millisecond, time.Until(last.Add(portscan.PortKickGap)))):
			}
		}
		last = time.Now()
		if n.ports.Scan(ctx, portSources{n}, n.logger.Printf, kicked) {
			n.notifySessions()
		}
	}
}

// proc is one process as the Antigravity domain reads it (ppid, controlling terminal, command).
type proc struct {
	ppid int
	tty  string
	cmd  string
}

// procChildren is each process's children, in pid order.
func procChildren(procs map[int]proc) map[int][]int {
	children := map[int][]int{}
	for pid, p := range procs {
		if p.ppid > 0 && p.ppid != pid {
			children[p.ppid] = append(children[p.ppid], pid)
		}
	}
	for _, c := range children {
		slices.Sort(c)
	}
	return children
}

// listener is one listening TCP socket as the Antigravity domain reads it.
type listener struct {
	pid  int
	port int
	addr string // what it is bound to: 127.0.0.1, 0.0.0.0, ::, ::1, a LAN address
	cmd  string
}

// listProcs enumerates processes through the portscan owner and projects them onto the Antigravity DTO.
func listProcs(ctx context.Context) (map[int]proc, error) {
	procs, err := portscan.ListProcs(ctx, updateProcessArgv)
	if err != nil {
		return nil, err
	}
	out := make(map[int]proc, len(procs))
	for pid, p := range procs {
		out[pid] = proc{ppid: p.PPID(), tty: p.TTY(), cmd: p.Cmd()}
	}
	return out, nil
}

func lsofListeners(ctx context.Context, pids []int) ([]listener, error) {
	ls, err := portscan.LsofListeners(ctx, pids)
	if err != nil {
		return nil, err
	}
	return fromPortscanListeners(ls), nil
}

func procfsListeners(root string, pids []int) []listener {
	return fromPortscanListeners(portscan.ProcfsListeners(root, pids))
}

func fromPortscanListeners(in []portscan.Listener) []listener {
	out := make([]listener, 0, len(in))
	for _, l := range in {
		out = append(out, listener{pid: l.PID(), port: l.Port(), addr: l.Addr(), cmd: l.Cmd()})
	}
	return out
}

// portDial is port.dial: a stream (streams.Mux) to the port on this machine, at the address the scan found it on,
// else at loopback. Only this machine's own addresses are ever dialed.
func (n *Node) portDial(ctx context.Context, params json.RawMessage) (any, error) {
	var p devicewire.PortDial
	if err := json.Unmarshal(params, &p); err != nil || p.ID == "" || p.Port <= 0 || p.Port > 65535 {
		return nil, errors.New("port.dial: need id and port")
	}
	link := p.Link && p.Port == termhost.ScreenSharingPort && p.Pair != "" && n.screenLinks() != nil
	if link && p.Attach {
		return n.reattachScreen(p.ID, p.Pair, false)
	}
	addr := ""
	if l, ok := n.ports.ListedPort(p.Port); ok {
		addr = l.Addr
	}
	dctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	c, err := portscan.DialPort(dctx, p.Port, addr)
	if err != nil {
		n.ports.Recheck() // it may be gone: the list says so sooner
		return nil, &rpc.Error{Code: "port_gone", Message: fmt.Sprintf("nothing is listening on port %d", p.Port)}
	}
	if err := n.streams.Open(p.ID); err != nil {
		_ = c.Close()
		return nil, err
	}
	if p.KeepAwake {
		c = &watchedConn{Conn: c, done: awake.watch()}
	}
	if p.Port == termhost.ScreenSharingPort && p.Pair != "" {
		if media := n.screenMedia(); media != nil {
			c = media.Observe(p.Pair, c)     // follow Screen Sharing's login so screen.dial can bind to it (#3954)
			media.AskPermission(p.Pair, nil) // once it signs in: macOS asks for the helper's grant, once per version
		}
		if n.inputs != nil {
			c = n.inputs.wrap(p.Pair, c) // the phone's scroll records out of the stream, to Persona Input (#7775)
		}
	}
	if link {
		// The hub can disable sessions while the TCP dial is in flight.
		n.linksMu.Lock()
		links := n.screenLinks()
		if links != nil {
			relay := links.Open(p.Pair, c)
			n.linksMu.Unlock()
			n.streams.Start(p.ID, relay)
			return map[string]any{"link": 1}, nil
		}
		n.linksMu.Unlock()
	}
	if tcp, ok := c.(streams.HalfCloseConn); ok && p.StreamVersion == devicewire.PortStreamHalfCloseV1 {
		n.streams.StartHalfClose(p.ID, tcp, true)
		return devicewire.PortDialReply{StreamVersion: p.StreamVersion}, nil
	}
	n.streams.Start(p.ID, c)
	return map[string]any{}, nil
}

// reattachScreen is a hub relay rejoining the live screen session for pair (#6398).
func (n *Node) reattachScreen(id, pair string, video bool) (any, error) {
	s := n.screenSession(pair)
	if s == nil || (video && !s.HasVideo()) {
		return nil, &rpc.Error{Code: "session_gone", Message: "no live screen session for this pair"}
	}
	if err := n.streams.Open(id); err != nil {
		return nil, err
	}
	relay, ok := s.Reattach(video)
	if !ok {
		n.streams.Abort(id, errors.New("the screen session ended"))
		return nil, &rpc.Error{Code: "session_gone", Message: "the screen session ended"}
	}
	n.streams.Start(id, relay)
	return map[string]any{"link": 1}, nil
}

// portProbeRPC is port.probe: whether anything answers on the port here, and its page's title.
func (n *Node) portProbeRPC(ctx context.Context, params json.RawMessage) (any, error) {
	var p struct {
		Port int `json:"port"`
	}
	if err := json.Unmarshal(params, &p); err != nil || p.Port <= 0 || p.Port > 65535 {
		return nil, errors.New("port.probe: need a port")
	}
	addr := ""
	if l, ok := n.ports.ListedPort(p.Port); ok {
		addr = l.Addr
	}
	pr := localport.Probe(ctx, p.Port, addr)
	if !pr.HTTP() && pr.Title() == "" {
		// Not HTTP, or nothing there: tell them apart by connecting.
		dctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		c, err := localport.Dial(dctx, p.Port, addr)
		cancel()
		if err != nil {
			return map[string]any{"port": p.Port, "listening": false}, nil
		}
		_ = c.Close()
	}
	return map[string]any{"port": p.Port, "listening": true, "http": pr.HTTP(), "title": pr.Title()}, nil
}
