package devices

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/devicewire"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A machine's connection to its node, over one of its paths at a time (paths.go): the run loop picks the best
// path that can be tried, connects (establish: the node answers node.info), serves the connection until it ends
// (serve), and starts over. While a connection is up, a path that stays clearly better for mesh.path_switch_seconds is
// connected next to it; once its node answers, it takes over and the old one is let go — the apps see no offline in
// between.

var errSwitched = errors.New("moved to a better path")

// nodeConn is one connection to the node, its node.info answered.
type nodeConn struct {
	routeMu      sync.RWMutex // path, via, generation and per-route start move together (resume.go)
	path         *nodePath
	via          string // the transport it took: local | ssh | tailcat | link | service | hub
	routeRev     uint64
	routeStarted time.Time
	switching    bool                     // a planned path switch won; a late resume cannot move the route back
	pipeNow      atomic.Pointer[nodePipe] // the transport in use, which a resume replaces (resume.go)
	ctx          context.Context
	peer         *rpc.Peer
	info         proto.NodeInfo
	served       chan error
	cancel       context.CancelFunc
	restarting   atomic.Bool // the resident announced exec before ending this connection
	// trigger is why this connection was made, for its "connected" line: the first, a reconnect (after how long and
	// why the last one ended) or a planned switch of path.
	trigger string
}

func (c *nodeConn) close() {
	c.peer.Close(errors.New("closed"))
	c.cancel()
	c.pipe().close()
}

// pipe is the transport in use.
func (c *nodeConn) pipe() *nodePipe { return c.pipeNow.Load() }

// route is the path and transport in use: a resume can move both while the connection stays alive.
func (c *nodeConn) route() (*nodePath, string) {
	p, via, _, _ := c.routeState()
	return p, via
}

// routeState is one route generation and when it started. A callback that began on another generation must not act on
// this one: unlike a full reconnect, a resume keeps both the peer and its context alive.
func (c *nodeConn) routeState() (*nodePath, string, uint64, time.Time) {
	c.routeMu.RLock()
	defer c.routeMu.RUnlock()
	return c.path, c.via, c.routeRev, c.routeStarted
}

// claimRouteExit lets a planned path switch close c only if its route has not moved since the switch or probe began.
func (c *nodeConn) claimRouteExit(rev uint64) bool {
	c.routeMu.Lock()
	defer c.routeMu.Unlock()
	if c.switching || c.routeRev != rev || c.ctx.Err() != nil || c.peer.Err() != nil {
		return false
	}
	c.switching = true
	return true
}

// run keeps the machine connected through its best path until ctx ends.
func (m *Machine) run(ctx context.Context) {
	var conn *nodeConn
	var dropped lastDrop // how the last connection ended, for the next one's "connected" line
	for ctx.Err() == nil {
		if conn == nil {
			if why := m.d.parkReason(m); why != "" {
				if why == "removed" {
					return
				}
				m.park(why)
				m.waitChange(ctx, 0)
				continue
			}
			if d := m.d.meshSettling(); d > 0 {
				// Just started with peers: the group may have another center by now (a larger term); a member must not
				// grab its computers before it hears so.
				m.park("等组里的其他 hub 连上")
				m.waitChange(ctx, d)
				continue
			}
			m.unpark()
			p, wait := m.d.choosePath(m)
			if p == nil {
				m.noPath()
				m.waitChange(ctx, wait)
				continue
			}
			c, err := m.establish(ctx, p)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				m.d.pathEnded(p, false, err, 0, false)
				m.markOffline(err)
				continue
			}
			conn = c
			conn.trigger = dropped.trigger(time.Now())
		}
		start := time.Now()
		err := m.serve(ctx, conn)
		next := m.takeNext()
		planned := next != nil
		lasted := time.Since(start)
		connPath, connVia, _, routeStarted := conn.routeState()
		routeLasted := lasted
		if !routeStarted.IsZero() {
			routeLasted = time.Since(routeStarted)
		}
		m.d.logf("[%s] connection ended: via=%s lasted=%s planned=%t restarting=%t reason=%q %s%s", m.cfg.ID, connVia,
			lasted.Round(time.Second), planned, conn.restarting.Load(), dropReason(err), conn.peer.LaneStats(), m.resumeCounts())
		if errors.Is(err, rpc.ErrFrame) {
			m.noteFrameFailure(err)
		}
		m.d.pathEnded(connPath, true, err, routeLasted, planned || conn.restarting.Load())
		conn.close()
		m.eventRetire.Lock()
		m.detach(err, planned)
		m.eventRetire.Unlock()
		dropped = lastDrop{at: time.Now(), reason: dropReason(err), via: connVia}
		if next != nil {
			next.trigger = fmt.Sprintf("switch from %s", connVia)
		}
		conn = next
	}
	if conn != nil {
		conn.close()
	}
	if next := m.takeNext(); next != nil { // closing waits for its process (open): not under m.mu
		next.close()
	}
}

// wake makes the run loop look again (its paths changed, a link came, the hub's role changed).
func (m *Machine) wake() {
	select {
	case m.kick <- struct{}{}:
	default:
	}
}

