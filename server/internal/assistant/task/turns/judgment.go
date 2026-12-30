package turns

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/aiwire"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// TaskDoneDeferredRetries is how many judgment passes the supervision sweep makes after the initial pass (which already
// has one inline retry). With the 30-second sweep and taskapp.TurnRetryBackoff's 1m/2m backoff, exhaustion takes about four minutes.
// Four retries absorb short provider and parse failures without leaving a stopped task pending indefinitely or letting
// one turn generate unbounded model calls during a longer outage.
const TaskDoneDeferredRetries = 4

// ErrTaskDoneJudgeExhausted is kept in the judgment's error history once its retries are spent.
var ErrTaskDoneJudgeExhausted = errors.New("judgment service failed")

// TaskDoneRecoveryInterval is how long after a failed judgment pass the turn is judged again.
const TaskDoneRecoveryInterval = 15 * time.Minute

// TurnJudged is the judgment written for a turn: the judge's check, the error when it could not say (the supervisor was
// told unjudged), or why the hub does not judge the task at all (Skip, autoDoneSkip).
type TurnJudged struct {
	RetryAt   time.Time                         `json:"retry_at,omitzero"`
	Deferred  *assistantwire.DeferredTaskAction `json:"deferred,omitempty"`
	Check     TaskDoneCheck                     `json:"check"`
	Run       *db.TodoRun                       `json:"run,omitempty"`
	ReasonKey string                            `json:"reason_key,omitempty"`
	Unlinked  []UnlinkedPane                    `json:"agy_unlinked,omitempty"`
	Err       string                            `json:"err,omitempty"`
	Skip      string                            `json:"skip,omitempty"`
	At        time.Time                         `json:"at"`
	// Outage and Paused are kept of the error beside its words (models.KeepJudgeError).
	Outage *bool     `json:"outage,omitempty"`
	Paused *ai.Pause `json:"paused,omitempty"`
	// Sentinel and Work are the check's sentinelTurn and work.
	Sentinel bool      `json:"sentinel,omitempty"`
	Work     time.Time `json:"work,omitzero"`
	// Owed: what follows the judgment (the task waits for review, its supervisor is told) was not done yet when it was
	// saved. A manager that finds it does that much (Follow).
	Owed bool `json:"owed,omitempty"`
}

// Cause is the error that Err was kept from.
func (j *TurnJudged) Cause() error {
	return models.JudgeError(j.Err, j.Outage, j.Paused, aiwire.ErrNotConfigured, ErrTaskDoneJudgeExhausted)
}

// RebuildCheck is the judgment as it was made, with what its JSON does not keep.
func (j *TurnJudged) RebuildCheck() TaskDoneCheck {
	c := j.Check
	c.Run, c.ReasonKey, c.Unlinked, c.SentinelTurn = j.Run, j.ReasonKey, j.Unlinked, j.Sentinel
	return c
}

// followed is e with nothing owed. The judgment is copied: a turn handed out keeps the one it was read with.
func (e TaskTurn) followed() TaskTurn {
	if e.Owed() {
		j := *e.Judged
		j.Owed, e.Judged = false, &j
	}
	return e
}

// RecordJudgment keeps todo's judgment on the ledger (c; err: the judge could not say; skip: not judged; one turnAgain
// puts back is there, and owes once more) and, unless it closes the task (WouldClose), its round's close in the same
// write (closed; for a Re-check with no turn, the close alone). stored: the store has it; only then may what it causes
// follow, which a supervised task's judgment is saved as owing until it did (Owed).
func (b *Ledger) RecordJudgment(ctx context.Context, todo string, supervised bool, c TaskDoneCheck, err error, skip string) (closed time.Time, stored bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx, true) {
		return closed, false
	}
	owes := skip == "" && !c.WouldClose && supervised
	if e := b.doc.Turns[todo]; b.again[todo] {
		if owes && e.Judged != nil { // put back: what follows is owed once more, for the work as it is now
			j := *e.Judged
			if !e.Work.Equal(c.Work) {
				e.Work, e.RecoveredEndAt = c.Work, time.Time{}
			}
			j.Work, j.Owed, e.Judged = c.Work, true, &j
			b.doc.Turns[todo] = e
			return closed, b.storeLocked(ctx, func(doc TaskTurnsDoc) bool {
				return doc.Turns[todo].Owed() && doc.Turns[todo].JudgedWork().Equal(c.Work)
			})
		}
		return closed, true
	}
	at, closes := time.Now().UTC(), err == nil && skip == "" && !c.WouldClose
	if e, ok := b.doc.Turns[todo]; ok && e.State == Done {
		j := &TurnJudged{Check: cloneCheck(c), Run: c.Run, ReasonKey: c.ReasonKey, Unlinked: c.Unlinked, Skip: skip, At: at, Sentinel: c.SentinelTurn, Work: cmp.Or(c.Work, e.Work), Owed: owes}
		if err != nil {
			j.Err, j.Outage, j.Paused = models.KeepJudgeError(err)
			if c.Verdict != VerdictNeedsUser && skip == "" {
				j.RetryAt = j.At.Add(TaskDoneRecoveryInterval)
			}
		}
		e.Judged = j
		b.doc.Turns[todo] = e
	} else if !closes {
		return closed, true
	}
	if closes {
		closed = at
		roundbind.CloseRound(&b.doc.RoundsClosed, todo, at)
		delete(b.doc.Started, todo) // the next start opens the next stretch (MarkRoundStarted)
	}
	if !b.storeLocked(ctx, func(doc TaskTurnsDoc) bool {
		j := doc.Turns[todo].Judged
		return j != nil && j.At.Equal(at) || doc.RoundsClosed[todo].Equal(at)
	}) {
		return time.Time{}, false
	}
	if skip == "" {
		models.MarkJudgeSaved(ctx)
	}
	return closed, true
}

