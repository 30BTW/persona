package node

import (
	"log"
	"sync"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/proto"
)

// A resident node keeps headless conversations across a hub restart/reconnect (docs/operations/hub-restart.md "Chats
// not interrupted: hosting by the resident node"): the Node serving the connection changes (attach.go) but the assistant
// processes, turns, tasks and monitors go on, and the next Node takes them over so new output reaches the hub. Without
// a resident node (`node --stdio` serving the hub itself) the processes end with the connection: Serve returns only
// after reapAssistants stops and stops them (stopAndWait), else they would run beside the next node's processes (#4259).

// AssistantsBusy reports live turns, compactions and background work.
func AssistantsBusy() bool {
	var busy bool
	nodeassistant.EachLive(func(p *nodeassistant.Process) bool {
		turn, compacting, _, tasks := p.Activity()
		busy = p.Alive() && (turn || compacting || tasks > 0)
		return !busy
	})
	return busy
}

// keeperStopGrace is how long stopAndWait gives conversations to end on SIGTERM before it kills their process
// groups; keeperKillWait bounds the wait after that SIGKILL. Variables so tests can shorten them.
var (
	keeperStopGrace = 5 * time.Second
	keeperKillWait  = 2 * time.Second
)

// stopAll ends what is kept: the resident node itself is ending (stopAndWait).
//
// At a hot exit (ArmRunnerHandover) the runner-hosted conversations go to the next node process instead, through the
// handover state machine (handOffRunners), before the cache pool closes: closing a runner's cache would stop its runner.
func (k *assistantKeeper) stopAll() {
	k.mu.Lock()
	kept := k.sessions.Drain()
	warm, gp := k.cacheWarm, k.gp
	k.mu.Unlock()
	procs := make([]*nodeassistant.Process, 0, len(kept))
	for _, p := range kept {
		procs = append(procs, p)
	}
	procs = k.handOffRunners(procs)
	for _, p := range procs {
		stopForRestart(p)
	}
	if warm != nil {
		warm.Close()
	}
	if left := stopAndWait(procs); left > 0 {
		log.Printf("node: %d kept conversations still running after SIGKILL", left)
	}
	if armed, _, _ := runnerHandoverArmed(); !armed && gp != nil {
		gp.sp.Close()
	}
}

// stopAndWait stops procs within the keeper's bounds and returns how many still run after SIGKILL.
func stopAndWait(procs []*nodeassistant.Process) int {
	return nodeassistant.StopAndWait(procs, keeperStopGrace, keeperKillWait)
}

type assistantKeeper struct {
	cacheWarm *nodeassistant.WarmPool
	mu        sync.Mutex
	sessions  *nodeassistant.Residents                   // sole live-process authority, guarded by mu
	router    *resident.Router[nodeassistant.Connection] // shared owner, bound once per reconnect
	// recovery is the process-long cross-generation table shared with every Node generation (#33387, W5-5).
	recovery    *assistantrecovery.Registry[*assistantTurnRecovery]
	fallbacks   map[string]*assistantFallback // the conversations' holds on a fallback (assistant_fallback_hold.go)
	unavailable map[string]time.Time          // models a recovery found the gateway does not serve, by launcher

	policy   *execpolicy.Snapshot
	launches execpolicy.Launches

	// gp is the process's gate proxy: the conversations kept hold their addresses at it (Node.gates, gateproxy.go).
	gp *gateProxy
}

func newAssistantKeeper() *assistantKeeper {
	return &assistantKeeper{sessions: nodeassistant.NewResidents(), router: resident.NewRouter[nodeassistant.Connection](), recovery: assistantrecovery.NewRegistry[*assistantTurnRecovery]()}
}

