package assistant

import (
	"sync"
	"time"
	"weak"

	"github.com/nwverse/persona/server/internal/node/execpolicy"
	"github.com/nwverse/persona/server/internal/node/resident"
	"github.com/nwverse/persona/server/internal/proto"
)

// Resident is what the connections of a resident node hand on to each other: the conversations' processes, which run on
// between two of them, what the last connection knew of their models and write policy, and the conversations a Stop ended
// before a connection had their records. A node that serves one connection has none (nil), and its processes end with it.
//
// Its lock comes after the Node's and before the Recoveries'. A process is taken out of kept only once it ends or cannot
// go on, never for the change of the connection.
type Resident struct {
	mu       sync.Mutex
	kept     *resident.Sessions[*Process]
	stopped  map[string]*Process
	holds    Holds
	last     map[string]weak.Pointer[Process] // Owner.last, between two connections
	policy   *execpolicy.Snapshot
	launches execpolicy.Launches

	router     *resident.Router[Connection] // the connection there is now, for every process
	recoveries *Recoveries
	warm       *WarmPool
}

func NewResident(recoveries *Recoveries, warm *WarmPool) *Resident {
	return &Resident{kept: resident.NewSessions[*Process](), router: resident.NewRouter[Connection](), recoveries: recoveries, warm: warm}
}

// Seat is one connection's place at the Resident: the connection, its own tables and its write policy.
type Seat struct {
	at     *Resident
	on     Connection
	owner  *Owner
	policy *execpolicy.PolicyStore
}

func NewSeat(at *Resident, on Connection, owner *Owner, policy *execpolicy.PolicyStore) Seat {
	return Seat{at: at, on: on, owner: owner, policy: policy}
}

// Connects has p say what it does to this connection, or to the one the resident node has by now.
func (s Seat) Connects(p *Process) {
	if s.at == nil {
		p.OnConnection(s.on, nil)
		return
	}
	p.OnConnection(s.on, s.at.router)
}

// Publish has p found as its conversation's process, here and by the connections after this one. It does not when p ended
// meanwhile. On the connection first: an exit from then on looks for p here. The Node's mutex is held.
func (s Seat) Publish(p *Process) bool {
	s.Connects(p)
	if !s.owner.Install(p) {
		return false
	}
	s.Keep(p)
	return true
}

// Keep has the connections after this one find p, which this one has already.
func (s Seat) Keep(p *Process) {
	if s.at == nil {
		return
	}
	id, _ := ExitSnapshot(p)
	s.at.mu.Lock()
	defer s.at.mu.Unlock()
	s.at.kept.Set(id, p)
}

// Shows: text, which p wants shown as its conversation's live text ("" clears it), is p's to show. It is not while another
// process has the conversation, or had it after p; the last one of a conversation always clears what it showed. While the
// other one has shown nothing of its own yet, what is shown is still an earlier one's, and the clear of that goes out:
// nothing else would take a half-finished answer down.
func (s Seat) Shows(p *Process, text string) bool {
	id, _ := ExitSnapshot(p)
	holder := s.Holder(id)
	if holder == nil {
		return text == "" || !p.Outlived()
	}
	return holder == p || text == "" && !holder.HasShownText()
}

// Forget takes p from what the next connection finds: it ended, or another process takes its place (replaced), which goes
// on with the conversation's chain. p's conversation may be named at this moment.
func (s Seat) Forget(p *Process, replaced bool) {
	if s.at == nil || p == nil {
		return
	}
	id, _ := ExitSnapshot(p)
	s.at.mu.Lock()
	defer s.at.mu.Unlock()
	if !s.at.kept.Has(id, p) {
		return
	}
	s.at.leavesLocked(id, p, &s.at.launches)
	if !replaced {
		s.at.recoveries.DropOf(id, p)
	}
}

// leavesLocked: p is not conversation id's to go on with. launches keeps what it was started with, for its replacement.
func (r *Resident) leavesLocked(id string, p *Process, launches W122BoundaryLaunchKeeper) {
	if p.StoppingTasks() {
		r.stopLocked(id, p)
	}
	p.KeepLaunch(launches)
	r.kept.DeleteIf(id, p)
}

func (r *Resident) stopLocked(id string, p *Process) {
	if r.stopped == nil {
		r.stopped = map[string]*Process{}
	}
	r.stopped[id] = p
}

// Registered: p is its conversation's process, here or for the next connection. A warm spare and a retired one are not.
func (s Seat) Registered(p *Process) bool {
	id, _ := ExitSnapshot(p)
	return id != "" && s.Holder(id) == p
}

// Holder is the process that has conversation id now, nil for none. Once this connection handed its conversations over,
// it is the one the next connection has.
func (s Seat) Holder(id string) *Process {
	if p := s.owner.Session(id); p != nil || s.at == nil {
		return p
	}
	s.at.mu.Lock()
	defer s.at.mu.Unlock()
	p, _ := s.at.kept.Get(id)
	return p
}

// TakeStopped are the conversations a Stop ended before a connection had their records, each with the process it ended.
// One that another process has by now is left out. The Node's mutex is held.
func (s Seat) TakeStopped() map[string]*Process {
	if s.at == nil {
		return nil
	}
	s.at.mu.Lock()
	defer s.at.mu.Unlock()
	stopped := s.at.stopped
	s.at.stopped = nil
	for id, p := range stopped {
		if now := s.owner.Session(id); now != nil && now != p {
			delete(stopped, id)
		}
	}
	return stopped
}

