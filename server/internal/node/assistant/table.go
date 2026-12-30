package assistant

import (
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/machineops/doctor"
	"github.com/nwverse/persona/server/internal/node/resident"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
)

type (
	index = sessionassistant.Processes[*Process]
	kept  = resident.Sessions[*Process]
)

// Table is the assistant processes of one connection: the conversations' index, the provisional keys and the warm
// spare. Whoever has the table serializes its use. The zero Table is empty.
type Table struct {
	index
	spare *Process
}

// Spare is the process kept warm for the next conversation, nil for none.
func (t *Table) Spare() *Process { return t.spare }

// KeepSpare keeps p warm for the next conversation, in place of the one there was.
func (t *Table) KeepSpare(p *Process) { t.spare = p }

// TakeSpare takes the warm process out.
func (t *Table) TakeSpare() *Process {
	p := t.spare
	t.spare = nil
	return p
}

// Residents is the conversations' processes that outlive a connection, and those a Stop ended before the next
// connection had their records. The lock of the keeper that has it guards both.
type Residents struct {
	*kept
	stopped map[string]*Process
}

func NewResidents() *Residents { return &Residents{kept: resident.NewSessions[*Process]()} }

// RememberStop has the tasks of p's conversation cleared once a connection has its record.
func (r *Residents) RememberStop(p *Process) {
	if r.stopped == nil {
		r.stopped = map[string]*Process{}
	}
	r.stopped[p.ID()] = p
}

// TakeStopped is what RememberStop collected, by conversation.
func (r *Residents) TakeStopped() map[string]*Process {
	stopped := r.stopped
	r.stopped = nil
	return stopped
}

// live is every assistant process, of any connection, that runs or whose runner is not done with its files yet.
var live sync.Map // *Process -> struct{}

// Lives has p counted among them until it ended or Gone.
func (p *Process) Lives() { live.Store(p, struct{}{}) }

// Gone: this node process has nothing to do with p any more, though it may run on.
func (p *Process) Gone() { live.Delete(p) }

// EachLive looks at them until look says false.
func EachLive(look func(*Process) bool) {
	live.Range(func(k, _ any) bool { return look(k.(*Process)) })
}

// Ref identifies one assistant process generation. Equal refs name the same process across queries; the zero Ref names
// none.
type Ref struct{ p *Process }

func RefTo(p *Process) Ref { return Ref{p} }

// Process is the one r names, nil for the zero Ref.
func (r Ref) Process() *Process { return r.p }

// ExitSignal closes when the process r names exits; nil for the zero Ref.
func (r Ref) ExitSignal() <-chan struct{} {
	if r.p == nil {
		return nil
	}
	return r.p.Exited()
}

// View answers what a connection's assistant processes are, by value. It holds the lock of the table's owner for each
// answer; the methods named Locked are for a caller that has it.
type View struct {
	mu    sync.Locker
	table *Table
	owner Owner
}

func NewView(mu sync.Locker, table *Table, owner Owner) View { return View{mu, table, owner} }

func (v View) identity(p *Process, key string) (agentexec.ProcessIdentity, bool) {
	if p == nil {
		return agentexec.ProcessIdentity{}, false
	}
	idn := p.Identity()
	idn.Key = key
	owner := p.Owner()
	idn.ForeignOwner = owner != nil && owner != v.owner
	return idn, true
}

// Current is conversation id's own process: provisional keys and the warm spare do not count.
func (v View) Current(id string) (Ref, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	p := v.table.Session(id)
	return Ref{p}, p != nil
}

// CurrentLocked is that process's identity.
func (v View) CurrentLocked(id string) (agentexec.ProcessIdentity, bool) {
	return v.identity(v.table.Session(id), "")
}

// Local finds the process for a conversation, a provisional key, or the id of the warm spare, in that order.
func (v View) Local(key string) (agentexec.ProcessIdentity, bool) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.LocalLocked(key)
}

