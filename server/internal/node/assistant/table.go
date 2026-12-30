package assistant

import (
	"sync"

	"github.com/nwverse/persona/server/internal/node/resident"
)

type kept = resident.Sessions[*Process]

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
