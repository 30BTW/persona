package machineops

import (
	"context"
	"runtime"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/localport"
	"github.com/nwverse/persona/server/internal/node/machineops/local/portscan"
	"github.com/nwverse/persona/server/internal/proto"
)

// PortSources are the facts of a node that a scan reads: its live panes, their processes and which commands are shells.
type PortSources interface {
	LivePaneIDs() []string
	PaneProcesses(ctx context.Context, pane string) ([]int, error)
	PanesForPID(pid int) []string
	ProcessArgv(pid int) ([]string, error)
	IsShellCommand(cmd string) bool
}

// PortScanner owns the last port scan, per-pane HTTP probe results, listener/process
// caches and the kick channel. It is safe for the sweep goroutine and RPC readers.
type PortScanner struct {
	mu       sync.Mutex
	byPane   map[string][]proto.Port // pane -> its ports, as last found
	probes   map[string]portProbe    // "pid:port" -> what asking it found
	kickCh   chan struct{}
	kickOnce sync.Once

	// scanErr: the last scan's error, logged when it first happens and when scans work again, not every scan
	// (only Scan, on the watch goroutine, touches it).
	scanErr string
	// roots: each live pane's foreground processes as the host last reported them (only Scan touches it).
	roots map[string]portscan.PaneRoots
	// lsof: the last socket listing on macOS (only Scan touches it); relist: the next scan that gets as far as
	// the socket listing reads it even if kicked (a forward found nothing listening on a port the list has).
	lsof    listenerCache
	procs   map[int]portscan.Proc
	procsAt time.Time
	relist  atomic.Bool
}

// kickChan is the buffered signal channel, created lazily for Node zero values.
func (s *PortScanner) kickChan() chan struct{} {
	s.kickOnce.Do(func() { s.kickCh = make(chan struct{}, 1) })
	return s.kickCh
}

// KickChan is the channel the root sweep loop selects on.
func (s *PortScanner) KickChan() <-chan struct{} { return s.kickChan() }

// Kick asks for a scan soon (a transcript grew: a tool call may have started a server).
func (s *PortScanner) Kick() {
	select {
	case s.kickChan() <- struct{}{}:
	default:
	}
}

// Recheck asks for a scan soon that lists the sockets again (a forward found nothing listening: the port may be
// gone, which a reused listing would not show).
func (s *PortScanner) Recheck() {
	s.relist.Store(true)
	s.Kick()
}

// mayReuseListing: whether a scan about to list the sockets may reuse the last listing: only a kicked one, and not
// when a recheck was asked for since the last listing.
func (s *PortScanner) mayReuseListing(kicked bool) bool {
	return !s.relist.Swap(false) && kicked
}

// Scan finds each live agent's ports; changed: they differ from the last scan.
func (s *PortScanner) Scan(ctx context.Context, src PortSources, logf func(string, ...any), kicked bool) (changed bool) {
	panes := map[string]bool{}
	for _, id := range src.LivePaneIDs() {
		panes[id] = true
	}
	failed := func(err error) bool {
		if e := err.Error(); e != s.scanErr {
			logf("ports: %v (logged again only if it changes)", err)
			s.scanErr = e
		}
		return false
	}
	var procs map[int]portscan.Proc
	if len(panes) > 0 {
		now := time.Now()
		if kicked && runtime.GOOS == "linux" && s.procs != nil && now.Sub(s.procsAt) < time.Second {
			procs = s.procs
		} else {
			var err error
			if procs, err = portscan.ListProcs(ctx, src.ProcessArgv); err != nil {
				return failed(err)
			}
			s.procs, s.procsAt = procs, now
		}
	}
	roots := map[string][]int{}
	kept := map[string]portscan.PaneRoots{}
	for pane := range panes {
		if r, ok := s.roots[pane].Reuse(procs); ok {
			roots[pane], kept[pane] = r.PIDs(), r
			continue
		}
		pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		pids, err := src.PaneProcesses(pctx, pane)
		cancel()
		if err != nil || len(pids) == 0 {
			continue
		}
		roots[pane] = pids
		// Kept only for the agent itself: a shell first (claude not started yet) stays while claude starts under it.
		if lead, ok := procs[pids[0]]; ok && !src.IsShellCommand(lead.Cmd()) {
			kept[pane] = portscan.NewPaneRoots(pids, procs)
		}
	}
	s.roots = kept
	var found map[string][]portscan.Listener
	if len(roots) > 0 {
		var err error
		lsof := func(ctx context.Context, pids []int) ([]portscan.Listener, error) {
			reuse := s.mayReuseListing(kicked)
			return s.lsof.listeners(pids, procs, reuse, time.Now(), func(pids []int) ([]portscan.Listener, error) {
				return portscan.DefaultOSListeners(ctx, pids)
			})
		}
		if found, err = portscan.ScanListeners(ctx, procs, roots, src.PanesForPID, lsof); err != nil {
			return failed(err)
		}
	}
	if s.scanErr != "" {
		logf("ports: scanning again")
		s.scanErr = ""
	}
	next := s.probePanes(ctx, found)
	s.mu.Lock()
	defer s.mu.Unlock()
	changed = portscan.PortsKey(next) != portscan.PortsKey(s.byPane)
	s.byPane = next
	return changed
}

