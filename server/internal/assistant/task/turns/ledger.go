package turns

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/quiet"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// Key is the setting the ledger is kept in, with the stages and the supervision deduplication (no migration).
const Key = "assistant.task_turns"

// Ledger is the turn ledger and what the service remembers about it; the maps are by todo unless said otherwise.
//
// Lock order: mu (the ledger, held across its database reads and writes) and the task lock are never held at the same
// time, in either order; the judging count lock is a leaf, taken under either of them or alone, and nothing is locked
// and no I/O is done while it is held. The recovery gate is entered and left around the recovery body, never under mu
// across that body.
type Ledger struct {
	mu     sync.Mutex
	loaded bool
	doc    TaskTurnsDoc
	rev    int64 // the ledger's revision as read or written here last (roundbind.Judging.WriteWhole): none is written over another
	// again: the judgment on the ledger is being put back (Reapply): the signal it raises is the one told already.
	again map[string]bool
	// looked and retry are per task/recipient: one unreadable transcript must not hold up a peer.
	// recovering serializes a task's reads; tries counts its unfinished judgments.
	looked     map[recoveryKey]TurnLook
	recovering map[string]bool
	tries      map[string]int
	// unnoted has the todos whose judgment is being followed (Follow): true once the message it calls for was held
	// back, because the ledger could not note it (RegisterSignal).
	unnoted map[string]bool
	retry   map[recoveryKey]retry
	// proofs binds transcript proof caches (closed / aborted / openRow / resumedLooked) to the node connection generation.
	proofs roundbind.ProofCache
	// placeholderFails counts consecutive transient send failures for one placeholder turn.
	placeholderFails map[placeholderFailKey]int

	// The collaborators are the service's own instances (the judging and recovery gates by address).
	store     func() roundbind.RoundStore
	gate      *roundbind.Judging
	recovery  *roundbind.RecoverGate
	silence   *quiet.Book
	publish   func(string)
	logf      func(string, ...any)
	connected func(string) time.Time
	// agents reports the number of agents resident for todo (zero when absent), read inside the lock to keep the
	// ledger -> todo read-lock order; canonical maps a node machine id to the manager's id.
	agents    func(todo string) int
	canonical func(string) string
}

// New builds the ledger with its original six non-nil maps and the zero-value caches. connected reports the local
// connection time of a machine; an empty machine or no connection yields the zero time without a node request.
func New(
	store func() roundbind.RoundStore,
	gate *roundbind.Judging,
	recovery *roundbind.RecoverGate,
	silence *quiet.Book,
	publish func(string),
	logf func(string, ...any),
	connected func(string) time.Time,
	agents func(todo string) int,
	canonical func(string) string,
) *Ledger {
	return &Ledger{
		again:      map[string]bool{},
		unnoted:    map[string]bool{},
		looked:     map[recoveryKey]TurnLook{},
		recovering: map[string]bool{},
		tries:      map[string]int{},
		retry:      map[recoveryKey]retry{},
		store:      store,
		gate:       gate,
		recovery:   recovery,
		silence:    silence,
		publish:    publish,
		logf:       logf,
		connected:  connected,
		agents:     agents,
		canonical:  canonical,
	}
}

// machineConnection is the current local connection time of machine (zero for an empty machine or no query).
func (b *Ledger) machineConnection(machine string) time.Time {
	if machine == "" || b.connected == nil {
		return time.Time{}
	}
	return b.connected(machine)
}