// waitChange waits for a reason to look again: a kick, a change of the machines or their paths, or (wait > 0) that
// long; at most a minute.
func (m *Machine) waitChange(ctx context.Context, wait time.Duration) {
	if wait <= 0 || wait > time.Minute {
		wait = time.Minute
	}
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-m.kick:
	case <-m.d.fleetChanged():
	case <-m.d.meshWait():
	case <-t.C:
	}
}

// park: this machine is not connected from here now (why), and says so.
func (m *Machine) park(why string) {
	m.firstTried() // not connected from here: nothing to wait for
	m.mu.Lock()
	changed := m.parked != why
	m.parked = why
	if changed {
		m.err = why
	}
	m.mu.Unlock()
	if changed {
		m.d.changed()
	}
}

func (m *Machine) unpark() {
	m.mu.Lock()
	was := m.parked != ""
	m.parked = ""
	if was {
		m.err = ""
	}
	m.mu.Unlock()
}

// noPath: no path can be tried now; the machine shows why the last one failed (or what it waits for).
func (m *Machine) noPath() {
	m.firstTried()
	why := ""
	for _, p := range m.d.pathsOf(m) {
		if st := m.d.pathState(p); st.err != "" {
			why = st.err
			break
		}
	}
	if why == "" {
		return
	}
	m.mu.Lock()
	changed := !m.online && m.err != why
	if changed {
		m.err, m.dialErrAt = why, time.Now()
	}
	m.mu.Unlock()
	if changed {
		m.d.changed()
	}
}