// PanePorts is a pane's ports from the last scan.
func (s *PortScanner) PanePorts(pane string) []proto.Port {
	if pane == "" {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.byPane[pane]
}

// ListedPort is the listener the last scan found on port, if any (where to dial it).
func (s *PortScanner) ListedPort(port int) (proto.Port, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, ps := range s.byPane {
		for _, p := range ps {
			if p.Port == port {
				return p, true
			}
		}
	}
	return proto.Port{}, false
}

// listenerCache keeps the last socket listing where reading one runs a command (lsof on macOS, #21939).
type listenerCache struct {
	seen   map[int]portscan.Proc // the owned processes at the last scan
	fresh  time.Time             // when one of them last appeared (a pid not seen before, or seen as another process)
	listed time.Time             // when ls was read
	ls     []portscan.Listener   // the last listing
	ok     bool                  // ls is usable: there was one, and the last attempt did not fail
}

// listeners are pids' listeners: from list on a sweep (kicked false), after a new process, after a failed listing or
// once the last listing is portSweep old, else the last listing's for those of pids still there.
func (c *listenerCache) listeners(pids []int, procs map[int]portscan.Proc, kicked bool, now time.Time,
	list func(pids []int) ([]portscan.Listener, error)) ([]portscan.Listener, error) {
	seen := make(map[int]portscan.Proc, len(pids))
	for _, pid := range pids {
		p := procs[pid]
		if q, in := c.seen[pid]; !in || q != p {
			c.fresh = now
		}
		seen[pid] = p
	}
	c.seen = seen
	if kicked && c.ok && now.Sub(c.fresh) >= portscan.PortQuiet && now.Sub(c.listed) < portscan.PortSweep {
		var out []portscan.Listener
		for _, l := range c.ls {
			if _, in := seen[l.PID()]; in {
				out = append(out, l)
			}
		}
		return out, nil
	}
	ls, err := list(pids)
	c.ls, c.ok, c.listed = ls, err == nil, now
	return ls, err
}

type portProbe struct {
	localport.Result
	tries int
}

// probePanes is each pane's listeners that answer HTTP.
func (s *PortScanner) probePanes(ctx context.Context, found map[string][]portscan.Listener) map[string][]proto.Port {
	next := map[string][]proto.Port{}
	live := map[string]bool{}
	for pane, ls := range found {
		if ps := s.httpPorts(ctx, ls, live); len(ps) > 0 {
			next[pane] = ps
		}
	}
	s.mu.Lock()
	for key := range s.probes {
		if !live[key] {
			delete(s.probes, key)
		}
	}
	s.mu.Unlock()
	return next
}

// httpPorts keeps the listeners that answer HTTP, one per port, with their titles.
func (s *PortScanner) httpPorts(ctx context.Context, ls []portscan.Listener, live map[string]bool) []proto.Port {
	var out []proto.Port
	seen := map[int]bool{}
	for _, l := range ls {
		if seen[l.Port()] {
			continue
		}
		key := strconv.Itoa(l.PID()) + ":" + strconv.Itoa(l.Port())
		live[key] = true
		s.mu.Lock()
		if s.probes == nil {
			s.probes = map[string]portProbe{}
		}
		pr, ok := s.probes[key]
		s.mu.Unlock()
		if !ok || (pr.Pending() && pr.tries < 5) {
			got := portProbe{Result: localport.Probe(ctx, l.Port(), l.Addr())}
			got.tries = pr.tries + 1
			pr = got
			s.mu.Lock()
			s.probes[key] = pr
			s.mu.Unlock()
		}
		if !pr.HTTP() {
			continue
		}
		seen[l.Port()] = true
		out = append(out, proto.Port{Port: l.Port(), Addr: l.Addr(), PID: l.PID(), Process: l.Cmd(), Title: pr.Title()})
	}
	slices.SortFunc(out, func(a, b proto.Port) int { return a.Port - b.Port })
	return out
}
