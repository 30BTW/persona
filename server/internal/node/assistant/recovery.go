package assistant

import (
	"cmp"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/assistantrecovery"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// Recovery is the chain of attempts a failed turn goes through before its failure is final: once more on the same model,
// then on others. Its budget is the conversation's, not a process's: another model means another process. Outside this
// package it only tells one chain from another. The lock of the Recoveries it was begun in guards it.
type Recovery struct {
	launcher  string
	from      modelswitch.Execution // what the conversation was asked to run as the chain began
	probeFrom string                // the first concrete name of a launcher's default model
	retried   map[string]bool       // models that had their one more try
	used      map[string]bool       // models not to pick again
	tried     []string              // used, in order, for the marker
	switched  bool                  // it moved to another model
	toolsOnly bool                  // it was sent again once with every tool loaded, a budget of its own (#10365)

	proc     *Process      // the process it follows, through replacements
	running  bool          // an attempt is being sent
	done     chan struct{} // closes once that attempt said what became of it; nil for none
	awaits   chan struct{} // done of the attempt whose outcome is still the chain's, also after a take-over; nil for none
	finished bool          // answered while a hand-over still had the process: the next connection leaves it out
	pending  *Failure      // a failure that came while the attempt was being sent, or between two connections

	result string     // the last failure's words
	resets *time.Time // when they say the model is back
}

// Failure is a failed turn's words and what is known of its kind.
type Failure struct {
	text  string
	kinds []string
}

func NewFailure(text string, kinds []string) Failure { return Failure{text: text, kinds: kinds} }

// Said is the failure as the turn reported it.
func (f Failure) Said() (text string, kinds []string) { return f.text, f.kinds }

// Recoveries has the chains of the conversations, by id. A resident node's connections share one, so a failure between
// two of them is found by the next. Its lock comes after the Node's and the keeper's and before an Owner's and a Process's.
// Each connection has a Node's lock of its own, so what a chain begins or ends and the turn it holds change under this one.
type Recoveries struct {
	mu    sync.Mutex
	byID  map[string]*Recovery
	again map[string]*Again
}

// Again is a refused turn that has no chain: the node sends it once more by itself when the process that refused it is
// gone. What ends a chain ends it too (Drop): a Stop, a close or a newer message that came first.
type Again struct{ id string }

// SendsAgain is said as the turn is refused, before anything is done about it: what comes from then on came first.
func (rs *Recoveries) SendsAgain(id string) *Again {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.again == nil {
		rs.again = map[string]*Again{}
	}
	rs.again[id] = &Again{id: id}
	return rs.again[id]
}

// Due: nothing came before a. The caller holds the conversation's send lock.
func (rs *Recoveries) Due(a *Again) bool {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return rs.again[a.id] == a
}

func NewRecoveries() *Recoveries { return &Recoveries{byID: map[string]*Recovery{}} }

// Of is conversation id's chain, nil for none.
func (rs *Recoveries) Of(id string) *Recovery {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return rs.byID[id]
}

// Switched: r, conversation id's chain, moved it to another model. r nil asks for whichever chain it has.
func (rs *Recoveries) Switched(id string, r *Recovery) bool {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	now := rs.byID[id]
	return now != nil && now.switched && (r == nil || r == now)
}

// AskedFor is what conversation id was asked to run as its chain began.
func (rs *Recoveries) AskedFor(id string) (modelswitch.Execution, bool) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if r := rs.byID[id]; r != nil {
		return r.from, true
	}
	return modelswitch.Execution{}, false
}

// Standing are the conversations with a chain. One whose attempt is being sent comes with the process it follows: a
// switch may have ended that one already without its replacement being found yet, and the turn goes on all the same.
func (rs *Recoveries) Standing() map[string]*Process {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	out := make(map[string]*Process, len(rs.byID))
	for id, r := range rs.byID {
		out[id] = nil
		if r.running {
			out[id] = r.proc
		}
	}
	return out
}

// Sending: an attempt of conversation id is being sent. done closes once it said what became of it, nil when that is
// not to be waited for.
func (rs *Recoveries) Sending(id string) (done <-chan struct{}, sending bool) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	r := rs.byID[id]
	if r == nil {
		return nil, false
	}
	return r.done, r.running
}

// Follows has r go on with p, the process that took the place of the one before.
func (rs *Recoveries) Follows(r *Recovery, p *Process) {
	id, _ := ExitSnapshot(p)
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if r != nil && rs.byID[id] == r {
		r.proc = p
	}
}

// Drop ends conversation id's chain: a newer message, or a Stop, takes over. It returns the chain, and whether it held
// the turn, as it does until its attempt said what became of it; a delivered one does not, its process answers for itself.
func (rs *Recoveries) Drop(id string) (r *Recovery, held bool) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	return rs.dropLocked(id)
}