// HandOver leaves this connection's conversations to the next one, and returns the processes that cannot go on for the
// caller to stop. What the policy allowed ends with the connection; what it is, and what each process was started with,
// goes on. The Node's mutex is held.
func (s Seat) HandOver() (stop []*Process) {
	s.at.mu.Lock()
	defer s.at.mu.Unlock()
	s.policy.Invalidate()
	snapshot := s.policy.Snapshot()
	s.at.policy = &snapshot
	s.at.launches.Merge(s.policy.Launches())
	for id, p := range s.owner.Drain() {
		if p.outlivesConnection() {
			s.at.kept.Ensure(id, p)
			continue
		}
		s.at.leavesLocked(id, p, &s.at.launches)
		s.at.recoveries.DropOf(id, p) // a replacement's chain stays
		stop = append(stop, p)
	}
	s.at.holds.Add(s.owner.LeaveHolds())
	if last := s.owner.passLast(nil); last != nil { // a connection hands over twice, the second time with nothing left
		s.at.last = last
	}
	return stop
}

func (p *Process) outlivesConnection() bool {
	switch p.start.Agent {
	case "claude", "codex", string(proto.DriverFamilyTraex):
		return p.Attributable() && !p.Stopped()
	}
	return false
}

// KeepLaunch has launches keep what p was started with, for the process that takes its place (nil p: nothing).
func (p *Process) KeepLaunch(launches W122BoundaryLaunchKeeper) {
	if p != nil {
		W122BoundaryKeepLaunch(launches, p.ID(), p.start.Agent, p.start.WritePolicy)
	}
}

// Carried is a failed turn that came with a process taken over.
type Carried struct {
	p       *Process
	chain   *Recovery
	failure *Failure
	in      *Recoveries
}

// Resume looks at the failure now: the connection has the conversations' records.
func (c Carried) Resume() (p *Process, chain *Recovery, text string, kinds []string) {
	id, _ := ExitSnapshot(c.p)
	c.in.Resumes(id, c.chain)
	text, kinds = c.failure.Said()
	return c.p, c.chain, text, kinds
}

// TakeOver has this connection go on with every process that still runs. The one before has ended, or nobody was
// connected. The Node's mutex is held, so whoever finds the first of them here finds them all. An exit meanwhile waits for
// the lock, and looks for its process on this connection.
func (s Seat) TakeOver() (taken []*Process, failed []Carried) {
	r := s.at
	r.mu.Lock()
	defer r.mu.Unlock()
	resident.BindIfCurrent(r.router, s.on) // a process this connection restored itself has bound it already
	if r.policy != nil {
		s.policy.Handover(*r.policy)
		r.policy = nil
	}
	s.owner.TakeHolds(r.holds)
	r.holds = Holds{}
	s.owner.passLast(r.last)
	r.last = nil
	for id, p := range r.kept.Clone() {
		p.OnConnection(s.on, r.router)
		p.TakenOver()
		if !s.owner.Install(p) {
			r.leavesLocked(id, p, s.policy)
			r.recoveries.DropOf(id, p)
			continue
		}
		taken = append(taken, p)
		if chain, failure := r.recoveries.TakeOver(id, p); failure != nil {
			failed = append(failed, Carried{p: p, chain: chain, failure: failure, in: r.recoveries})
		}
	}
	s.policy.Adopt(&r.launches) // what a process of this node was started with goes over what the record says
	return taken, failed
}

// Park keeps a failure of p that came after this connection handed its conversations over. here is false when the next
// one has p by now: the failure is that one's to look at. The Node's mutex is held.
func (s Seat) Park(p *Process, expected *Recovery, f Failure, recoveries *Recoveries) (parked, here bool) {
	carried := false
	if s.at != nil {
		s.at.mu.Lock() // a take-over sees all of this or nothing
		defer s.at.mu.Unlock()
		id, _ := ExitSnapshot(p)
		carried = s.at.kept.Has(id, p)
	}
	if on := p.Connection(); on != nil && on != s.on {
		return false, false
	}
	return recoveries.Park(s.owner, p, expected, f, carried), true
}

// EndEffects is what the end of the node process changes outside the processes.
type EndEffects interface {
	// HandOff gives the next node process those of procs it can go on with, and returns the others.
	HandOff(procs []*Process) []*Process
	RestartRecord
}

// RestartRecord notes that conversation id was at work as its node process ended.
type RestartRecord interface {
	Interrupted(p *Process, id string)
}

// StopForRestart ends p because its node process goes away. Only the first Stop of a process that works for a conversation
// leaves a record of it: one that was let go, and a warm spare, never do.
func (p *Process) StopForRestart(record RestartRecord) {
	if !p.BeginStop(true) {
		return
	}
	if id, busy := ExitSnapshot(p); busy && id != "" && p.Attributable() {
		record.Interrupted(p, id)
	}
	p.SignalStop()
}

// End ends what is kept: the resident node itself ends. It returns how many still ran killWait after they were killed.
// What the next node process goes on with is let go of before the pool closes: closing its cache would stop its runner.
func (r *Resident) End(effects EndEffects, grace, killWait time.Duration) (left int) {
	r.mu.Lock()
	kept := r.kept.Drain()
	r.mu.Unlock()
	procs := make([]*Process, 0, len(kept))
	for _, p := range kept {
		procs = append(procs, p)
	}
	procs = effects.HandOff(procs)
	for _, p := range procs {
		p.StopForRestart(effects)
	}
	r.warm.Close()
	return StopAndWait(procs, grace, killWait)
}
