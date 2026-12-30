package turns

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/proto"
)

// TurnLook is the row of a task's last agent as the sweep last looked at it: it looks again when the row moved. A row moved
// when its status changed or its transcript was written to; Rev says the latter (the transcript's size, or the runtime's
// own revision), so the row's time is left out where there is one. A row with no Rev has only its time to go by.
type TurnLook struct {
	Machine, Session, Status string
	Rev                      int64
	UpdatedAt                time.Time
}

// LookOf is the turn row c as the sweep reads it: MachineID, SessionID, Status and Rev, attaching UpdatedAt only when
// Rev is zero.
func LookOf(c proto.Session) TurnLook {
	look := TurnLook{Machine: c.MachineID, Session: c.SessionID, Status: c.Status, Rev: c.Rev}
	if c.Rev == 0 {
		look.UpdatedAt = c.UpdatedAt
	}
	return look
}

type recoveryKey struct {
	Todo, Machine, Session string
}

// retry is n looks at row look over the connection that began at conn; the next is due at at.
type retry struct {
	look TurnLook
	conn time.Time
	n    int
	at   time.Time
}

// Round is the service projection of a supervised task's round facts the ledger needs to place a resumed mark.
type Round struct {
	id         string
	supervised bool
	resumedAt  *time.Time
	first      bool // the inverse of ShouldMarkSupervisionResumed
	born       time.Time
}

// NewRound projects a task's current round facts for the ledger.
func NewRound(id string, supervised bool, resumedAt *time.Time, first bool, born time.Time) Round {
	return Round{id: id, supervised: supervised, resumedAt: resumedAt, first: first, born: born}
}

// Watch is the ledger state BeginWatch derived for one watch pass; it contains value copies only.
type Watch struct {
	agents       []proto.Session
	probe        []proto.Session
	candidates   []proto.Session
	gone         map[[2]string]bool
	turn         TaskTurn
	known        bool
	fallback     bool
	startUnknown bool
	admitted     bool
	loaded       bool
	tell         *TaskTurn
}

// Loaded reports whether the ledger document loaded for the watch pass.
func (w Watch) Loaded() bool { return w.loaded }

// StartUnknown reports whether an unjudged start is what the watch should retract.
func (w Watch) StartUnknown() bool { return w.startUnknown }

// Tell is the signal the watch should flush, when there is one.
func (w Watch) Tell() *TaskTurn { return w.tell }

// Admitted reports whether this pass acquired recovery ownership.
func (w Watch) Admitted() bool { return w.admitted }

// Agents are the representative agents the watch probed.
func (w Watch) Agents() []proto.Session { return w.agents }

// Probe is the ranked probe selection.
func (w Watch) Probe() []proto.Session { return w.probe }

// Candidates are the recipient rows the watch needs work on.
func (w Watch) Candidates() []proto.Session { return w.candidates }

// Gone is the set of rows that disappeared.
func (w Watch) Gone() map[[2]string]bool { return w.gone }

// Turn is the ledger turn the watch found.
func (w Watch) Turn() TaskTurn { return w.turn }

// Known reports whether the turn existed in the ledger.
func (w Watch) Known() bool { return w.known }

// Fallback reports whether the pass used the fallback representative.
func (w Watch) Fallback() bool { return w.fallback }

func (b *Ledger) resumedAtLocked(r Round) time.Time {
	if !r.supervised {
		return time.Time{}
	}
	return roundbind.RoundResumed(r.resumedAt, r.first, b.doc.Started[r.id], r.born)
}