// Cancel is Drop, and lets go of the turn that the chain held of p, the conversation's process (nil: none). Whoever finds
// no chain any more may start p's next turn, so the old one is over by then.
func (rs *Recoveries) Cancel(id string, p *Process) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	r, held := rs.dropLocked(id)
	if r == nil || p == nil {
		return
	}
	p.AnswerFor(r) // the end of the chain does not rewrite whose turn p runs
	if held {
		p.ReleaseTurn()
	}
}

func (rs *Recoveries) dropLocked(id string) (r *Recovery, held bool) {
	r = rs.byID[id]
	delete(rs.byID, id)
	delete(rs.again, id)
	return r, r != nil && (r.running || r.awaits != nil || r.pending != nil)
}

// DropOf ends conversation id's chain if it follows p; a successor's stays.
func (rs *Recoveries) DropOf(id string, p *Process) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if r := rs.byID[id]; r != nil && r.proc == p {
		delete(rs.byID, id)
	}
}

// Over ends conversation id's chain on a result that needs none. With moved, the chain had switched the conversation on
// launcher away from from, so it is to stay on the model that answered.
func (rs *Recoveries) Over(id, launcher string) (r *Recovery, from modelswitch.Execution, moved bool) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	r = rs.byID[id]
	delete(rs.byID, id)
	if r == nil {
		return nil, modelswitch.Execution{}, false
	}
	return r, r.from, r.switched && r.launcher == launcher
}

// OverBetween notes that p's turn ended between two connections and needs no chain: the next one leaves it out.
func (rs *Recoveries) OverBetween(id string, p *Process) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if r := rs.byID[id]; r != nil && (r.proc == nil || r.proc == p) {
		r.finished = true
	}
}

// ChainEnd is what a chain that is over for good leaves to say.
type ChainEnd struct {
	words              string
	resets             *time.Time
	tried              []string
	exhausted, noRoute bool
}

// Exhausted: every model the chain could try failed. One that only sent the turn again with every tool loaded is not.
func (e ChainEnd) Exhausted() (tried []string, resets *time.Time, exhausted bool) {
	return e.tried, e.resets, e.exhausted
}

// Words are the last failure's, "" when none came.
func (e ChainEnd) Words() string { return e.words }

// NoRoute: the model the chain had moved to is not served.
func (e ChainEnd) NoRoute() bool { return e.noRoute }

// End ends chain r of conversation id for good, whatever attempt it has: its process is gone, or the failure a take-over
// brought does not go on. It says no when the conversation has another one by now, or none. An attempt has its own End.
// p's turn, which the chain held, ends with it; nil when the conversation has no process now.
func (rs *Recoveries) End(id string, r *Recovery, p *Process) (ChainEnd, bool) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if r == nil || rs.byID[id] != r {
		return ChainEnd{}, false
	}
	return rs.endLocked(id, r, p), true
}

func (rs *Recoveries) endLocked(id string, r *Recovery, p *Process) ChainEnd {
	delete(rs.byID, id)
	r.running = false
	if p != nil {
		p.EndRecovery(r) // not once the lock is let go: another failure of p may hold its turn by then
	}
	return ChainEnd{words: r.result, resets: r.resets, tried: r.tried,
		exhausted: !r.toolsOnly || r.switched || len(r.retried) > 0,
		noRoute:   r.switched && assistantrecovery.ModelRouteUnavailable(r.result)}
}

// TakeOver has conversation id's chain go on with p on the next connection: nil when it is over. The failure that comes
// with it waits until that connection has the conversations' records (Resumes).
func (rs *Recoveries) TakeOver(id string, p *Process) (*Recovery, *Failure) {
	busy, _, _, _ := p.Activity()
	rs.mu.Lock()
	defer rs.mu.Unlock()
	r := rs.byID[id]
	if r == nil {
		return nil, nil
	}
	if r.finished || !busy && r.pending == nil {
		delete(rs.byID, id)
		return nil, nil
	}
	r.running, r.done, r.proc = false, nil, p // nobody waits for an attempt that hangs
	if r.pending != nil {
		r.awaits = nil // the chain goes on from that failure, not from what the attempt says at last
	}
	return r, r.pending
}

// Resumes: the failure r was taken over with is looked at now.
func (rs *Recoveries) Resumes(id string, r *Recovery) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if rs.byID[id] == r {
		r.pending = nil
	}
}

// Attempt is one more try of a failed turn: which model, and in what. Whoever sends it says that it went out (Sent) or
// that the chain ends with it (End), and that they are done with it (Ended).
type Attempt struct {
	of        *Recovery
	in        *Recoveries
	id        string
	launcher  string
	execution modelswitch.Execution
	model     string // the model that failed, by the name its launcher's list has it
	reply     string // by the name its last answer had
	other     bool   // on another model, still to be picked (Switch)
	allTools  bool
	done      chan struct{}
}

