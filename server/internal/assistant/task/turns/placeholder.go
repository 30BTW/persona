package turns

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/proto"
)

// PlaceholderStreak is kept on the latest turn: how many consecutive placeholder turns its session ended, how many
// resumes were consumed in the streak, since when, and whether the supervisor was told that recovery did not help.
type PlaceholderStreak struct {
	Since       time.Time `json:"since"`
	Count       int       `json:"count"`
	Resumes     int       `json:"resumes"`
	Exhausted   bool      `json:"exhausted,omitempty"`
	Unresumable bool      `json:"unresumable,omitempty"`
}

// placeholderFailKey keys consecutive transient send failures for one exact placeholder turn.
type placeholderFailKey struct {
	Todo, Machine, Session, Key string
}

// nextPlaceholderStreak computes the prospective streak for a new placeholder turn ending at end on row, continuing prev
// when prev is the same session's previous placeholder turn of the same opening of the task (reopened bounds it).
func nextPlaceholderStreak(reopened *time.Time, prev TaskTurn, row proto.Session, end time.Time) *PlaceholderStreak {
	next := &PlaceholderStreak{Since: end, Count: 1}
	old := prev.Placeholder
	if old != nil && prev.State == Placeholder && prev.Machine == row.MachineID && prev.Session == row.SessionID &&
		(reopened == nil || !old.Since.Before(*reopened)) {
		next.Since = old.Since
		next.Count = old.Count + 1
		next.Resumes = old.Resumes
		next.Exhausted = old.Exhausted
		next.Unresumable = old.Unresumable
	}
	return next
}

// ClearPlaceholder drops the transient failure counts for todo and invalidates its placeholder-only streak. When
// removeEntry is true the turn is removed (task closed, cancelled, accepted or deleted); otherwise it is demoted to
// Before with its streak, signal and proof cleared so the old turn is neither resumed nor counted toward a new streak.
func (b *Ledger) ClearPlaceholder(ctx context.Context, todo string, removeEntry bool) {
	if todo == "" {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	for k := range b.placeholderFails {
		if k.Todo == todo {
			delete(b.placeholderFails, k)
		}
	}
	if !b.loadLocked(ctx, false) {
		return
	}
	e, ok := b.doc.Turns[todo]
	if !ok || (e.State != Placeholder && e.Placeholder == nil) {
		return
	}
	if removeEntry {
		delete(b.doc.Turns, todo)
		b.proofs.ClearClosed(e.Machine, e.Session)
	} else {
		e.State = Before
		e.Placeholder = nil
		e.Signal = nil
		b.doc.Turns[todo] = e
	}
	_ = b.saveLocked(ctx)
}

// CheckPlaceholder is the locked first section of a placeholder turn: a matching current turn is taken (taken true)
// and no new streak is computed; otherwise the prospective streak for this row is returned. loaded false means the
// ledger could not be read and the caller falls through.
func (b *Ledger) CheckPlaceholder(ctx context.Context, id string, reopened *time.Time, last proto.Session, items []proto.Item, end TurnClose) (cur TaskTurn, streak *PlaceholderStreak, taken, loaded bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx, true) {
		return TaskTurn{}, nil, false, false
	}
	haveCur := false
	if c, ok := b.doc.Turns[id]; ok {
		cur = cloneTurn(c)
		haveCur = true
	}
	if haveCur && cur.State != Before && (cur.Of(last, end) || cur.SameUnnamed(last, items, end)) {
		return cur, nil, true, true
	}
	return cur, nextPlaceholderStreak(reopened, cur, last, end.At), false, true
}

// CommitPlaceholder records a placeholder turn and its streak atomically. If this exact turn was already taken up
// concurrently it returns the existing snapshot and again true; the review projection runs at the original point before
// the new entry is written.
func (b *Ledger) CommitPlaceholder(ctx context.Context, id string, last proto.Session, items []proto.Item, end TurnClose, since time.Time, streak *PlaceholderStreak, project func(TurnClose, string)) (TaskTurn, bool) {
	fresh := TaskTurn{
		Machine: last.MachineID,
		Session: last.SessionID,
		Key:     end.Key,
		Open:    taskapp.TurnOpenItemID(items),
		Rev:     last.Rev,
		Seen:    last.UpdatedAt.UTC(),
		State:   Placeholder,
		Work:    since.UTC(),
		At:      time.Now().UTC(),
		Placeholder: &PlaceholderStreak{
			Since:       streak.Since,
			Count:       streak.Count,
			Resumes:     streak.Resumes,
			Exhausted:   streak.Exhausted,
			Unresumable: streak.Unresumable,
		},
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.loadLocked(ctx, true) {
		return fresh, false
	}
	if cur, ok := b.doc.Turns[id]; ok && cur.State != Before && (cur.Of(last, end) || cur.SameUnnamed(last, items, end)) {
		return cloneTurn(cur), true
	}
	if project != nil {
		project(end, Placeholder)
	}
	b.doc.Turns[id] = fresh
	delete(b.tries, id)
	for k := range b.placeholderFails {
		if k.Todo == id {
			delete(b.placeholderFails, k)
		}
	}
	_ = b.saveLocked(ctx)
	return cloneTurn(fresh), false
}

// CountPlaceholderFailure increments the transient failure count for the exact turn key and returns the new count.
func (b *Ledger) CountPlaceholderFailure(todo, machine, session, key string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.placeholderFails == nil {
		b.placeholderFails = map[placeholderFailKey]int{}
	}
	k := placeholderFailKey{Todo: todo, Machine: machine, Session: session, Key: key}
	b.placeholderFails[k]++
	return b.placeholderFails[k]
}