// establish connects through p: each of its transports in turn (ssh, then tailcat), until the node answers node.info.
func (m *Machine) establish(ctx context.Context, p *nodePath) (*nodeConn, error) {
	vias := []string{viaHub}
	if p.src != nil {
		vias = p.src.transports()
	}
	var failed []string
	for _, via := range vias {
		c, err := m.establishVia(ctx, p, via)
		if err == nil {
			return c, nil
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		failed = append(failed, via+"："+err.Error())
		if via == "ssh" && p.src.cfg.TailcatAddr != "" {
			p.src.noteDirectFailed()
		}
	}
	if len(failed) == 1 {
		_, msg, _ := strings.Cut(failed[0], "：")
		return nil, errors.New(msg)
	}
	return nil, errors.New(strings.Join(failed, "；"))
}

func (m *Machine) establishVia(ctx context.Context, p *nodePath, via string) (*nodeConn, error) {
	deadline := time.Now().Add(40 * time.Second)
	for {
		c, err := m.establishViaOnce(ctx, p, via, time.Until(deadline))
		if err == nil || !handshakeInterrupted(err) {
			return c, err
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if time.Until(deadline) <= 0 {
			return nil, context.DeadlineExceeded
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(min(100*time.Millisecond, time.Until(deadline))):
		}
	}
}

// Repeating this pre-operation handshake is safe: only engine selection and node.info have been sent.
func (m *Machine) establishViaOnce(ctx context.Context, p *nodePath, via string, wait time.Duration) (*nodeConn, error) {
	cctx, cancel := context.WithCancel(ctx)
	l, err := m.openPipe(cctx, p, via)
	if err != nil {
		cancel()
		return nil, err
	}
	peer := rpc.New("h", l.w)
	peer.ReadLimit = nodeproto.RPCReadLimit
	// Lanes are asked for below, once node.info says the node has them; until then (and with an older node for good)
	// the connection is JSON lines.
	peer.EnableLanes(nodeproto.ControlLane, nodeproto.BulkLane)
	// Stop these operations on the node when the manager stops waiting (an older node ignores it).
	peer.Cancels = map[string]bool{
		proto.MethodModelHTTP:    true,
		proto.MethodModelRun:     true,
		proto.MethodRoutineCheck: true,
		"file.copy":              true,
		"file.zip":               true,
		nodeproto.StopIfIdle:     true,
		"usage.windows.refresh":  true,
	}
	for _, rm := range devicewire.ReadCallMethods() {
		peer.Cancels[rm] = true
	}
	// Every event goes on to the hub, the forwarded ports' bytes among them (the hub is their end, ports.go there).
	c := &nodeConn{path: p, via: via, ctx: cctx, peer: peer, served: make(chan error, 1), cancel: cancel}
	c.pipeNow.Store(l)
	peer.OnClose = func(err error, inflight []string) {
		_, currentVia := c.route()
		m.logCutOff(currentVia, err, inflight)
	}
	peer.OnLost = func(err error) { m.resumeConn(c, err) } // a node that keeps it: resume.go
	peer.OnRequest = func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		if method == assistantwire.NodeMCPTools {
			m.mu.Lock()
			connected := m.peer == peer
			m.mu.Unlock()
			if !connected {
				ctx = assistantwire.WithConnectingDiscovery(ctx)
			}
		}
		if method == "state.load" {
			var barrier struct {
				RestartBarrier *bool `json:"restart_barrier"`
			}
			if json.Unmarshal(params, &barrier) == nil && barrier.RestartBarrier != nil {
				if !*barrier.RestartBarrier {
					c.restarting.Store(false)
				}
				return m.residentRestartBarrier(ctx, peer, *barrier.RestartBarrier)
			}
		}
		return m.onRequest(ctx, method, params)
	}
	peer.OnEvent = func(event string, params json.RawMessage) {
		if event == nodeproto.EventRestarting {
			c.restarting.Store(true)
			m.mu.Lock()
			if m.peer == peer {
				m.reloadUntil = time.Now().Add(m.reconnectGrace)
				peer.SuspendCalls()
				m.nodeUpdateHandoverLocked(params)
			}
			m.mu.Unlock()
			return
		}
		m.dispatchPeerEvent(peer, event, params)
	}
	// The node's answer to rpc.lanes can come after the wait for it ran out: the switch happens then, said here.
	var lanesLate atomic.Int32 // 1: the wait ran out; 2: said
	peer.OnLanes = func() {
		if lanesLate.CompareAndSwap(1, 2) {
			m.d.logf("[%s] lanes over %s: on after all (the node's answer came after the wait)", m.cfg.ID, via)
		}
	}
	go func() { c.served <- peer.Serve(cctx, l.r) }()

	ictx, icancel := context.WithTimeout(cctx, wait)
	// The engine first. An explicit reload refusal or closed handshake is retried; old nodes keep their fallback.
	err = m.useEngine(ictx, peer)
	if !handshakeInterrupted(err) {
		// What the last manager never read of the node's events comes first, before the node's answer (replay.go).
		replay := m.d.takeReplay(ictx, m.cfg.ID)
		c.info, err = buswire.Call(ictx, peer, devicewire.NodeInfoMethod, nodeproto.NodeInfoQuery{
			ManagerFeatures:  []string{nodeproto.SourcePermissions, nodeproto.ToolVisibility, nodeproto.NetTunnel, nodeproto.SessionRouteLeases, nodeproto.SessionRouteFencing, nodeproto.SessionListPatch},
			RouteEpochPrefix: m.d.routeEpochs.prefixID(),
			Replay:           replay,
		})
		if err != nil {
			m.d.putBackReplay(m.cfg.ID, replay) // the node may never have seen it: the next connection asks again
		}
	}
	if off := m.lanesOff(); err == nil && nodeHas(c.info, nodeproto.NodeLanes) && !off.IsZero() {
		m.d.logf("[%s] lanes over %s: not asked until %s (frames broke this computer's connections)", m.cfg.ID, via, off.Format(time.TimeOnly))
	} else if err == nil && nodeHas(c.info, nodeproto.NodeLanes) {
		if nodeHas(c.info, nodeproto.NodeResume) { // asked for with lanes (resume.go)
			peer.EnableResume(resumeWindow)
		}
		// Before anything else goes out, so nothing large is on its way while the two sides switch, and within a wait of
		// its own: the handshake is done. A refusal leaves lines, the connection working as with an older node; an
		// answer later than the wait still switches both sides when it comes (OnLanes above says so).
		lctx, lcancel := context.WithTimeout(ictx, lanesWait)
		if lerr := peer.UpgradeLanes(lctx); lerr != nil {
			if lctx.Err() != nil {
				lanesLate.Store(1)
				m.d.logf("[%s] lanes over %s: %v (lines unless the node's answer still comes)", m.cfg.ID, via, lerr)
				if peer.Framed() && lanesLate.CompareAndSwap(1, 2) {
					m.d.logf("[%s] lanes over %s: on after all (the node's answer came after the wait)", m.cfg.ID, via)
				}
			} else {
				m.d.logf("[%s] lanes over %s: %v (staying with lines)", m.cfg.ID, via, lerr)
			}
		}
		lcancel()
	}
	icancel()
	if err != nil {
		c.close()
		if via == "tailcat" {
			p.src.tailcatReset()
		}
		if msg := l.lastErr(); msg != "" {
			if restartingError(err) {
				return nil, fmt.Errorf("%s: %w", msg, err)
			}
			return nil, errors.New(msg) // SSH/authentication/startup diagnostics are real failures, not an exec handshake
		}
		return nil, err
	}
	return c, nil
}

// serve makes c the machine's connection and serves it until it ends (or a better path took over: m.next).
func (m *Machine) serve(ctx context.Context, c *nodeConn) error {
	c.routeMu.Lock()
	if c.routeStarted.IsZero() {
		c.routeStarted = time.Now()
	}
	p, via, rev := c.path, c.via, c.routeRev
	m.d.pathConnected(p)
	m.loadRoutePins(ctx)
	launchersReady := make(chan struct{})
	listed := make(chan struct{})
	m.mu.Lock()
	m.peer, m.info, m.online, m.err, m.lastSeen = c.peer, c.info, true, "", time.Now().UTC()
	m.launchersReady = launchersReady
	m.sessionsListed = false
	m.sessionsReady = listed
	m.reloadUntil = time.Time{}
	m.connectedAt = m.lastSeen
	m.forgetOpenedLocked()     // a new connection has nothing of the hub's open yet
	m.forgetNetExposedLocked() // a new connection has not reported its exposed tunnel ports yet
	m.herdrAsked = time.Time{} // node.info just said; this node may answer herdr.server.status where the last did not
	m.endWarmLocked()
	m.via, m.path = via, ""
	m.active, m.transport, m.uid = p, via, c.info.MachineUID
	m.routeRev = rev
	if via == "ssh" && p.src == m {
		m.directFailed = time.Time{}
	}
	rewatch := map[string]int{}
	updates := false // a queued update and a build check follow a list, or an incompatible node's update-only connection
	for id := range m.watched {
		rewatch[id] = m.lastSeq[id]
	}
	for id := range m.followed { // the manager's own follows (Follow)
		rewatch[id] = m.lastSeq[id]
	}
	for id := range m.unsettled { // a new connection watches nothing yet: an unwatch it did not take is moot
		if !m.followed[id] {
			delete(m.unsettled, id)
		}
	}
	connectedAt := m.connectedAt
	m.mu.Unlock()
	c.routeMu.Unlock()
	if via == "ssh" && p.src != nil && p.src != m {
		p.src.mu.Lock()
		p.src.directFailed = time.Time{}
		p.src.mu.Unlock()
	}
	info := c.info
	m.d.onSystem(m.cfg.ID, info.System) // what it is, for when it is offline (metrics.go)
	where := via
	if via == viaHub {
		where = "hub " + m.d.hubNameOf(p.hub)
	}
	trigger := c.trigger
	if trigger == "" {
		trigger = "first"
	}
	m.d.logf("[%s] connected over %s: %s %s/%s herdr %s claude %s (trigger: %s) lanes=%s%s", m.cfg.ID, where, info.Hostname, info.OS, info.Arch, info.HerdrVersion, info.ClaudeVersion, trigger, onOff(c.peer.Framed()), resumeOn(c.peer))
	m.tellLinks(true, "")
	compat := compatOf(info)
	if compat.Incompatible != "" {
		m.d.logf("[%s] node %s speaks node protocol %d (min manager %d, missing %v): this manager speaks %d (min node %d), %s: update it",
			m.cfg.ID, info.Version, info.Protocol, info.ProtocolMin, compat.Missing, nodeproto.Version, nodeproto.MinVersion, compat.Incompatible)
	} else if v := m.d.nodeTarget(info); buildDiffers(v, info.Version) {
		// The hub's own resident is not redeployed over RPC. On Linux and macOS the
		// slot asks again for an idle restart while that executable is still the previous one.
		if m.cfg.Kind == "local" && (runtime.GOOS == "linux" || runtime.GOOS == "darwin") {
			m.d.logf("[%s] node %s is not build %s (node protocol %d): the resident node has not switched; the hub retries the idle restart while this executable is still running", m.cfg.ID, info.Version, v, info.Protocol)
		} else {
			m.d.logf("[%s] node %s is not build %s (node protocol %d): an update is offered", m.cfg.ID, info.Version, v, info.Protocol)
		}
	}
	// The hub has it connected before it is asked to hand the node what is the hub's (devices.connected).
	m.d.reportNow()
	m.d.learnUID(p, info.MachineUID) // the paths reaching the same computer become one machine (paths_group.go)
	sctx, scancel := context.WithCancel(ctx)
	defer scancel()
	if via == "tailcat" && p.src == m {
		go m.watchTailcat(sctx, c)
	}
	if c.pipe().activity != nil {
		// Once ctx ends (the hub stopping, the entry removed) watchTailcat is gone: this is what fails a write still
		// stuck on a dead connection, so run returns and the manager's wait for its workers ends.
		defer context.AfterFunc(ctx, func() {
			if a := c.pipe().activity; a != nil {
				_ = a.Close()
			}
		})()
	}

	// A node this manager cannot drive stays connected, so it shows and can be updated (machine.call refuses the
	// rest), but is neither configured nor listed nor watched: what it would answer is not known.
	if compat.Incompatible == "" {
		// The hub's part (Codex, managed launchers, its sends; it starts the plugins' work on the computer) with it.
		configuredOK := m.configureConnectedNode(ctx, c.peer, connectedAt, true)
		close(launchersReady)
		if nodeHas(info, nodeproto.NetTunnel) {
			m.fetchNetExposed(sctx, c.peer)
		}
		snapshot := &sessionSnapshot{peer: c.peer, revision: m.sessionsRevision()}
		lctx, lcancel := context.WithTimeout(ctx, initialListWait)
		list, err := buswire.Call(lctx, c.peer, devicewire.SessionsListMethod, buswire.None{})
		lcancel()
		listedOK := false
		if err == nil {
			m.acceptSessionsList(snapshot, list.Sessions, true)
			listedOK = true
			updates = true
		} else if ctx.Err() == nil {
			m.d.logf("[%s] initial sessions.list failed (will retry): %v", m.cfg.ID, err)
		}
		if !configuredOK || !listedOK {
			go m.retryInitialSessionGate(sctx, c.peer, info, connectedAt, configuredOK, listedOK)
		}
	} else {
		close(launchersReady)
		rewatch = nil
		updates = true // node.update.* stays available so this node can become compatible again
	}
	close(listed)
	m.firstTried() // configured and listed: the calls that waited for it go now
	if updates {
		// A queued update goes on, and a node back on another build is given the one it should run (deploy_rpc.go,
		// deploy.go). Which build that is may take the release site (packages.go): looked up off this path, so the
		// calls that waited for the machine and its live sessions never wait on it.
		go func() {
			m.nodeUpdateConnected(ctx, c.peer, info)
			m.updateOnConnect(ctx)
		}()
	}
	if f := m.d.opts.OnConnected; f != nil && compat.Incompatible == "" {
		go f(m.cfg.ID)
	}
	var refused []string
	for id, since := range rewatch {
		if _, err := buswire.Call(ctx, c.peer, devicewire.SessionWatchMethod, devicewire.SessionWatchParams{SessionID: wireids.SessionID(id), SinceSeq: since}); err == nil {
			m.mu.Lock()
			if m.followed[id] {
				delete(m.unsettled, id) // a Follow that failed is taken now
			}
			m.mu.Unlock()
		} else if ctx.Err() == nil {
			refused = append(refused, id)
		}
	}
	if len(refused) > 0 {
		m.d.logf("[%s] the new connection refused session.watch for %d session(s); asking again", m.cfg.ID, len(refused))
		go m.rewatchRefused(sctx, c.peer, refused, rewatchWait, rewatchTries)
	}
	go m.watchPaths(sctx, ctx, c)
	if info.ClaudeVersion == "" {
		go m.retryClaudeVersion(sctx, c.peer)
	}

	// The connection ends when the node's output does, or when the peer is closed (reconnect, a better path): then
	// an ssh process is still there and its output never ends — waiting only for it left the machine "online" with
	// every call failing until the hub restarted. Returning cancels the connection's context, which kills the process.
	var err error
	select {
	case err = <-c.served:
	case <-c.peer.Done():
		if err = c.peer.Err(); err == nil {
			err = errors.New("reconnect requested")
		}
	case <-ctx.Done():
		err = ctx.Err()
	}
	endPath, endVia, _, endStarted := c.routeState()
	if endVia == "ssh" && endPath.src != nil && time.Since(endStarted) > 10*time.Minute { // ssh held: going back to it worked
		endPath.src.mu.Lock()
		endPath.src.flaps, endPath.src.switchedBack = 0, time.Time{}
		endPath.src.mu.Unlock()
	}
	if errors.Is(err, io.EOF) {
		if msg := c.pipe().lastErr(); msg != "" {
			err = fmt.Errorf("node exited: %s", msg)
		} else {
			err = errors.New("node exited")
		}
	}
	return err
}

// rewatchRefused asks a new connection again, while it lasts, to watch the sessions whose watch it refused when it
// came (a node just started may not find a transcript yet). One left refused would keep an app's open chat without
// its items until the app subscribed again, while the hub takes the session as watched (#6372). A session neither the
// hub nor a Follow wants any more is let go; after rewatchTries the node is taken at its word, logged once.
func (m *Machine) rewatchRefused(ctx context.Context, peer *rpc.Peer, ids []string, wait time.Duration, tries int) {
	for try := 0; len(ids) > 0; try++ {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		var left []string
		for _, id := range ids {
			m.mu.Lock()
			want, since := m.watched[id] || m.followed[id], m.lastSeq[id]
			m.mu.Unlock()
			if !want {
				continue
			}
			if _, err := buswire.Call(ctx, peer, devicewire.SessionWatchMethod, devicewire.SessionWatchParams{SessionID: wireids.SessionID(id), SinceSeq: since}); err != nil {
				if ctx.Err() != nil {
					return
				}
				if try+1 >= tries {
					m.d.logf("[%s] session.watch %s on the new connection: %v (gave up)", m.cfg.ID, id, err)
					continue
				}
				left = append(left, id)
				continue
			}
			m.mu.Lock()
			if m.followed[id] {
				delete(m.unsettled, id)
			}
			m.mu.Unlock()
		}
		ids = left
		wait = min(wait*2, 30*time.Second)
	}
}

// rewatchWait is the first wait before a refused watch is asked again (it doubles, up to 30 s), rewatchTries how
// many times it is asked.
var (
	rewatchWait  = time.Second
	rewatchTries = 8

	// Bounds and backoff for the connection-opening node.configure + sessions.list handshake.
	// Keeping initialListRetryWait longer than synchronous BusUp/Relist tests avoids racing
	// explicit Relist checks while guaranteeing a stalled/failed connection recovers automatically.
	initialConfigureWait   = 30 * time.Second
	initialNodeCallWait    = 30 * time.Second
	initialListWait        = 45 * time.Second
	initialConfigRetryWait = 1 * time.Second
	initialListRetryWait   = 10 * time.Second
	initialGateMaxBackoff  = 30 * time.Second
)

// retryInitialSessionGate ensures every new compatible node connection eventually completes
// both a gate-opening node.configure (carrying machine_id) and an initial sessions.list on peer.
// Without this, a transient configure/list error right after manager restart could leave the
// node's sessionListingPending gate closed and the hub stuck on a pre-restart warm snapshot.
func (m *Machine) retryInitialSessionGate(ctx context.Context, peer *rpc.Peer, info proto.NodeInfo, connectedAt time.Time, configuredOK, listedOK bool) {
	wait := initialListRetryWait
	if !configuredOK {
		wait = initialConfigRetryWait
	}
	updatesTriggered := listedOK
	for {
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-peer.Done():
			timer.Stop()
			return
		case <-timer.C:
		}

		m.mu.Lock()
		samePeer := m.peer == peer
		alreadyListed := m.sessionsListed
		m.mu.Unlock()
		if !samePeer {
			return
		}
		if alreadyListed {
			listedOK = true
		}
		if configuredOK && listedOK {
			return
		}

		if !configuredOK {
			if m.configureConnectedNode(ctx, peer, connectedAt, true) {
				configuredOK = true
				m.d.logf("[%s] retried node.configure succeeded on current connection", m.cfg.ID)
			}
		}

		if !listedOK {
			m.mu.Lock()
			samePeer = m.peer == peer
			alreadyListed = m.sessionsListed
			m.mu.Unlock()
			if !samePeer {
				return
			}
			if alreadyListed {
				listedOK = true
			} else {
				snapshot := &sessionSnapshot{peer: peer, revision: m.sessionsRevision()}
				lctx, lcancel := context.WithTimeout(ctx, initialListWait)
				list, err := buswire.Call(lctx, peer, devicewire.SessionsListMethod, buswire.None{})
				lcancel()
				if err == nil {
					m.acceptSessionsList(snapshot, list.Sessions, true)
					listedOK = true
					m.d.logf("[%s] retried initial sessions.list succeeded (%d session(s))", m.cfg.ID, len(list.Sessions))
					if !updatesTriggered {
						updatesTriggered = true
						go func() {
							m.nodeUpdateConnected(ctx, peer, info)
							m.updateOnConnect(ctx)
						}()
					}
				} else if ctx.Err() == nil && peer.Err() == nil {
					m.d.logf("[%s] retried initial sessions.list failed: %v", m.cfg.ID, err)
				}
			}
		}

		if configuredOK && listedOK {
			return
		}
		if !configuredOK {
			wait = min(wait*2, initialGateMaxBackoff)
		} else {
			wait = min(max(wait*2, initialListRetryWait), initialGateMaxBackoff)
		}
	}
}