// keeper returns the process-long compat view; a standalone/test Node has none (nil).
func (n *Node) keeper() *assistantKeeper { return n.keeperState }
func (n *Node) bindOwner(p *nodeassistant.Process) { // shared keeper router, or a private one standalone (#4259)
	if k := n.keeper(); k != nil {
		p.OnConnection(n, k.router) // first use binds n; adopt owns every later reconnect rebind
	} else {
		p.OnConnection(n, nil)
	}
}
func (k *assistantKeeper) registerSession(p *nodeassistant.Process) { // nil-keeper safe
	if k == nil {
		return
	}
	k.sessions.StoreLocked(&k.mu, p.ID(), p)
}
func (n *Node) publishSession(p *nodeassistant.Process) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	installed := n.installAdoptedLocked(p.ID(), p) // keyed view+owner bind for normal starts and W6-3a direct restores (F6)
	if installed {                                 // false: it exited while it started, and its exit has left the tables already
		n.keeper().registerSession(p)
	}
	return installed
}
func (k *assistantKeeper) keep(owner *Node, procs map[string]*nodeassistant.Process) (stop []*nodeassistant.Process) {
	k.mu.Lock()
	defer k.mu.Unlock()
	// handOverAssistants holds owner.mu: keep gate/CLI recognition but drop their allows; a failure in the keep-adopt gap still lands in the shared recovery registry.
	owner.policy.Invalidate()
	snapshot := owner.policy.Snapshot()
	k.policy = &snapshot
	k.launches.Merge(owner.policy.Launches())
	for id, p := range procs {
		if (p.StartedWith().Agent == "claude" || p.StartedWith().Agent == "codex" || p.StartedWith().Agent == traexAgent) && p.Attributable() && !p.Stopped() {
			k.sessions.Ensure(id, p)
		} else {
			k.sessions.DeleteIf(id, p)
			k.rememberPendingTaskStopLocked(p)
			keepLaunch(&k.launches, p)
			k.recovery.DeleteIf(id, func(r *assistantTurnRecovery) bool { return r.proc == p }, nil) // exact chain only; a same-id replacement's rebound row stays (#33387 P2)
			stop = append(stop, p)
		}
	}
	return stop
}