// DiscardJudgment invalidates a verdict of work superseded by new work or a changed runtime. Other judgments keep
// their existing replay behavior.
func (b *Ledger) DiscardJudgment(ctx context.Context, todo string, work time.Time, deferredOnly bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx, true) {
		return
	}
	if e, ok := b.doc.Turns[todo]; ok && e.State == Done &&
		(!deferredOnly && e.Work.Equal(work) || deferredOnly && e.DeferredAction() != nil) {
		e.Judged = nil
		if e.Signal != nil && e.Signal.Kind == supervisequeue.SigReview {
			e.Signal = nil
		}
		b.doc.Turns[todo] = e
		key := recoveryKey{Todo: todo, Machine: e.Machine, Session: e.Session}
		delete(b.looked, key)
		delete(b.retry, key)
		delete(b.tries, todo)
		_ = b.saveLocked(ctx)
	}
}

// DeferJudgment records a failed supervised judgment on its durable turn and keeps the turn unjudged while a deferred
// retry remains. A successful later pass overwrites this state with its verdict. A new turn starts at zero. Stopped for
// good, no failure is counted and the judgment is left to the next service.
func (b *Ledger) DeferJudgment(ctx context.Context, id string, supervised bool, work time.Time, judgeErr error) (deferred bool, err error) {
	if errors.Is(judgeErr, db.ErrWriterLeaseLost) && !b.gate.Stopped() {
		return true, nil
	}
	if !supervised || judgeErr == nil || ai.IsPaused(judgeErr) || ai.IsNotConfigured(judgeErr) {
		return false, judgeErr
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.gate.Stopped() {
		return true, nil
	} else if !b.loadLocked(ctx, true) {
		return false, judgeErr
	}
	e, ok := b.doc.Turns[id]
	if !ok || e.State != Done || e.Judged != nil || !e.Work.Equal(work) {
		return false, judgeErr
	}
	e.JudgeFailures++
	e.JudgeError = textfmt.Clip(textfmt.OneLine(judgeErr.Error()), 300)
	b.doc.Turns[id] = e
	saveErr := b.saveLocked(ctx)
	if e.JudgeFailures > TaskDoneDeferredRetries {
		return false, fmt.Errorf("%w after %d deferred retries: %w", ErrTaskDoneJudgeExhausted, TaskDoneDeferredRetries, judgeErr)
	}
	if saveErr != nil {
		// The turn was already read from the durable ledger. Keep this pass's count in memory rather than wake the
		// supervisor merely because persisting its retry budget failed; the next successful write includes it.
		b.logf("task %s: done judge retry %d/%d kept in memory: %v", id, e.JudgeFailures, TaskDoneDeferredRetries, saveErr)
	}
	b.logf("task %s: done judge: %v (deferred retry %d/%d)", id, judgeErr, e.JudgeFailures, TaskDoneDeferredRetries)
	return true, nil
}

// DeferProbe moves only the retry time of the same judgment a failed probe was made for; a replacement or a stopped
// service leaves the ledger untouched.
func (b *Ledger) DeferProbe(ctx context.Context, id string, expected TaskTurn) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.doc.Turns[id]
	if !ok || e.Judged != expected.judgedRef || b.gate.Stopped() {
		return
	}
	j := cloneJudgment(e.Judged)
	j.RetryAt = time.Now().UTC().Add(TaskDoneRecoveryInterval)
	e.Judged = j
	b.doc.Turns[id] = e
	_ = b.saveLocked(ctx)
}

// JudgmentCurrent reports whether the turn's stored judgment is exactly the snapshot's and still for the same work,
// machine, session and turn key. The service has already checked the run, permissions and review state.
func (b *Ledger) JudgmentCurrent(ctx context.Context, id string, expected TaskTurn) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx, true) {
		return false
	}
	e, ok := b.doc.Turns[id]
	return ok && e.Judged == expected.judgedRef && e.Work.Equal(expected.Work) &&
		e.Machine == expected.Machine && e.Session == expected.Session && e.Key == expected.Key
}