// watchPaths, while c is the connection, leaves it for a clearly better path once that has stayed better long
// enough (connecting the new one first), and lets it go when its path now reaches another computer or this machine
// is to be parked. ctx is c's (it ends with c); runCtx the run loop's, which the new connection lives on: made on ctx,
// it was cancelled the moment c let go — its node's requests failed and an ssh or local node was killed.
func (m *Machine) watchPaths(ctx, runCtx context.Context, c *nodeConn) {
	since := map[string]time.Time{}
	t := time.NewTicker(pathCheckEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-m.d.fleetChanged():
		}
		if ctx.Err() != nil {
			return
		}
		p, _, rev, _ := c.routeState()
		if why := m.d.parkReason(m); why != "" || !m.hasPath(p) {
			if why == "" {
				why = "这条路通向的是另一台电脑"
			}
			c.peer.Close(errors.New(why))
			return
		}
		q := m.d.betterPath(m, p, since)
		if q == nil {
			continue
		}
		m.d.logf("[%s] trying a better path: %s instead of %s", m.cfg.ID, pathName(m.d, q), pathName(m.d, p))
		// Given up if c ends while connecting; once connected, the new connection outlives c.
		ectx, cancel := context.WithCancel(runCtx)
		stop := context.AfterFunc(ctx, cancel)
		next, err := m.establish(ectx, q)
		stop()
		if err != nil {
			cancel()
			if ctx.Err() != nil {
				return
			}
			m.d.pathEnded(q, false, err, 0, false)
			m.d.logf("[%s] the better path did not work: %v", m.cfg.ID, err)
			delete(since, q.key)
			continue
		}
		inner := next.cancel
		next.cancel = func() { inner(); cancel() } // ectx goes when the new connection does
		if !c.claimRouteExit(rev) {
			next.close()
			if ctx.Err() != nil {
				return
			}
			continue // a resume moved the route while this replacement was connecting
		}
		m.mu.Lock()
		if ctx.Err() != nil { // c ended meanwhile and run looked for m.next already (serve returns before takeNext)
			m.mu.Unlock()
			next.close()
			return
		}
		m.next = next
		m.mu.Unlock()
		c.peer.Close(errSwitched)
		return
	}
}