// keepFallbacks takes an ended connection's holds on a fallback and the models found unavailable for the next one: a hub restart must not move conversations back onto a model that refused or does not exist. Caller holds owner.mu (the order keep takes them in).
func (k *assistantKeeper) keepFallbacks(fallbacks map[string]*assistantFallback, unavailable map[string]time.Time) {
	if len(fallbacks) == 0 && len(unavailable) == 0 {
		return
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	if len(fallbacks) > 0 && k.fallbacks == nil {
		k.fallbacks = map[string]*assistantFallback{}
	}
	for id, f := range fallbacks {
		k.fallbacks[id] = f
	}
	if len(unavailable) > 0 && k.unavailable == nil {
		k.unavailable = map[string]time.Time{}
	}
	for key, until := range unavailable {
		k.unavailable[key] = until
	}
}

var assistantAdoptBeforeInstallGate func(*nodeassistant.Process) // test seam: process dies between the attributable check and install (#33387 W5-5b)

func (k *assistantKeeper) adopt(n *Node) []*nodeassistant.Process {
	k.mu.Lock()
	kept := k.sessions.Clone()
	fallbacks, unavailable := k.fallbacks, k.unavailable
	k.fallbacks, k.unavailable = nil, nil
	snapshot := k.policy
	k.policy = nil
	k.mu.Unlock()
	resident.BindIfCurrent[nodeassistant.Connection](k.router, n) // W6-3a: direct birth bound n once; reconnect (other n) rebinds (#34694)
	if snapshot != nil {
		n.policy.Handover(*snapshot)
	}
	if len(unavailable) > 0 {
		n.mu.Lock()
		if n.unavailable == nil {
			n.unavailable = map[string]time.Time{}
		}
		for key, until := range unavailable {
			n.unavailable[key] = until
		}
		n.mu.Unlock()
	}
	if len(fallbacks) > 0 {
		n.mu.Lock()
		if n.fallbacks == nil {
			n.fallbacks = map[string]*assistantFallback{}
		}
		for id, f := range fallbacks {
			n.fallbacks[id] = f
		}
		n.mu.Unlock()
	}
	reg := n.recoveryReg()
	var out []*nodeassistant.Process
	var resume []adoptedFailure
	for id, p := range kept {
		// Shared resident registry: adopt migrates chain fields only, never the dying Node's mutex (n->k->reg).
		n.mu.Lock()
		k.mu.Lock()
		if cur, ok := k.sessions.Get(id); !ok || cur != p || p.Stopped() || !p.Attributable() {
			if ok && cur == p {
				k.rememberPendingTaskStopLocked(p)
				keepLaunch(&n.policy, p)
				k.sessions.Delete(id)
				reg.DeleteIf(id, func(r *assistantTurnRecovery) bool { return r.proc == p }, nil)
			}
			n.processes.ForgetProc(id, p) // W6-3a: direct birth may hold this view entry
			k.mu.Unlock()
			n.mu.Unlock()
			continue
		}
		busy, _, _, _ := p.Activity()
		var r *assistantTurnRecovery
		var pending *assistantPendingFailure
		reg.Lock()
		table := reg.Table()
		r = table[id]
		if r != nil {
			pending = r.pending
			if r.finished || (!busy && pending == nil) { // completed between handover and adoption
				delete(table, id)
				r = nil
			} else { // pending stays until resumeAdoptedFailures; it still holds the turn
				r.running, r.done, r.proc = false, nil, p
			}
		}
		reg.Unlock()
		if assistantAdoptBeforeInstallGate != nil {
			assistantAdoptBeforeInstallGate(p)
		}
		p.TakenOver() // hot takeover from the previous Node generation (#41396)
		installed := n.installAdoptedLocked(id, p)
		if !installed {
			k.rememberPendingTaskStopLocked(p)
			keepLaunch(&n.policy, p)
			k.sessions.Delete(id) // a dead process leaves the authority; a replacement's entry is untouched by identity
			if r != nil {
				reg.DeleteIf(id, func(v *assistantTurnRecovery) bool { return v == r }, nil)
			} // exact chain only, not a replacement
		}
		k.mu.Unlock()
		n.mu.Unlock()
		if !installed { // the dead process is absent from n's tables; its row was dropped above, so the exit path has nothing to finish
			continue
		}
		out = append(out, p)
		if pending != nil && r != nil {
			resume = append(resume, adoptedFailure{p, r, pending})
		}
	}
	n.mu.Lock()
	k.mu.Lock()
	// Last, so a process that exited while this ran (forget) is in it too; the keeper's own-connection launches go first over what the new Node read from the record.
	n.policy.Adopt(&k.launches)
	k.mu.Unlock()
	n.adoptedFailures = append(n.adoptedFailures, resume...)
	n.mu.Unlock()
	return out
}

// installAdoptedLocked registers p in n's derived view unless it exited meanwhile (false; n.mu held), linking its owner; the reaped-after-link check excludes an exit so a dead proc never stays in the directory index.
func (n *Node) installAdoptedLocked(id string, p *nodeassistant.Process) bool {
	n.bindOwner(p)
	if p.Stopped() || !p.Attributable() { // recheck the claim-to-install stop gap; drop a direct-birth entry already in view
		n.processes.ForgetProc(id, p)
		return false
	}
	var key string
	if p.Codex() != nil {
		key = p.Codex().StartedWith().Key
	}
	n.processes.Register(id, key, p)
	return true
}

// adoptedFailure is a failed turn a handover carried, with its recovery and the result to resume it from.
type adoptedFailure struct {
	p       *nodeassistant.Process
	r       *assistantTurnRecovery
	failure *assistantPendingFailure
}

// resumeAdoptedFailures continues the failures adopt carried once session state has loaded (startState): an earlier send
// would read empty state and write it back (#3495). Without state, or when a failure cannot continue, publish it final.
func (n *Node) resumeAdoptedFailures(loaded bool) {
	n.mu.Lock()
	resume := n.adoptedFailures
	n.adoptedFailures = nil
	n.mu.Unlock()
	for _, item := range resume {
		n.mu.Lock()
		if n.recoveryReg().Lookup(item.p.ID()) == item.r {
			item.r.pending = nil // going on from it now
		}
		n.mu.Unlock()
		if !loaded || !n.recoverAssistantResultFor(item.p, item.r, true, item.failure.text, item.failure.kinds...) {
			n.finishAssistantRecovery(item.p, item.r)
		}
	}
}

func (k *assistantKeeper) forget(p *nodeassistant.Process, keepRecovery bool) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.sessions.Has(p.ID(), p) {
		k.rememberPendingTaskStopLocked(p)
		keepLaunch(&k.launches, p)
		k.sessions.Delete(p.ID())
		k.recovery.DeleteIf(p.ID(), func(r *assistantTurnRecovery) bool { return !keepRecovery && r.proc == p }, nil) // terminal retire clears only this proc's chain; a restart replacement keeps it for the successor rebind (#33387 P1)
	}
}