// BeginWatch runs the one locked section of watchTurn: probe selection, representative and per-recipient candidates,
// untold signal, fallback, needs-work and the recovery gate/recovering ownership. The four task-state callbacks read
// only the current machine, the candidate and the passed task values; they never take the task, run or writer locks.
func (b *Ledger) BeginWatch(
	ctx context.Context,
	r Round,
	n int,
	at func(int) (string, string, bool, bool, time.Time),
	raw, agents []proto.Session,
	gone map[[2]string]bool,
	pending *proto.Session,
	proofs roundbind.RoundProofs,
	now, actNow time.Time,
	limit int,
	fresh func(string) bool,
	settled func([]proto.Session, proto.Session) bool,
	allSettled func([]proto.Session, map[[2]string]bool) bool,
	takenUp func(proto.Session) bool,
) Watch {
	w := Watch{agents: agents, gone: gone}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx, true) {
		return w
	}
	w.loaded = true
	var allFresh, waiting bool
	w.agents, w.probe, w.gone, allFresh, waiting = roundbind.WatchProbeAgents(
		n, at, raw, w.agents, gone, proofs, &b.proofs, actNow, fresh,
		b.proofEpochLocked, func(c proto.Session) bool { return takenUp(c) })
	last, _ := roundbind.SelectRankedSession(w.agents, proofs.Rank)
	if pending != nil {
		last = *pending
	}
	var candidates []proto.Session
	for i, c := range w.agents {
		key := recoveryKey{Todo: r.id, Machine: c.MachineID, Session: c.SessionID}
		retryRow, retrying := b.retry[key]
		if proofs.Proven(c) && !proofs.Aborted(c) && (!retrying || retryRow.look != LookOf(c)) || !settled(w.probe, w.probe[i]) || takenUp(c) {
			continue
		}
		for _, e := range b.doc.InboxEvents {
			if e.Todo == r.id && e.Machine == c.MachineID && e.Session == c.SessionID {
				candidates = append(candidates, c)
				break
			}
		}
	}
	e, known := b.doc.Turns[r.id]
	w.turn, w.known = cloneTurn(e), known
	var tell *TaskTurn
	if known && e.Signal != nil && e.Signal.Told == nil && slices.ContainsFunc(w.agents, func(row proto.Session) bool {
		return e.Machine == row.MachineID && e.Session == row.SessionID && e.Rev == row.Rev && fresh(row.MachineID)
	}) {
		tell = turnPtr(e)
	}
	confirmed := known && e.Signal != nil && e.Signal.Told != nil ||
		slices.ContainsFunc(w.agents, func(c proto.Session) bool { return c.Status != proto.StatusOffline && c.CreationID() == r.id })
	w.startUnknown = known && e.Signal != nil && e.Signal.Kind == supervisequeue.SigUnjudged && e.Signal.Key == "start-unknown@"+r.id && confirmed
	rested := !waiting && allSettled(w.probe, w.gone)
	w.fallback = len(candidates) == 0 // the representative, picked before a stopped row's last turn was read
	if w.fallback && !rested {
		w.candidates = candidates
		w.tell = tell
		return w
	}
	if w.fallback || rested && (proofs.Interrupted(last) || known && e.State == Interrupted) {
		candidates = roundbind.AppendWatchCandidates(candidates, taskapp.WatchFallbackCandidates(last, w.agents, proofs.Interrupted(last) || known && e.State == Interrupted))
	}
	if tell == nil && known && e.Signal != nil && e.Signal.Told == nil && slices.ContainsFunc(candidates, func(row proto.Session) bool {
		return e.Machine == row.MachineID && e.Session == row.SessionID && e.Rev == row.Rev
	}) {
		tell = turnPtr(e)
	}
	needsWork := known && e.JudgmentRetryDue(now) && allSettled(w.probe, w.gone) || slices.ContainsFunc(candidates, func(row proto.Session) bool {
		if !fresh(row.MachineID) {
			return false
		}
		_, conn := b.proofEpochLocked(row.MachineID)
		skip, _, _ := b.candidateSkipLocked(r.id, row, e, known, conn, now, actNow, false, false)
		return !skip
	})
	if !needsWork {
		_, unconf := b.doc.UnconfirmedStart[r.id]
		resumedAt := b.resumedAtLocked(r)
		gen, conn := b.proofEpochLocked(last.MachineID)
		row, waits := b.retry[recoveryKey{Todo: r.id, Machine: last.MachineID, Session: last.SessionID}]
		needsWork = roundbind.WatchNeedsResumedOrUnconfirmed(allFresh, last.SessionID != "", b.gate.Has(r.id), unconf, !resumedAt.IsZero(),
			b.doc.ResumedRecovered[r.id].Equal(resumedAt), waits && row.look == LookOf(last) && row.conn.Equal(conn) && now.Before(row.at),
			b.proofs.ResumedSeen(r.id, resumedAt, last, conn, gen), known && e.JudgeFailures > 0, known && e.DeferredAction() != nil)
	}
	busy := !needsWork || b.recovering[r.id] || len(b.recovering) >= limit || !b.recovery.Enter()
	if !busy {
		b.recovering[r.id] = true
		w.admitted = true
	}
	w.candidates = candidates
	w.tell = tell
	return w
}