// lanesWait bounds the wait for the node's answer to rpc.lanes.
var lanesWait = 10 * time.Second

// A computer whose framed connections end on malformed frames (rpc.ErrFrame) lanesFailLimit times in lanesFailWithin
// is not asked for lanes for lanesOffFor: something between the two ends changes the bytes, and with lines that
// computer at least stays connected. Vars so tests change them.
var (
	lanesFailLimit  = 3
	lanesFailWithin = 10 * time.Minute
	lanesOffFor     = time.Hour
)

// noteFrameFailure counts a connection that ended on frames, and turns lanes off for the computer once there are
// lanesFailLimit of them close together.
func (m *Machine) noteFrameFailure(err error) {
	now := time.Now()
	m.mu.Lock()
	recent := m.frameFails[:0]
	for _, at := range m.frameFails {
		if now.Sub(at) < lanesFailWithin {
			recent = append(recent, at)
		}
	}
	m.frameFails = append(recent, now)
	off := len(m.frameFails) >= lanesFailLimit
	if off {
		m.lanesOffUntil, m.frameFails = now.Add(lanesOffFor), nil
	}
	m.mu.Unlock()
	if off {
		m.d.logf("[%s] %d connections in %s ended on malformed frames (last: %v): lanes off for %s", m.cfg.ID, lanesFailLimit,
			lanesFailWithin, oneLineErr(err), lanesOffFor)
	}
}

