package donealert

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// askedWindow is how long after a conversation pushed what matters itself (notify_user) its own finished push is held.
const askedWindow = 3 * time.Minute

// reportSlack is how long before its turn started a scheduled run or notice may have been sent (the node starts the
// turn after the send is answered, a resumed conversation a little later).
const reportSlack = 2 * time.Minute

// ReportLead is how long after the turn started its send may still be noted (a new conversation is working before
// startConversation returns).
const ReportLead = 30 * time.Second

// reportPruneAfter forgets a report mark older than this; the mark is only meant for the next turn's end.
const reportPruneAfter = time.Hour

// Book owns every piece of finished-turn state and the rules that decide whether a turn is pushed, de-duplicated or
// accounted as a task-notice report: the turn generations (turns), the Stop signatures (sigs), the window in
// which the conversation itself already pushed (asked), and the scheduled-run/task-notice marks (report). The state
// has one lock per group; the groups are never read together inside one critical section, so no cross-lock ordering
// is required beyond the callers' locks. The zero Book is ready to use.
type Book struct {
	turns turns
	sigs  StopSigs

	mu     sync.Mutex
	asked  map[string]time.Time
	report map[string]time.Time
}

// Working records a working state for the turn key.
func (b *Book) Working(key string, now time.Time) { b.turns.Working(key, now) }

// Ended records the turn end and returns its generation.
func (b *Book) Ended(key string, now time.Time, background bool) int {
	return b.turns.Ended(key, now, background)
}

// StartOf returns the followed turn's start, zero when untracked.
func (b *Book) StartOf(key string) time.Time { return b.turns.StartOf(key) }

// SawBackground records background work seen during the turn.
func (b *Book) SawBackground(key string, now time.Time) { b.turns.SawBackground(key, now) }

// HoldIfBackground holds the turn when background work was seen.
func (b *Book) HoldIfBackground(key string) { b.turns.HoldIfBackground(key) }

// Drop forgets the turn when it ended at the given generation and reports its start.
func (b *Book) Drop(key string, gen int) (time.Time, bool) { return b.turns.Drop(key, gen) }

// EndedAt reports when the followed turn ended.
func (b *Book) EndedAt(key string) (time.Time, bool) { return b.turns.EndedAt(key) }

// HandoverSnapshot encodes the turn book for writer-lease handover.
func (b *Book) HandoverSnapshot(now time.Time) ([]byte, error) { return b.turns.HandoverSnapshot(now) }

// HandoverRestore merges a turn handover snapshot.
func (b *Book) HandoverRestore(payload []byte, now time.Time) error {
	return b.turns.HandoverRestore(payload, now)
}

// NoteHook feeds a node hook event to the Stop-signature book.
func (b *Book) NoteHook(machine, sid, event, sig string) {
	b.sigs.NoteHook(machine, sid, event, sig)
}

// FinishedDuplicate reports whether this session's finished push was already sent for the same Stop signature,
// recording the occurrence when it is new.
func (b *Book) FinishedDuplicate(machine string, sess proto.Session) bool {
	return b.sigs.FinishedDuplicate(machine, sess)
}

// StopSigsSnapshot encodes the Stop-signature book for writer-lease handover.
func (b *Book) StopSigsSnapshot() ([]byte, error) {
	return b.sigs.HandoverSnapshot()
}

// RestoreStopSigs merges a handover snapshot into the Stop-signature book.
func (b *Book) RestoreStopSigs(payload []byte) error {
	return b.sigs.HandoverRestore(payload)
}

// NoteAsked records that the conversation pushed what matters itself at now; its finished push is held for
// askedWindow.
func (b *Book) NoteAsked(session string, now time.Time) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.asked == nil {
		b.asked = map[string]time.Time{}
	}
	b.asked[session] = now
}

// askedRecently reports whether the conversation pushed itself within askedWindow of now.
func (b *Book) askedRecently(session string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	at, ok := b.asked[session]
	return ok && now.Sub(at) < askedWindow
}

// SettleTurn is the single finished-turn verdict: it combines the conversation's own-push window with the turn
// generation and the other facts the caller gathered, and advances the turn book exactly as the turn rule did. The
// asked mark and the turn book are separate critical sections, as they were before the groups shared a Book.
func (b *Book) SettleTurn(key, session string, gen int, sess proto.Session, seen, muted bool, now time.Time, hold time.Duration) (Verdict, time.Duration) {
	pushed := b.askedRecently(session, now)
	return b.turns.settle(key, gen, sess, seen, muted, pushed, now, hold)
}

// NoteReportTurn records that a scheduled run or task notice was just sent into session at now; the turn it starts
// is pushed whatever its length. Old marks are pruned.
func (b *Book) NoteReportTurn(session string, now time.Time) {
	if session == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.report == nil {
		b.report = map[string]time.Time{}
	}
	for k, at := range b.report {
		if now.Sub(at) > reportPruneAfter {
			delete(b.report, k)
		}
	}
	b.report[session] = now
}

// ConsumeReportTurn consumes a NoteReportTurn mark for the turn that started at start. A mark made after the turn
// started belongs to the next turn and is kept; a mark older than the slack window is dropped; a zero start or a
// missing mark consumes nothing.
func (b *Book) ConsumeReportTurn(session string, start time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	at, ok := b.report[session]
	switch {
	case !ok || start.IsZero():
		return false
	case at.After(start.Add(ReportLead)):
		return false // sent during this turn: it starts the next one
	case at.Before(start.Add(-reportSlack)):
		delete(b.report, session) // its turn went by unseen
		return false
	}
	delete(b.report, session)
	return true
}