func (a *Attempt) Recovery() *Recovery              { return a.of }
func (a *Attempt) Execution() modelswitch.Execution { return a.execution }

// Switches: it goes on another model.
func (a *Attempt) Switches() bool { return a.other }

// AllTools: it only loads every tool, for an endpoint that refused tool search.
func (a *Attempt) AllTools() bool { return a.allTools }

// Failed is the model that failed, and the one the chain began on.
func (a *Attempt) Failed() (model, configured string) { return a.model, a.of.from.Model }

// Unserved are the names of the model that failed: as it was asked for, and as its last answer had it ("" for none).
func (a *Attempt) Unserved() (asked, reply string) { return a.execution.Model, a.reply }

// failedTurn is the turn of a process that failed, seen at one moment: the chain it has already, the execution it ran,
// that model's budget key, and the name its launcher's list has for it. The launcher's default stays one budget even when
// its concrete name arrives on a later attempt. compacts: it is a compaction's, or one began, and no chain's to go on from.
type failedTurn struct {
	chain               *Recovery
	ran                 modelswitch.Execution
	key, current, reply string
	compacts            bool
}

func turnOf(p *Process) failedTurn {
	asked, ran, chain := p.TurnAsked()
	if !asked.Busy {
		chain = nil
	}
	return failedTurn{chain: chain, ran: ran, key: ran.Model, current: cmp.Or(ran.Model, asked.ReplyModel), reply: asked.ReplyModel, compacts: asked.Compacts}
}

func isDefault(model string) bool { return model == "" || model == "default" }

// begin starts a chain for conversation id and spends its opening budget.
func (o *Owner) begin(id, launcher string, t failedTurn) *Recovery {
	r := &Recovery{launcher: launcher, from: t.ran, retried: map[string]bool{}, used: map[string]bool{}}
	if isDefault(t.ran.Model) {
		r.probeFrom = t.reply
	}
	r.triedLocked(t.current)
	if !t.ran.NewModelChoice {
		if from, ok := o.Refused(id, launcher, t.ran); ok {
			r.from, r.retried[t.key] = from, true
		}
	}
	return r
}

// chainLocked is the chain a failure of conversation id belongs to, nil for none yet; ok is false when it is not to go
// on. expected, when not nil, is the chain the failure was carried by: another one by now means the user went on. It
// changes no table: a refused failure must leave that alone.
func (rs *Recoveries) chainLocked(id string, t failedTurn, expected *Recovery) (r *Recovery, ok bool) {
	r = rs.byID[id]
	if t.compacts {
		return r, false
	}
	if t.chain != nil && (expected == nil || t.chain == expected) {
		r = t.chain // the turn that runs has its own chain, whatever a newer request put in the table
	}
	if r != nil && r.probeFrom == "" && isDefault(r.from.Model) && isDefault(t.ran.Model) {
		r.probeFrom = t.reply // a retry may be the first attempt that names the launcher's default
	}
	return r, expected == nil || r == expected
}

// Park keeps a failure of p that came between two connections, for the next one to go on from. carried: that one will
// find p, as this one still may. The keeper's lock is held, so a take-over sees all of it or nothing. It holds p's turn, or
// says no when the failure is not to go on.
func (rs *Recoveries) Park(o *Owner, p *Process, expected *Recovery, f Failure, carried bool) bool {
	id, _ := ExitSnapshot(p)
	t := turnOf(p)
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if !carried && o.Session(id) != p {
		return false // it is gone: no connection would find a process to go on with
	}
	r, ok := rs.chainLocked(id, t, expected)
	if ok && r == nil {
		r = o.begin(id, p.start.Launcher, t)
	}
	if !ok || r == nil || r.proc != nil && r.proc != p {
		return false
	}
	r.failedLocked(f.text)
	r.pending, r.finished, r.proc = &f, false, p
	rs.byID[id] = r
	p.HoldTurn()
	return true
}