// lanesOff is until when lanes are not asked for; zero when they are.
func (m *Machine) lanesOff() time.Time {
	m.mu.Lock()
	defer m.mu.Unlock()
	if time.Now().Before(m.lanesOffUntil) {
		return m.lanesOffUntil
	}
	return time.Time{}
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

func pathName(d *Devices, p *nodePath) string {
	if p.via == viaHub {
		return "hub " + d.hubNameOf(p.hub)
	}
	return p.via + " (" + p.src.cfg.ID + ")"
}

func (m *Machine) hasPath(p *nodePath) bool {
	for _, q := range m.d.pathsOf(m) {
		if q.key == p.key {
			return true
		}
	}
	return false
}

func (m *Machine) takeNext() *nodeConn {
	m.mu.Lock()
	defer m.mu.Unlock()
	n := m.next
	m.next = nil
	return n
}

// detach lets the connection that ended go: its terminals and the questions waiting on it end (hooks with resumable
// ones come back through the next connection). Unless another connection takes over at once (planned), the machine is
// offline.
func (m *Machine) detach(err error, planned bool) {
	m.netOnDetach()
	if m.stopped() {
		// Its entry changed or went away: the machine taking its id (or none) speaks for that computer now. Reporting
		// this connection's end would be read as the replacement's, ending the questions waiting on it (#1949).
		m.mu.Lock()
		m.peer, m.active, m.transport = nil, nil, ""
		m.forgetNetExposedLocked()
		m.mu.Unlock()
		return
	}
	if m.d.stopping.Load() {
		// The manager is stopping for a restart: the next one shows the machine as it was while its node reconnects
		// (warm.go). Telling the apps it went offline, or ending its questions, would only be noise. The next one also
		// asks the node for the events this one never read (replay.go).
		m.mu.Lock()
		peer := m.peer
		m.peer, m.active, m.transport = nil, nil, ""
		m.forgetNetExposedLocked()
		m.mu.Unlock()
		m.d.noteReplay(m.cfg.ID, peer)
		return
	}
	// The hub ends what ran on the connection (terminals, the live text, its questions) when it sees it go.
	m.mu.Lock()
	m.peer = nil
	m.active, m.transport = nil, ""
	m.forgetNetExposedLocked()
	if !planned && m.online && m.reconnectGrace > 0 && m.cfg.Kind != kindLink {
		// A node the hub reaches itself that comes straight back (a resident node exec'ing a new binary, a relay
		// replaced) is not news: the machine shows as it was for reconnectGrace, then offline as below if it is still
		// gone (warm.go). A link going away is the computer leaving: offline at once (TestLinkMachineComesOnline…).
		m.online = false
		if err != nil {
			m.err = err.Error()
		}
		ch := make(chan struct{})
		m.warmUntil, m.warmed = time.Now().Add(m.reconnectGrace), ch
		m.mu.Unlock()
		m.d.logf("[%s] disconnected: %v (shown as online for %s while it reconnects)", m.cfg.ID, err, m.reconnectGrace)
		time.AfterFunc(m.reconnectGrace, func() { m.warmExpired(ch) })
		m.d.changed()
		if f := m.d.opts.Detached; f != nil {
			go f(m.cfg.ID)
		}
		return
	}
	if !planned {
		m.online = false
		m.via, m.path = "", ""
		if err != nil {
			m.err = err.Error()
		}
		m.clearRouteLeasesLocked()
		for i := range m.sessions {
			if m.sessions[i].Status != proto.StatusOffline {
				m.sessions[i].Status = proto.StatusUnknown
			}
		}
	}
	m.mu.Unlock()
	if planned {
		m.d.logf("[%s] %v", m.cfg.ID, errSwitched)
	} else {
		m.d.logf("[%s] offline: %v", m.cfg.ID, err)
		if err != nil {
			m.tellLinks(false, err.Error())
		}
	}
	m.d.changed()
	if f := m.d.opts.Detached; f != nil {
		go f(m.cfg.ID) // the questions waiting on it end, its sessions show unknown (the manager's fleet)
	}
}

// markOffline: a connection could not be made; the machine shows why.
func (m *Machine) markOffline(err error) {
	defer m.firstTried()
	if m.d.stopping.Load() {
		return // a connection that failed because the hub is stopping (detach)
	}
	m.mu.Lock()
	m.online = false
	if err != nil {
		m.err, m.dialErrAt = err.Error(), time.Now()
	}
	m.mu.Unlock()
	m.d.logf("[%s] offline: %v", m.cfg.ID, err)
	if err != nil {
		m.tellLinks(false, err.Error())
	}
	m.d.changed()
}

func (m *Machine) activePath() *nodePath {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.active
}

func (m *Machine) activePathKey() string {
	if p := m.activePath(); p != nil {
		return p.key
	}
	return ""
}

func (m *Machine) transportNow() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.transport
}