func (k *assistantKeeper) rememberPendingTaskStopLocked(p *nodeassistant.Process) {
	if p.StoppingTasks() {
		k.sessions.RememberStop(p)
	}
}

// ownerOf is the Node p is on, n before it has one.
func ownerOf(p *nodeassistant.Process, n *Node) *Node {
	if o, _ := p.Connection().(*Node); o != nil {
		return o
	}
	return n
}

// AssistantLog is where a process on n says what went wrong.
func (n *Node) AssistantLog(format string, args ...any) { n.logger.Printf(format, args...) }

// resumeAssistants: the new-connection Node took kept conversations over. Their state goes to the hub (nothing told
// was lost; this Node starts from the hub's), and in-flight text is sent again so a reconnecting app sees the answer continue.
func (n *Node) resumeAssistants(adopted []*nodeassistant.Process) {
	n.persistAdoptedTasks(adopted)
	for _, p := range adopted {
		n.deltaMu.Lock()
		if text := p.UnfinishedText(); text != "" {
			n.notifyLive(p, text)
		}
		n.deltaMu.Unlock()
		if p.Codex() != nil {
			scheduleTaskSync(p, false)
		}
	}
	if len(adopted) > 0 {
		n.logger.Printf("took over %d running conversations from the last hub connection", len(adopted))
		n.notifySessions()
	}
}

// persistAdoptedTasks writes what each process learned before n had its record: in the handover, or before n's state loaded.
func (n *Node) persistAdoptedTasks(adopted []*nodeassistant.Process) {
	for _, p := range adopted {
		n.commitAssistantTasks(p, adoptedTasks{n: n})
	}
}

// takeStoppedTasks empties the ledger of conversations stopped while no record of theirs was at hand, leaving out one
// another process has now. Nothing is taken once n handed its conversations over: the next connection reads it.
func (n *Node) takeStoppedTasks() (stopped []assistantLaunch) {
	k := n.keeper()
	if k == nil {
		return nil
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.assistantState.recoveryClosed {
		return nil
	}
	k.mu.Lock()
	defer k.mu.Unlock()
	for id, p := range k.sessions.TakeStopped() {
		if now := n.processes.Session(id); now == nil || now == p {
			stopped = append(stopped, launchOf(p, id))
		}
	}
	return stopped
}

// handOverAssistants leaves this Node's conversations to the next connection (Serve's end, before the next one
// starts: attach.go waits for it) and stops what cannot be kept.
func (n *Node) handOverAssistants() {
	n.execution().Held().Wait() // the next connection would find the one being sent in the state still
	n.mu.Lock()
	n.assistantState.recoveryClosed = true
	// The table was published empty at AttachWithTransport before handoff, so gap failures write this same table (#33387).
	snapshot := n.recoveryReg().Clone()
	recovering := make([]string, 0, len(snapshot))
	for id := range snapshot {
		recovering = append(recovering, id)
	}
	n.mu.Unlock()
	for _, id := range recovering {
		for {
			n.mu.Lock()
			reg := n.recoveryReg()
			r := reg.Lookup(id)
			var done chan struct{}
			if r != nil {
				done = turnRecoveryDone(reg, r)
			}
			n.mu.Unlock()
			if r == nil || done == nil {
				break
			}
			<-done // the active send has delivered or the chain has published its final state; no old sender remains
		}
		// Also serialize with any ordinary in-flight send before the process changes owner.
		unlock := n.execution().Writes().Take(id)
		unlock()
	}
	n.mu.Lock()
	stop := n.keeper().keep(n, n.processes.Drain())
	n.keeper().keepFallbacks(n.fallbacks, n.unavailable)
	n.fallbacks, n.unavailable = nil, nil

	n.mu.Unlock()
	for _, p := range stop {
		p.Stop()
	}
}

func (n *Node) replayAssistantRestarts() {
	nodeassistant.ReplayRestarts(n.dir, func(id string, match func(time.Time, *proto.StopCause, *int64) bool) {
		n.state.update(id, func(st *sessionState) bool {
			return match(st.StartedAt, &st.StopCause, &st.StopCauseAt)
		})
	}, n.logf)
}