// FinishWatch releases the recovery ownership and the gate admission once the watch goroutine (or its early flush) is
// done. It is called only for an admitted watch.
func (b *Ledger) FinishWatch(id string) {
	b.mu.Lock()
	delete(b.recovering, id)
	b.mu.Unlock()
	b.recovery.Done()
}

// candidateSkipLocked is the shared candidate decision; mu is held.
func (b *Ledger) candidateSkipLocked(todoID string, row proto.Session, e TaskTurn, known bool, conn, now, actNow time.Time, pruneStaleRetry, ignoreLooked bool) (skip, recordLooked, pruneRetry bool) {
	key := recoveryKey{Todo: todoID, Machine: row.MachineID, Session: row.SessionID}
	look := LookOf(row)
	same, d := known && e.Machine == row.MachineID && e.Session == row.SessionID && e.Rev == row.Rev, e.DeferredAction()
	r, waits := b.retry[key]
	skip, recordLooked, pruneRetry = roundbind.CandidateSkip(
		same && e.Signal == nil && d != nil && !d.Released && actNow.Before(d.DeferUntil),
		ignoreLooked || same && e.Owed(), b.looked[key] == look,
		same && row.Rev != 0 && e.Settled() && !(e.State == Interrupted && e.Silent == "" && !e.Receipt && e.Signal == nil),
		waits, r.look != look || !r.conn.Equal(conn), now.Before(r.at))
	if recordLooked {
		b.looked[key] = look
	}
	if pruneStaleRetry && pruneRetry {
		delete(b.retry, key)
	}
	return skip, recordLooked, pruneRetry
}

// CheckCandidate re-reads the current turn under the lock and decides the skip for the goroutine's row. clock is the
// task activity clock used for the deferred-action deadline.
func (b *Ledger) CheckCandidate(id string, row proto.Session, conn time.Time, clock func() time.Time) (e TaskTurn, known, skip bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, known = b.doc.Turns[id]
	_, unconf := b.doc.UnconfirmedStart[id]
	now := time.Now()
	actNow := now
	if clock != nil {
		actNow = clock()
	}
	skip, _, _ = b.candidateSkipLocked(id, row, e, known, conn, now, actNow, true, unconf)
	return cloneTurn(e), known, skip
}

func (b *Ledger) retryLocked(key recoveryKey, look TurnLook, conn time.Time, base, most time.Duration) {
	r := b.retry[key]
	if r.look != look || !r.conn.Equal(conn) {
		r = retry{look: look, conn: conn}
	}
	r.n++
	r.at = time.Now().Add(taskapp.TurnRetryBackoff(r.n, base, most))
	b.retry[key] = r
}

// FinishCandidate records the looked-at row when the turn is no longer owed, otherwise backs the retry off.
func (b *Ledger) FinishCandidate(id string, row proto.Session, conn time.Time, looked bool, base, most time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e := b.doc.Turns[id]
	key := recoveryKey{Todo: id, Machine: row.MachineID, Session: row.SessionID}
	if looked && !e.Owed() {
		b.looked[key] = LookOf(row)
		delete(b.retry, key)
		return
	}
	b.retryLocked(key, LookOf(row), conn, base, most)
}