func (v View) LocalLocked(key string) (agentexec.ProcessIdentity, bool) {
	if p := v.table.Session(key); p != nil {
		return v.identity(p, "")
	}
	if p := v.table.Provisional(key); p != nil {
		return v.identity(p, key)
	}
	if p := v.table.spare; p != nil && p.ID() == key {
		return v.identity(p, "")
	}
	return v.identity(nil, "")
}

// Status is how conversation id's process stands. also, if any, runs at the moment the index is read.
func (v View) Status(id string, also ...func()) agentexec.ProcessStatus {
	v.mu.Lock()
	p := v.table.Session(id)
	st := v.StatusLocked(id)
	for _, f := range also {
		f()
	}
	v.mu.Unlock()
	if st.Alive {
		st.Busy = p.Turning()
		st.Mode, st.ModeNote = p.ExecutionMode()
	}
	return st
}

// StatusLocked is Status without what p's own lock guards: Busy and Mode.
func (v View) StatusLocked(id string) agentexec.ProcessStatus {
	p := v.table.Session(id)
	if p == nil {
		return agentexec.ProcessStatus{}
	}
	return agentexec.ProcessStatus{Registered: true, Alive: p.Alive(), Ready: p.HasStarted(), Agent: p.start.Agent}
}

// Read is the identity of the process ref names, even after it left the index.
func (v View) Read(ref Ref) (agentexec.ProcessIdentity, bool) {
	key := ""
	v.mu.Lock()
	for k, p := range v.table.Keys() {
		if p == ref.p {
			key = k
			break
		}
	}
	v.mu.Unlock()
	return v.identity(ref.p, key)
}

// Provisional are the processes under a provisional key.
func (v View) Provisional() []agentexec.ProcessIdentity {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.ProvisionalLocked()
}

func (v View) ProvisionalLocked() []agentexec.ProcessIdentity {
	out := []agentexec.ProcessIdentity{}
	for key, p := range v.table.Keys() {
		if idn, ok := v.identity(p, key); ok {
			out = append(out, idn)
		}
	}
	return out
}

// PIDRoots are the process ids that name one of the table's processes now, by conversation, provisional key and as the
// warm spare.
func (v View) PIDRoots() []agentexec.PIDRoot {
	v.mu.Lock()
	defer v.mu.Unlock()
	roots := []agentexec.PIDRoot{}
	add := func(session, key string, p *Process) {
		if p == nil || p.PID() == 0 || !p.Attributable() {
			return
		}
		root := agentexec.PIDRoot{PID: p.PID(), Session: session, ID: agentexec.SessionID(p.ID()), Key: key, Start: p.start.PIDStart, Cwd: p.start.Cwd}
		if p.cx != nil {
			root.CXKey, root.Visitor = p.cx.key, p.cx.visitorID
		}
		roots = append(roots, root)
	}
	for id, p := range v.table.Active() {
		add(id, "", p)
	}
	for key, p := range v.table.Keys() {
		add("", key, p)
	}
	add("", "", v.table.spare)
	return roots
}

// UpdateSet are the processes an update would end: the table's, and every live one of another connection. One that is
// only being cleaned up after its exit does not count. The digest tells one membership from another across a read.
func (v View) UpdateSet() ([]Ref, string) {
	set := map[*Process]bool{}
	v.mu.Lock()
	for _, p := range v.table.Active() {
		set[p] = true
	}
	for _, p := range v.table.Keys() {
		set[p] = true
	}
	set[v.table.spare] = true
	v.mu.Unlock()
	EachLive(func(p *Process) bool {
		set[p] = set[p] || p.Alive()
		return true
	})
	out, keys := []Ref{}, []string{}
	for p, counts := range set {
		if p == nil || !counts {
			continue
		}
		out = append(out, Ref{p})
		keys = append(keys, fmt.Sprintf("%p:%d:%t:%p", p, p.PID(), p.Alive(), p.Owner()))
	}
	slices.Sort(keys)
	slices.SortFunc(out, func(a, b Ref) int { return strings.Compare(fmt.Sprintf("%p", a.p), fmt.Sprintf("%p", b.p)) })
	return out, doctor.UpdateDigest(keys)
}