// loadLocked reads the ledger once; mu is held. False when the database could not be read: nothing is taken from the
// ledger then, and completion goes on as it does without one. A fresh ledger records its starting time immediately when
// persistFresh is true; the read-only form leaves an empty fresh ledger unwritten.
func (b *Ledger) loadLocked(ctx context.Context, persistFresh bool) bool {
	if b.loaded {
		return true
	}
	doc, fresh, rev := TaskTurnsDoc{}, true, int64(0)
	st := b.store()
	if st != nil {
		found, err := false, error(nil)
		if rev, found, err = roundbind.ReadWhole(ctx, st, Key, &doc); err != nil {
			b.logf("task turns: %v", err)
			return false
		}
		fresh = !found
	}
	if doc.Turns == nil {
		doc.Turns = map[string]TaskTurn{}
	}
	if doc.Since.IsZero() {
		doc.Since = time.Now().UTC()
	}
	for _, e := range doc.Turns {
		if j := e.Judged; j != nil && j.Work.IsZero() && len(j.Unlinked) > 0 && j.Err == "" && j.Skip == "" && e.State == Done && e.Signal == nil {
			j.Owed, j.Work = true, e.Work // an older manager kept it, without noting what it owed, and ended before its message
		}
	}
	b.doc, b.loaded, b.rev = doc, true, rev
	b.restoreQuiet(doc.Turns)
	if fresh && persistFresh && st != nil { // since when it is kept must outlive this manager
		_ = b.saveLocked(ctx)
	}
	return b.loaded
}

// saveLocked writes the ledger, unless it was not read again since a write of it failed; mu is held. A write that fails
// leaves it unread (the store may have another ledger now, or this one: storeLocked).
func (b *Ledger) saveLocked(ctx context.Context) error {
	if !b.loaded {
		return errors.New("task turns: not read again since a write failed")
	}
	err := b.writeLocked(ctx)
	if err != nil {
		b.loaded = false
		b.logf("task turns: %v", err)
	}
	return err
}

// writeLocked writes the ledger whole, so never over another service's (Judging.WriteWhole), and none once stopped for
// good (the next service may have read the store); mu is held.
func (b *Ledger) writeLocked(ctx context.Context) error {
	if st := b.store(); st != nil {
		return b.gate.WriteWhole(ctx, st, Key, &b.rev, b.doc)
	}
	return nil
}

// storeLocked writes the ledger, a failed write tried twice more, and says whether the store has it (kept): one still
// failing may be stored all the same (an error after its commit), so the ledger is read again from the store, and
// nothing is written over it until it is (saveLocked); mu is held.
func (b *Ledger) storeLocked(ctx context.Context, kept func(TaskTurnsDoc) bool) bool {
	for range 2 {
		if b.loaded && b.writeLocked(ctx) == nil {
			return true
		}
	}
	return b.saveLocked(ctx) == nil || (b.loadLocked(ctx, false) && kept(b.doc))
}

// restoreQuiet puts the verdicts the ledger kept back into the quiet book (once loaded): a manager started again shows a
// turn with no output as it did before. The apps are told the rows of their machines on the original asynchronous
// boundary; the quiet book lock is taken L then Q, never the reverse.
func (b *Ledger) restoreQuiet(turns map[string]TaskTurn) {
	if b.silence == nil {
		return
	}
	marks := map[assistantwire.SessionRef]quiet.QuietMark{}
	machines := map[string]bool{}
	for _, e := range turns {
		if e.Silent == "" || e.State != Interrupted {
			continue
		}
		if time.Since(e.At) > quiet.QuietMarkKeep {
			continue // kept past its time: not put back
		}
		marks[assistantwire.SessionRef{MachineID: e.Machine, SessionID: e.Session}] = quiet.NewMark(
			quiet.NewRowAt(e.Rev, e.Seen), e.Silent, e.At)
		machines[e.Machine] = true
	}
	if len(marks) == 0 {
		return
	}
	b.silence.Merge(marks)
	if b.publish != nil {
		go func() { // the ledger's lock is held: its readers never wait for a list to be decorated
			for m := range machines {
				b.publish(m)
			}
		}()
	}
}

// Lookup returns the ledger turn for todo with a snapshot and whether it exists. readable is false when the ledger could
// not be read; a missing turn is a zero value with readable true.
func (b *Ledger) Lookup(ctx context.Context, id string) (TaskTurn, bool, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx, true) {
		return TaskTurn{}, false, false
	}
	e, ok := b.doc.Turns[id]
	return cloneTurn(e), ok, true
}

// ResultTurn loads the ledger read-only and returns a snapshot of the current document value with loaded: the second
// value says whether the ledger was read, not whether the turn exists.
func (b *Ledger) ResultTurn(ctx context.Context, id string) (TaskTurn, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	loaded := b.loadLocked(ctx, false)
	e := b.doc.Turns[id]
	return cloneTurn(e), loaded
}