func (m *Machine) nodeUID() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.uid
}

// tellLinks says on the links of this computer's persona-links (its own entry's and those of entries with the same
// computer) whether the hub got through to the resident node.
func (m *Machine) tellLinks(online bool, err string) { m.tellLinksIf(online, err, nil) }

// tellLinksIf is tellLinks, each link taking the state only if still says it holds then (tellNode).
func (m *Machine) tellLinksIf(online bool, err string, still func() bool) {
	for _, p := range m.d.pathsOf(m) {
		if p.src != nil && p.src.cfg.Kind == kindLink {
			p.src.tellLink(online, err, still)
		}
	}
}

// nodeConnected: the manager is through to the resident node now (on peer, when not nil): a connection served, not
// one whose transport went and that waits to be resumed.
func (m *Machine) nodeConnected(peer *rpc.Peer) bool {
	m.mu.Lock()
	cur, online := m.peer, m.online
	m.mu.Unlock()
	return online && cur != nil && (peer == nil || cur == peer) && !cur.Lost()
}

// reachableHere: this hub can try its hub.json entry's way to the node now as far as it knows, and its last round
// trip there (ms, 0 unknown). A member says so in its record; the center uses it to choose.
func (m *Machine) reachableHere() (bool, int) {
	if m.dialNode != nil || m.nodeCmd != nil {
		return true, 0
	}
	switch m.cfg.Kind {
	case "local":
		return true, 0
	case kindLink:
		l := m.currentLink()
		if l == nil {
			return false, 0
		}
		return true, int(l.rtt.Load()) // the hub's heartbeat on it (devices.link_rtt); 0 before the first

	case kindService:
		return m.serviceReachable()
	}
	return true, 0 // ssh, tailcat: known only by trying
}