// JudgmentFollowed keeps on the ledger that what follows todo's judgment is done: the one made at at (zero: the one
// there).
func (b *Ledger) JudgmentFollowed(ctx context.Context, todo string, at time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx, true) {
		return false
	}
	e, ok := b.doc.Turns[todo]
	if !ok || !e.Owed() || !at.IsZero() && !e.Judged.At.Equal(at) {
		return true
	}
	b.doc.Turns[todo] = e.followed()
	return b.saveLocked(ctx) == nil
}

// Reapply marks id's judgment as being put back for applyTaskDone, runs apply without the ledger lock, and clears the
// mark afterwards. unstored: the ledger could not note that what follows is owed once more.
func (b *Ledger) Reapply(id string, apply func() bool) bool {
	b.mu.Lock()
	b.again[id] = true
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(b.again, id)
		b.mu.Unlock()
	}()
	return apply()
}

// Follow registers that todo's owed judgment is being followed, runs tell outside the lock, and removes the mark only
// when tell succeeded and the ledger did not hold the signal back.
func (b *Ledger) Follow(id string, tell func() bool) bool {
	b.mu.Lock()
	if b.doc.Turns[id].Owed() {
		b.unnoted[id] = false
	}
	b.mu.Unlock()
	followed := tell()
	b.mu.Lock()
	followed = followed && !b.unnoted[id]
	delete(b.unnoted, id)
	b.mu.Unlock()
	return followed
}

// ResumeAttempt reads the judging mark and the unfinished-judgment tries under one lock, incrementing the try count
// only when no judgment is in progress and this is not a service retry.
func (b *Ledger) ResumeAttempt(id string, serviceRetry bool) (judging bool, tries int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	judging = b.gate.Has(id)
	if !judging && !serviceRetry {
		b.tries[id]++
	}
	return judging, b.tries[id]
}

// AdvanceWork records work on the same keyed turn after the task lock released: a replacement or equal work is left
// alone. It resets the recovery end and the judgment failure budget. No extra load is done.
func (b *Ledger) AdvanceWork(ctx context.Context, id string, e TaskTurn, work time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	cur, ok := b.doc.Turns[id]
	if ok && cur.Key == e.Key && cur.Session == e.Session && !cur.Work.Equal(work) {
		cur.Work, cur.RecoveredEndAt = work.UTC(), time.Time{}
		cur.JudgeFailures, cur.JudgeError = 0, "" // a new stretch gets the full service-failure retry budget
		b.doc.Turns[id] = cur
		_ = b.saveLocked(ctx)
	}
}

// SaveDeferred records the deferred result action c describes for the current work of todo.
func (b *Ledger) SaveDeferred(ctx context.Context, todo string, work time.Time, c TaskDoneCheck, action assistantwire.DeferredTaskAction) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx, true) {
		return false
	}
	e, ok := b.doc.Turns[todo]
	if !ok || e.State != Done || !e.Work.Equal(work) {
		return false
	}
	if e.DeferredAction() != nil {
		return true // re-entry for the same work preserves its original receipt
	}
	if e.Signal != nil && e.Signal.Kind == supervisequeue.SigReview {
		return false // the review for this work is already in the delivery path
	}
	e.Signal = nil
	e.Judged = &TurnJudged{Check: cloneCheck(c), Run: c.Run, ReasonKey: c.ReasonKey, Unlinked: c.Unlinked, At: time.Now().UTC(), Deferred: &action}
	e.JudgeFailures, e.JudgeError = 0, ""
	b.doc.Turns[todo] = e
	key := recoveryKey{Todo: todo, Machine: e.Machine, Session: e.Session}
	delete(b.looked, key)
	delete(b.retry, key)
	_ = b.saveLocked(ctx)
	return true
}

// ReplaceDeferred replaces the deferred action of the exact judgment snapshot (or the notice when there is none) and
// returns the new turn snapshot. A changed judgment object, work or signal object is a stale replacement. A failed save
// restores e and returns the original error.
func (b *Ledger) ReplaceDeferred(ctx context.Context, id string, expected TaskTurn, d assistantwire.DeferredTaskAction, retry bool) (TaskTurn, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.doc.Turns[id]
	if !ok || e.Judged != expected.judgedRef || !e.Work.Equal(expected.Work) ||
		(e.DeferredAction() == nil && e.Signal != expected.signalRef) {
		return TaskTurn{}, taskapp.ErrTaskResultChanged
	}
	next := e
	j := cloneJudgment(e.Judged)
	j.Deferred = &d
	next.Judged = j
	if retry {
		next.Signal = nil
	}
	b.doc.Turns[id] = next
	if err := b.saveLocked(ctx); err != nil {
		b.doc.Turns[id] = e
		return TaskTurn{}, err
	}
	if retry {
		key := recoveryKey{Todo: id, Machine: e.Machine, Session: e.Session}
		delete(b.looked, key)
		delete(b.retry, key)
	}
	out, _ := b.snapshot(id)
	return out, nil
}