// StartBeforeTaken reports whether the start row of session machine/session is older than the row the ledger took
// todo's turn up at, by transcript size and time. It does not load the ledger.
func (b *Ledger) StartBeforeTaken(todo, machine, session string, row StartRow) bool {
	if row.Rev == 0 || row.At.IsZero() {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.doc.Turns[todo]
	return ok && e.State != Before && e.Machine == machine && e.Session == session && e.Rev != 0 && !e.Seen.IsZero() &&
		row.Rev < e.Rev && !row.At.After(e.Seen)
}

// PruneCandidates reads the task keys of all nine tables and the proof cache rows under one lock. A read failure, or
// nothing at all and no proof rows, returns nil ids and hasRows false so the caller exits before touching the task
// lock. InboxEvents is included.
func (b *Ledger) PruneCandidates(ctx context.Context) (ids []string, hasRows bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx, true) {
		return nil, false
	}
	if len(b.doc.Turns)+len(b.doc.InboxEvents)+len(b.doc.CloseDeclines)+len(b.doc.ResumedRecovered)+len(b.doc.UnconfirmedStart)+len(b.doc.RoundsClosed)+len(b.doc.Started)+len(b.doc.Directives)+len(b.doc.AgentDirectives)+len(b.doc.TurnHandled) == 0 && !b.proofs.HasRows() {
		return nil, false
	}
	ids = taskapp.AppendMapKeys(make([]string, 0, len(b.doc.Turns)+len(b.doc.ResumedRecovered)), b.doc.Turns)
	for _, e := range b.doc.InboxEvents {
		ids = append(ids, e.Todo)
	}
	ids = taskapp.AppendMapKeys(taskapp.AppendMapKeys(taskapp.AppendMapKeys(taskapp.AppendMapKeys(taskapp.AppendMapKeys(taskapp.AppendMapKeys(taskapp.AppendMapKeys(taskapp.AppendMapKeys(ids, b.doc.CloseDeclines), b.doc.ResumedRecovered), b.doc.UnconfirmedStart), b.doc.RoundsClosed), b.doc.Started), b.doc.Directives), b.doc.TurnHandled), b.doc.AgentDirectives)
	return ids, b.proofs.HasRows()
}

// PruneClosed removes the current hits and their subordinate retry, inbox and proof records, and only the round closes
// not later than asked. activeRefs nil (no proof cache) prunes nothing of proofs; a non-nil map prunes proofs outside
// the active agents. It writes once; with no gone ids only proof pruning runs.
func (b *Ledger) PruneClosed(ctx context.Context, asked time.Time, gone []string, activeRefs map[[2]string]bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.proofs.Prune(activeRefs)
	if len(gone) == 0 {
		return
	}
	for _, id := range gone {
		if e, ok := b.doc.Turns[id]; ok {
			b.proofs.ClearRef(e.Machine, e.Session)
		}
		delete(b.doc.Turns, id)
		delete(b.doc.CloseDeclines, id)
		delete(b.doc.ResumedRecovered, id)
		delete(b.doc.UnconfirmedStart, id)
		delete(b.doc.Started, id)
		delete(b.doc.Directives, id)
		delete(b.doc.AgentDirectives, id)
		delete(b.doc.TurnHandled, id)
		taskapp.DeleteMatching(b.doc.RoundsClosed, func(k string, at time.Time) bool { return k == id && !at.After(asked) })
		b.proofs.DeleteTodo(id)
		delete(b.tries, id)
		taskapp.DeleteMatching(b.placeholderFails, func(k placeholderFailKey, _ int) bool { return k.Todo == id })
		dropRec := func(k recoveryKey) bool {
			if k.Todo != id {
				return false
			}
			b.proofs.ClearClosed(k.Machine, k.Session)
			return true
		}
		taskapp.DeleteMatching(b.looked, func(k recoveryKey, _ TurnLook) bool { return dropRec(k) })
		taskapp.DeleteMatching(b.retry, func(k recoveryKey, _ retry) bool { return dropRec(k) })
		taskapp.DeleteMatching(b.doc.InboxEvents, func(_ string, e TaskInboxEvent) bool { return e.Todo == id })
	}
	_ = b.saveLocked(ctx)
}