// unavailableWhy is what keeps the entry's way from being tried.
func (m *Machine) unavailableWhy() string {
	switch m.cfg.Kind {
	case kindLink:
		m.mu.Lock()
		l, down := m.link, m.linkDown
		m.mu.Unlock()
		if l != nil && l.ctx.Err() != nil { // going away: why
			if c := context.Cause(l.ctx); c != nil {
				return c.Error()
			}
		}
		if down != nil {
			return down.Error()
		}
		return "等这台电脑的 Persona Link 连上来"
	case kindService:
		return m.serviceWhy()
	}
	return ""
}

// claudeVersionRetry is how long the hub waits before asking a node again for its Claude version while node.info came
// back without one; the last wait repeats until the connection ends. Atomic: a test shortens it while another
// test's connection may still be waiting.
var claudeVersionRetry = func() *atomic.Pointer[[]time.Duration] {
	var p atomic.Pointer[[]time.Duration]
	waits := []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 30 * time.Minute, time.Hour}
	p.Store(&waits)
	return &p
}()

// retryClaudeVersion asks the node for node.info again until it reports a Claude version, then shows it (#542). The
// node finds the version by running `claude --version` in a login shell, which fails now and then on connecting (the
// machine just woke, a slow ~/.zshrc, Claude updating itself); asked only then, the machine showed no version until it
// reconnected. A machine without Claude is asked again every hour while it stays connected.
func (m *Machine) retryClaudeVersion(ctx context.Context, peer *rpc.Peer) {
	waits := *claudeVersionRetry.Load()
	for i := 0; ; i++ {
		select {
		case <-ctx.Done():
			return
		case <-time.After(waits[min(i, len(waits)-1)]):
		}
		cctx, cancel := context.WithTimeout(ctx, 40*time.Second)
		info, err := buswire.Call(cctx, peer, devicewire.NodeInfoMethod, nodeproto.NodeInfoQuery{})
		cancel()
		if err != nil || info.ClaudeVersion == "" {
			continue
		}
		m.mu.Lock()
		current := m.peer == peer
		if current {
			m.info.ClaudeVersion = info.ClaudeVersion
		}
		m.mu.Unlock()
		if current {
			m.d.logf("[%s] claude %s", m.cfg.ID, info.ClaudeVersion)
			m.d.changed()
		}
		return
	}
}

// lastDrop is how a machine's last connection ended; zero before its first.
type lastDrop struct {
	at     time.Time
	reason string
	via    string
}

// trigger says why a connection made at now was made: the first, or a reconnect after the last one ended.
func (d lastDrop) trigger(now time.Time) string {
	if d.at.IsZero() {
		return "first"
	}
	return fmt.Sprintf("reconnect after %s down; the %s connection ended: %s", now.Sub(d.at).Round(time.Second), d.via, d.reason)
}

// dropReason is why a connection ended, on one line.
func dropReason(err error) string {
	if err == nil {
		return "ended"
	}
	return oneLineErr(err)
}