// Retry records a failed candidate look's backoff.
func (b *Ledger) Retry(id string, row proto.Session, conn time.Time, base, most time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.retryLocked(recoveryKey{Todo: id, Machine: row.MachineID, Session: row.SessionID}, LookOf(row), conn, base, most)
}

// MarkRoundStarted keeps the first round start of a supervised task and a later start after recovery or a taken-back
// stop. It loads and writes once.
func (b *Ledger) MarkRoundStarted(ctx context.Context, id string, supervised bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	loaded := supervised && b.loadLocked(ctx, true)
	at, kept := b.doc.Started[id]
	e := b.doc.Turns[id]
	if loaded && (!kept || b.doc.ResumedRecovered[id].Equal(at) || e.Signal != nil && e.Signal.TakenBack && !e.Work.Before(at)) {
		roundbind.KeepLater(&b.doc.Started, id, time.Now().UTC())
		_ = b.saveLocked(ctx)
	}
}

// ResumedPrecheck performs the first locked section of recoverUnjudgedResumed and returns the resumed-at time, the
// classification and the turn's original work.
func (b *Ledger) ResumedPrecheck(ctx context.Context, r Round, forAccept bool) (time.Time, int, time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	resumedAt := b.resumedAtLocked(r)
	e, known := b.doc.Turns[r.id]
	loaded := b.loadLocked(ctx, true)
	pre, work := roundbind.ClassifyResumedPrecheck(loaded, !resumedAt.IsZero(), forAccept,
		b.doc.ResumedRecovered[r.id].Equal(resumedAt), b.gate.Has(r.id), known, e.JudgeFailures > 0,
		e.DeferredAction() != nil, e.State == Done, e.Judged != nil, e.JudgedAt(), resumedAt), e.Work
	return resumedAt, pre, work
}

// ResumedProbeDue reports whether the resumed probe is not already seen and not in retry backoff; forAccept ignores the
// backoff skip.
func (b *Ledger) ResumedProbeDue(id string, resumedAt time.Time, row proto.Session, conn time.Time, gen uint64, forAccept bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	key := recoveryKey{Todo: id, Machine: row.MachineID, Session: row.SessionID}
	r, waits := b.retry[key]
	skip := !forAccept && (b.proofs.ResumedSeen(id, resumedAt, row, conn, gen) ||
		waits && r.look == LookOf(row) && r.conn.Equal(conn) && time.Now().Before(r.at))
	return !skip
}

// SaveResumed records the resumed proof in memory only.
func (b *Ledger) SaveResumed(id string, resumedAt time.Time, row proto.Session, conn time.Time, gen uint64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.proofs.SaveResumed(id, resumedAt, row, conn, gen)
}

// MarkRecovered persists the resumed-recovered time once when it changed.
func (b *Ledger) MarkRecovered(ctx context.Context, id string, resumedAt time.Time) {
	roundbind.SaveTimeFlag(&b.mu, &b.doc.ResumedRecovered, id, resumedAt,
		func() bool { return b.loadLocked(ctx, true) }, func() { _ = b.saveLocked(ctx) })
}

// Unconfirmed returns the stored unconfirmed start key for id.
func (b *Ledger) Unconfirmed(ctx context.Context, id string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return roundbind.AccessStringFlag(b.loadLocked(ctx, true), false, &b.doc.UnconfirmedStart, id, "", false, nil)
}

// RecordUnconfirmed stores key as the unconfirmed start for id.
func (b *Ledger) RecordUnconfirmed(ctx context.Context, id, key string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return roundbind.AccessStringFlag(b.loadLocked(ctx, true), true, &b.doc.UnconfirmedStart, id, key, true, func() { _ = b.saveLocked(ctx) })
}

// ClearUnconfirmed clears the unconfirmed start for id when it matches key.
func (b *Ledger) ClearUnconfirmed(ctx context.Context, id, key string) (string, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return roundbind.AccessStringFlag(b.loadLocked(ctx, true), true, &b.doc.UnconfirmedStart, id, key, false, func() { _ = b.saveLocked(ctx) })
}