// Take puts on the ledger that task todo's stretch since ended with the turn closing at end in last (items: that turn
// as read, none when the read failed; named: it had an end), with state. An already taken turn is answered as stored,
// with its main name, credentials and silent verdict filled in; a changed turn writes once. The review projection runs
// inside the same lock at the original points. A non-named end is cleared first. covered are the interrupted ends the
// receipt of an interrupted turn stands for.
func (b *Ledger) Take(ctx context.Context, id string, reopened *time.Time, last proto.Session, items []proto.Item, end TurnClose, named bool, since time.Time, state, silent, loopEvidence string, project func(TurnClose, string), covered ...[3]string) (TaskTurn, bool) {
	if !named {
		end = TurnClose{}
	}
	fresh := TaskTurn{Machine: last.MachineID, Session: last.SessionID, Key: end.Key, Open: taskapp.TurnOpenItemID(items), Rev: last.Rev,
		Seen: last.UpdatedAt.UTC(), State: state, Work: since.UTC(), At: time.Now().UTC(), Silent: silent, Covered: roundbind.MergeCovered(nil, state == Interrupted, covered)}
	if end.Recovered {
		fresh.RecoveredEndAt = end.At
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx, true) {
		return fresh, false
	}
	// A turn the sweep kept as seen (Before) is not one taken up: that only says the sweep makes nothing of it. An
	// end that is told for it is handled as any first one.
	cur, ok := b.doc.Turns[id]
	stands := state == Done && cur.Stands(last, items)
	if ok && cur.State != Before && (cur.Of(last, end) || cur.SameUnnamed(last, items, end) || !named && cur.SameRow(last) || stands) {
		workChanged := !cur.Work.Equal(since)
		changed := workChanged || cur.Rev != last.Rev
		if stands && cur.Key != end.Key {
			cur.Key, cur.Open, cur.Receipt, changed = end.Key, fresh.Open, true, true // its receipt is out under the end before
		} else if named && cur.Key == "" {
			cur.Key, cur.Open, cur.Covered, changed = end.Key, fresh.Open, roundbind.MergeCovered(cur.Covered, state == Interrupted, covered), true // its name, now that the transcript has it
		}
		if cur.RecoveredEndAt.IsZero() && end.Recovered {
			cur.RecoveredEndAt, changed = end.At, true
		}
		if workChanged && !end.Recovered {
			cur.RecoveredEndAt = time.Time{}
		}
		if silent != "" && cur.State == Interrupted && cur.Silent == "" {
			cur.Silent, changed = silent, true
		}
		if changed {
			if workChanged && cur.DeferredAction() != nil {
				cur.Judged, cur.Signal = nil, nil
			}
			if workChanged && cur.Judged == nil {
				cur.JudgeFailures, cur.JudgeError = 0, "" // judge the latest stretch with a fresh retry budget
			}
			cur.Work, cur.Rev, cur.Seen = since.UTC(), last.Rev, last.UpdatedAt.UTC() // the stretch it closes now, as the judgment and the signals name it
			b.doc.Turns[id] = cur
			_ = b.saveLocked(ctx)
		}
		if named && project != nil {
			project(end, cur.State)
		}
		return cloneTurn(cur), true
	}
	if named && project != nil {
		project(end, state)
	}
	if state == LoopNoop {
		fresh.LoopNoop = nextNativeLoopNoop(reopened, cur, last, nativeLoopStart(items), end.At, loopEvidence)
	}
	b.doc.Turns[id] = fresh
	delete(b.tries, id)
	for key := range b.placeholderFails {
		if key.Todo == id {
			delete(b.placeholderFails, key)
		}
	}
	_ = b.saveLocked(ctx)
	return cloneTurn(fresh), false
}

