package assistant

import (
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
)

// Driver is the way to a conversation that an agent runtime runs and no process of the node's.
type Driver interface {
	// Carries: conversation id is on a runtime. An operation asks once it holds the conversation's write lock, for a
	// message that held it before may have moved the conversation.
	Carries(id string) bool
	agentexec.Interrupter
	agentexec.Closer
}

// Input is what one request brings to a conversation besides what the operation's own parameters say. The zero Input
// brings nothing. Construct it with NewInput; the fields are private so another package cannot hand the owner arbitrary
// services or lock handles.
type Input struct {
	hubInputAt time.Time
	driver     Driver
	effects    StopEffects
	execution  *sessionexec.Directory
	carrier    carrier // what a send goes through, nil until the request was given it
}

// NewInput builds one request's input: when the hub took the input, the runtime driver (nil when the conversation is
// local), the root-owned stop/close effects and the shared execution directory.
func NewInput(hubInputAt time.Time, driver Driver, effects StopEffects, execution *sessionexec.Directory) Input {
	return Input{hubInputAt: hubInputAt, driver: driver, effects: effects, execution: execution}
}

var errProvisional = errors.New("a provisional key names no conversation")

// Target is one request's conversation with the owner that acts on it. Its copies share what the request is bound to,
// so whoever made it reads there what a start gave it. It proves nothing about later: an operation that waited for a
// lock looks at the process again before it acts (stands).
type Target struct {
	owner *Owner
	in    Input
	bound *boundTo
}

type boundTo struct {
	binding agentexec.Binding
	ref     Ref                              // the process that had the conversation, zero for none
	on      *sessionexec.Binding[Connection] // the connection generation that process was on, nil for none
}

// Bind is the target of a request for conversation id, "" for a new one. A provisional key finds a process but gives no
// right to act on it.
func (o *Owner) Bind(id string, in Input) (Target, error) {
	o.mu.Lock()
	p, provisional := o.bySession[id], o.byKey[id] != nil
	o.mu.Unlock()
	if p == nil && provisional {
		return Target{}, errProvisional
	}
	t := Target{owner: o, in: in, bound: &boundTo{}}
	t.bindTo(id, p)
	return t, nil
}

// bindTo has the request go on with p as conversation id's process, nil for none.
func (t Target) bindTo(id string, p *Process) {
	*t.bound = boundTo{binding: agentexec.SessionBinding(id), ref: Ref{p}}
	if p != nil {
		t.bound.binding.Launcher, t.bound.on = p.start.Launcher, p.owner.Router().Snapshot()
	}
}

// Binding is what the request is bound to now: after a start, the conversation it made.
func (t Target) Binding() agentexec.Binding { return t.bound.binding }

// stands: the process the request was bound to still has the conversation, on the same connection; for a request bound
// to none, still none has it.
func (t Target) stands() bool {
	return t.owner.Session(string(t.bound.binding.SessionID)) == t.bound.ref.p && (t.bound.on == nil || t.bound.on.Current())
}