// ReviewUnconfirmed reports whether id has an unconfirmed start without loading the ledger.
func (b *Ledger) ReviewUnconfirmed(id string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, ok := b.doc.UnconfirmedStart[id]
	return ok
}

// RunStoppedRecovery runs work under the per-task recovering ownership and the recovery gate when not busy or stopped;
// the body runs outside the ledger lock and the ownership is released afterwards.
func (b *Ledger) RunStoppedRecovery(id string, work func()) {
	b.mu.Lock()
	entered := roundbind.TryEnterRecovering(&b.recovering, id, b.gate.Has(id), b.recovery.Enter)
	b.mu.Unlock()
	if !entered {
		return
	}
	defer func() {
		b.mu.Lock()
		delete(b.recovering, id)
		b.mu.Unlock()
		b.recovery.Done()
	}()
	work()
}

// InspectEnd is the single locked section of recoverTurn: it clears/stores the proof of an unclosed or proven-stopped
// interrupted row, completes an unnamed turn and compacts an idle unconfirmed start, and returns the turn snapshot with
// its existence, the unconfirmed key, the ledger Since and the settling mark.
func (b *Ledger) InspectEnd(ctx context.Context, id string, resumed *time.Time, last proto.Session, items []proto.Item, end TurnClose, closed, interrupted bool, conn time.Time, gen uint64) (e TaskTurn, known, unconfirmed bool, since time.Time, settling bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !closed || interrupted && taskapp.ProvenStoppedRow(last) {
		b.proofs.ClearClosed(last.MachineID, last.SessionID)
		if resumed != nil {
			b.proofs.SaveResumed(id, *resumed, last, conn, gen)
		}
		cur, ok := b.doc.Turns[id]
		e, known = cloneTurn(cur), ok
		_, unconfirmed = b.doc.UnconfirmedStart[id]
		return e, known, unconfirmed, time.Time{}, false
	}
	if !interrupted {
		curGen, curConn := b.proofEpochLocked(last.MachineID)
		if curGen == gen && curConn.Equal(conn) {
			b.proofs.NoteProof(last, conn, gen, false, roundbind.RoundEnd(items))
		}
	} else {
		b.proofs.ClearClosed(last.MachineID, last.SessionID)
	}
	cur, ok := b.doc.Turns[id]
	e, known = cloneTurn(cur), ok
	if known && cur.SameUnnamed(last, items, end) {
		cur.Key, cur.Open, cur.Rev = end.Key, taskapp.TurnOpenItemID(items), last.Rev
		b.doc.Turns[id] = cur
		_ = b.saveLocked(ctx)
		e = cloneTurn(cur)
	}
	if uKey, hasUnconf := b.doc.UnconfirmedStart[id]; hasUnconf &&
		roundbind.ClassifyUnconfirmedEnd(uKey, end.Key, true, taskapp.TaskTurnAwaitingAnswer(items),
			known && cur.State != Before && (cur.Of(last, end) || cur.SameUnnamed(last, items, end)), items) == roundbind.UnconfirmedIdleCompaction {
		delete(b.doc.UnconfirmedStart, id)
		_ = b.saveLocked(ctx)
	}
	since = b.doc.Since
	settling = b.gate.Has(id) // the turn on the ledger and the mark are one moment's
	return e, known, unconfirmed, since, settling
}

// SkipRecoveredEnd reports whether an interrupted native end belongs to an earlier round the current link's start
// names. The caller keeps the original roundClosed/roundLink/ClosedEarlier short circuit and only applies this to the
// non-matching candidate path.
func SkipRecoveredEnd(interrupted bool, start roundbind.RoundStart) bool {
	return interrupted && start.Earlier()
}

func turnPtr(e TaskTurn) *TaskTurn {
	cp := cloneTurn(e)
	return &cp
}