// AcknowledgeReceipt keeps on the ledger that todo's unnamed turn has its done receipt in the feed: found under its name
// later, it gets no second one. It does not load an unloaded ledger.
func (b *Ledger) AcknowledgeReceipt(ctx context.Context, todo string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loaded {
		return
	}
	if e, ok := b.doc.Turns[todo]; ok && (e.State == Done || e.State == Interrupted) && !e.Receipt {
		e.Receipt = true
		b.doc.Turns[todo] = e
		_ = b.saveLocked(ctx)
	}
}

// SeeTurn keeps that the turn closed at end in todo's agent last is one the sweep makes nothing of (Before). A
// superseded entry may be replaced only while it still matches the unjudged stretch. looked false means the ledger does
// not have it and the turn is looked at again.
func (b *Ledger) SeeTurn(ctx context.Context, todo string, last proto.Session, end TurnClose, superseded *TaskTurn) (looked bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx, true) {
		return false
	}
	if cur, ok := b.doc.Turns[todo]; superseded != nil {
		if !ok || b.gate.Has(todo) || !cur.Of(last, end) || cur.State != Done || cur.Judged != nil || !cur.Work.Equal(superseded.Work) {
			return false
		}
	} else if ok && !cur.Settled() {
		return true // the turn the ledger has is still owed its judgment or its telling: it stays (the row is not read again as it is)
	}
	b.doc.Turns[todo] = TaskTurn{Machine: last.MachineID, Session: last.SessionID, Key: end.Key, Rev: last.Rev, State: Before, At: time.Now().UTC()}
	return b.saveLocked(ctx) == nil // else looked at again, once the ledger is read again
}

// RoundClosed is when the ledger says a judgment of todo last closed its round (ok false: it cannot be read). A later
// close at at, as a deferred review's once released, is stored first: ok false as well if the store lacks it.
func (b *Ledger) RoundClosed(ctx context.Context, todo string, at time.Time) (closed time.Time, ok bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if ok = b.loadLocked(ctx, true); ok && at.After(b.doc.RoundsClosed[todo]) {
		roundbind.CloseRound(&b.doc.RoundsClosed, todo, at)
		ok = b.storeLocked(ctx, func(doc TaskTurnsDoc) bool { return !doc.RoundsClosed[todo].Before(at) })
	}
	return b.doc.RoundsClosed[todo], ok
}

// RecordCloseDecline records or clears todo's close decline at at (zero clears), restoring the previous value when the
// write fails. A zero at on an unloaded ledger without a store is a no-op; clearing removes only a value earlier than the
// first non-zero bound.
func (b *Ledger) RecordCloseDecline(ctx context.Context, id string, at time.Time, clearBefore ...time.Time) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if at.IsZero() && !b.loaded && b.store() == nil {
		return nil
	}
	if !b.loadLocked(ctx, false) {
		return errors.New("task turn ledger unavailable")
	}
	prev := b.doc.CloseDeclines[id]
	if at.IsZero() {
		if prev.IsZero() || len(clearBefore) > 0 && !clearBefore[0].IsZero() && !prev.Before(clearBefore[0]) {
			return nil
		}
		delete(b.doc.CloseDeclines, id)
	} else {
		if b.doc.CloseDeclines == nil {
			b.doc.CloseDeclines = make(map[string]time.Time)
		}
		b.doc.CloseDeclines[id] = at
	}
	if err := b.saveLocked(ctx); err != nil {
		// A failed write is never permission to accept a recently declined close.
		if at.IsZero() {
			b.doc.CloseDeclines[id] = prev
		}
		return err
	}
	return nil
}

// CloseDeclineError returns the ledger's decline error for an open task: nil when closed, when unreadable the read error,
// and otherwise the stored decline message.
func (b *Ledger) CloseDeclineError(ctx context.Context, id string, closed bool) error {
	if closed {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx, false) {
		return errors.New("the task turn ledger could not be read; retry before accepting the task")
	}
	if !b.doc.CloseDeclines[id].IsZero() {
		return errors.New("the user declined closing this task. Keep it open until its Agent takes another turn, or use needs_user to ask the owner")
	}
	return nil
}