// Next is the attempt that follows a failure of p judged as v. held with no attempt: one is being sent, and goes on from
// this failure once it was. Either way p's turn is held. Neither: the failure is final, or not p's to report any more. strict
// turns never move to another model.
func (rs *Recoveries) Next(o *Owner, p *Process, expected *Recovery, f Failure, v assistantrecovery.Verdict) (a *Attempt, held bool) {
	id, _ := ExitSnapshot(p)
	t, launcher := turnOf(p), p.start.Launcher
	rs.mu.Lock()
	defer rs.mu.Unlock()
	r, ok := rs.chainLocked(id, t, expected)
	if !ok || o.Session(id) != p {
		return nil, false
	}
	if r == nil {
		r = o.begin(id, launcher, t)
	}
	rs.byID[id], r.proc = r, p
	if r.running {
		r.pending = &f
		r.failedLocked(f.text)
		p.HoldTurn()
		return nil, true
	}
	a = &Attempt{of: r, in: rs, id: id, launcher: launcher, execution: t.ran, model: t.current, reply: t.reply}
	if v.ToolSearch() && assistantrecovery.ToolSearchRetry(&r.toolsOnly) {
		a.allTools = true
	} else {
		if !v.Ordinary() { // sent again with every tool already: the user's to see
			return nil, false
		}
		if v.Unavailable() {
			o.ModelUnavailable(launcher, time.Now(), t.key, t.reply) // in one go: no chain picks one name while the other is known
			assistantrecovery.SpendRetry(r.retried, t.key)
		}
		if a.other = !assistantrecovery.SameModelRetry(r.retried, t.key); a.other && t.ran.Strict {
			return nil, false // the chain stays for the result handler to clear, from the process too
		}
		r.triedLocked(t.current)
		if t.reply != t.current {
			r.triedLocked(t.reply) // an alias and the model it stands for share one budget
		}
		r.failedLocked(f.text)
	}
	a.done = make(chan struct{})
	r.running, r.done, r.awaits = true, a.done, a.done
	p.HoldTurn()
	return a, true
}

// failedLocked notes the failure r goes on from.
func (r *Recovery) failedLocked(result string) {
	r.result = result
	if t, ok := transcript.GatewayAvailableAgain(result, time.Now()); ok {
		r.resets = &t
	}
}

func (r *Recovery) triedLocked(model string) {
	if model != "" {
		r.used[model] = true
		r.tried = append(r.tried, model)
	}
}

// Switch is where an attempt moved its conversation.
type Switch struct {
	from      modelswitch.Execution
	probeFrom string
	to        string
	words     string
	resets    *time.Time
	tried     []string
}

func (s Switch) To() string { return s.to }

// Switch picks the attempt's other model from list, one that holds the conversation as fit has it. It says no when none
// is left.
func (a *Attempt) Switch(o *Owner, list proto.LauncherModels, fit assistantrecovery.Fit) (Switch, bool) {
	a.in.mu.Lock()
	defer a.in.mu.Unlock()
	r := a.of
	if resolved := assistantrecovery.ResolvedDefault(list, a.model); resolved != "" {
		r.used[resolved] = true // the default that failed before naming its model: never selected again (#3495)
	}
	o.PassOver(a.launcher, r.used) // a model another chain found the gateway does not serve (#5234)
	next, ok := assistantrecovery.NextModel(list, a.model, r.used, fit)
	if !ok {
		return Switch{}, false
	}
	a.execution = W122ExecutionForModel(a.execution, list, next)
	a.execution.PersistedModel, a.execution.FromRecovery = false, true
	assistantrecovery.MarkUsed(r.used, list, next)
	r.tried = append(r.tried, next)
	r.switched = true
	if r.probeFrom == "" {
		r.probeFrom = assistantrecovery.ResolvedDefault(list, r.from.Model)
	}
	return Switch{from: r.from, probeFrom: r.probeFrom, to: next, words: r.result, resets: r.resets, tried: slices.Clone(r.tried)}, true
}

// currentLocked: the chain is still a's to go on with or to end. It is not when the conversation has another chain by now,
// or none, or when the chain went on without a: from another attempt, or from a failure a take-over brought. A take-over
// alone does not go on.
func (a *Attempt) currentLocked() bool { return a.in.byID[a.id] == a.of && a.of.awaits == a.done }

// Sent: the attempt went out. It returns the failure that came meanwhile, nil for none or when the chain is not a's. The
// chain stays a's with that failure, until it goes on from it (Next) or a ends it (End).
func (a *Attempt) Sent() *Failure {
	a.in.mu.Lock()
	defer a.in.mu.Unlock()
	if !a.currentLocked() {
		return nil
	}
	f := a.of.pending
	a.of.running, a.of.pending = false, nil
	if f == nil {
		a.of.awaits = nil // delivered: its process answers for itself
	}
	return f
}

// End ends the chain for good with a, which could not be sent or failed for good, and p's turn, as Recoveries.End does. It
// looks whether the chain is a's and ends it at once: an attempt that follows comes before, and keeps the chain, or finds none.
func (a *Attempt) End(p *Process) (ChainEnd, bool) {
	a.in.mu.Lock()
	defer a.in.mu.Unlock()
	if !a.currentLocked() {
		return ChainEnd{}, false
	}
	return a.in.endLocked(a.id, a.of, p), true
}

// Ended: whoever sent the attempt is done with it. A later attempt's end is not this one's.
func (a *Attempt) Ended() {
	a.in.mu.Lock()
	if a.of.done == a.done {
		a.of.done = nil
	}
	a.in.mu.Unlock()
	close(a.done)
}
