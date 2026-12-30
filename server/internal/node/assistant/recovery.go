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
// two of them is found by the next. Its lock comes after the Node's and the keeper's and before an Owner's.
type Recoveries struct {
	mu   sync.Mutex
	byID map[string]*Recovery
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
// the turn; a delivered attempt does not, its process answers for itself.
func (rs *Recoveries) Drop(id string) (r *Recovery, held bool) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	r = rs.byID[id]
	delete(rs.byID, id)
	return r, r != nil && (r.running || r.pending != nil)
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

// End ends chain r of conversation id for good: its attempts are spent, or could not be sent. It says no when the
// conversation has another one by now, or none.
func (rs *Recoveries) End(id string, r *Recovery) (ChainEnd, bool) {
	rs.mu.Lock()
	defer rs.mu.Unlock()
	if r == nil || rs.byID[id] != r {
		return ChainEnd{}, false
	}
	delete(rs.byID, id)
	r.running = false
	return ChainEnd{words: r.result, resets: r.resets, tried: r.tried,
		exhausted: !r.toolsOnly || r.switched || len(r.retried) > 0,
		noRoute:   r.switched && assistantrecovery.ModelRouteUnavailable(r.result)}, true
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
	r.running, r.done, r.proc = false, nil, p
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

// Attempt is one more try of a failed turn: which model, and in what. Whoever sends it says so (Sent, Ended).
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
// find p, so a chain may begin here. The keeper's lock is held, so a take-over sees all of it or nothing. It says no
// when the failure is not to go on.
func (rs *Recoveries) Park(o *Owner, p *Process, expected *Recovery, f Failure, carried bool) bool {
	id, _ := ExitSnapshot(p)
	t := turnOf(p)
	rs.mu.Lock()
	defer rs.mu.Unlock()
	r, ok := rs.chainLocked(id, t, expected)
	if ok && r == nil && (carried || o.Session(id) == p) {
		r = o.begin(id, p.start.Launcher, t)
	}
	if !ok || r == nil || r.proc != nil && r.proc != p {
		return false
	}
	r.failedLocked(f.text)
	r.pending, r.finished, r.proc = &f, false, p
	rs.byID[id] = r
	return true
}

// Next is the attempt that follows a failure of p judged as v. held with no attempt: one is being sent, and goes on from
// this failure once it was. Neither: the failure is final, or not p's to report any more. strict turns never move to
// another model.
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
	r.running, r.done = true, a.done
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

// Sent: the attempt went out, or could not. It returns the failure that came meanwhile, nil for none; current is false
// when the conversation has another chain by now, or none.
func (a *Attempt) Sent() (f *Failure, current bool) {
	a.in.mu.Lock()
	defer a.in.mu.Unlock()
	if a.in.byID[a.id] != a.of {
		return nil, false
	}
	f = a.of.pending
	a.of.running, a.of.pending = false, nil
	return f, true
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

// RecordSwitch has the apps show where the conversation went and why (#7824).
func RecordSwitch(d w122SwitchDeps, id, launcher string, s Switch) {
	W122RecordSwitch(d, id, launcher, s.from.Model, s.probeFrom, s.to, assistantrecovery.Reason(s.words), s.resets, s.tried, s.from, true)
}
