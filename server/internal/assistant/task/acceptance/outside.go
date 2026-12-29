package acceptance

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

var (
	ErrOutsideNotFound = errors.New("decision not found")
	ErrOutsideClosed   = errors.New("the decision is already answered")
	ErrOutsideStore    = errors.New("the decision could not be saved")
	ErrOutsideRef      = errors.New("ref already names a different decision")
)

// OutsideTaskPrefix begins the id of every to-do that shows an outside decision.
const OutsideTaskPrefix = "todo_od_"

// An outside decision is asked by a script or an extension through the card of a to-do of its own. Its durable record
// lies beside that to-do's round and is saved with it, so replacing the card cannot erase an answer the caller has not
// polled yet.
type OutsideDecision struct {
	Action      *OutsideAction `json:"action,omitempty"`
	ID          string         `json:"id"`
	Caller      string         `json:"caller"`
	Ref         string         `json:"ref,omitempty"`
	Fingerprint string         `json:"fingerprint"`
	TodoID      string         `json:"todo_id,omitempty"`
	AskTodoID   string         `json:"ask_todo_id"`
	SourceKind  string         `json:"source_kind"`
	SourceName  string         `json:"source_name"`
	Ask         Ask            `json:"ask"`
}

// OutsideAction is the to-do change that approving the decision makes.
type OutsideAction struct {
	Target   string                      `json:"target"`
	Priority string                      `json:"priority"`
	Digest   string                      `json:"digest"`
	Receipt  assistantwire.ActionReceipt `json:"receipt"`
}

type outsideActionStore interface {
	SaveOutsideAction(context.Context, db.OutsideActionWrite, any, any) (*db.TodoRow, error)
}

// TakesActions says that the store can make an approved change with the answer. Without it no action is asked.
func (b *Book) TakesActions() bool {
	_, ok := b.host.Settings().(outsideActionStore)
	return ok
}

// OutsideBacking opens the to-do that shows a new outside decision.
type OutsideBacking interface {
	// Open makes the to-do and returns the complete decision asked on it.
	Open(ctx context.Context) (OutsideDecision, error)
	// Remove takes the to-do away again: the decision could not be saved.
	Remove(ctx context.Context, rec *OutsideDecision)
}

// RaiseOutside asks caller's decision, or returns the one its ref already names (raised false), which does not depend
// on the later state of any to-do: a caller recovers its id after a lost response. The same ref with another
// fingerprint is ErrOutsideRef. Raises go one at a time, the check of the ref and the opening of the to-do included.
func (b *Book) RaiseOutside(ctx context.Context, caller, ref, fingerprint string, backing OutsideBacking) (_ OutsideDecision, raised bool, _ error) {
	b.raising.Lock()
	defer b.raising.Unlock()
	if rec, err := b.outsideByRef(ctx, caller, ref, fingerprint); err != nil || rec.ID != "" {
		return rec, false, err
	}
	rec, err := backing.Open(ctx)
	if err != nil {
		return OutsideDecision{}, false, err
	}
	stored, err := b.addOutside(ctx, rec)
	if err != nil {
		backing.Remove(ctx, &rec)
		return OutsideDecision{}, false, err
	}
	return stored, true, nil
}

func (b *Book) outsideByRef(ctx context.Context, caller, ref, fingerprint string) (OutsideDecision, error) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return OutsideDecision{}, ErrStore
	}
	for _, rec := range b.outside {
		if ref == "" || rec.Caller != caller || rec.Ref != ref {
			continue
		}
		if rec.Fingerprint != fingerprint {
			return OutsideDecision{}, ErrOutsideRef
		}
		return rec.clone(), nil
	}
	return OutsideDecision{}, nil
}

func (b *Book) addOutside(ctx context.Context, rec OutsideDecision) (OutsideDecision, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.asks[rec.AskTodoID], b.outside[rec.ID] = new(rec.Ask.clone()), new(rec.clone())
	if err := b.write(ctx, rec.ID, true, false); err != nil {
		delete(b.asks, rec.AskTodoID)
		delete(b.outside, rec.ID)
		return OutsideDecision{}, errors.Join(ErrOutsideStore, err)
	}
	return b.outside[rec.ID].clone(), nil
}

// OutsideFor is caller's decision id.
func (b *Book) OutsideFor(ctx context.Context, caller, id string) (OutsideDecision, error) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return OutsideDecision{}, ErrStore
	}
	rec := b.outside[id]
	if rec == nil || rec.Caller != caller {
		return OutsideDecision{}, ErrOutsideNotFound
	}
	return rec.clone(), nil
}

// WithdrawOutside takes caller's decision id back, in its to-do's turn, so that it fences the owner's answer. Repeating
// it changes nothing (withdrawn false); an answered decision is ErrOutsideClosed, so a lost response cannot erase the
// answer the caller polls.
func (b *Book) WithdrawOutside(ctx context.Context, caller, id string) (_ OutsideDecision, withdrawn bool, _ error) {
	b.raising.Lock()
	defer b.raising.Unlock()
	rec, err := b.OutsideFor(ctx, caller, id)
	if err != nil {
		return rec, false, err
	}
	turn := b.turns.Begin(rec.AskTodoID)
	defer turn.End()
	b.mu.Lock()
	defer b.mu.Unlock()
	cur := b.outside[id]
	switch {
	case cur == nil || cur.Caller != caller:
		return OutsideDecision{}, false, ErrOutsideNotFound
	case !cur.Ask.WithdrawnAt.IsZero():
		return cur.clone(), false, nil
	case !cur.Ask.AcceptedAt.IsZero():
		return OutsideDecision{}, false, ErrOutsideClosed
	}
	a := &cur.Ask // its card may be gone; the record is what the caller polls
	if live := b.round(cur.AskTodoID, cur.Ask.AskedAt); live != nil && live.OutsideID == id {
		a = live
	}
	was, now := *a, time.Now().UTC()
	a.AcceptedAt, a.WithdrawnAt = now, now
	if err := b.write(ctx, id, false, false); err != nil {
		*a = was
		return OutsideDecision{}, false, errors.Join(ErrOutsideStore, err)
	}
	return b.outside[id].clone(), true, nil
}

// AnswerOutside records answer to the outside decision asked at on task, the owner's or, byDefault, the one its passed
// deadline gives it. ok is false when it no longer waits, or has no default. The caller has the task's turn. It returns
// the round and the record the caller polls.
func (b *Book) AnswerOutside(ctx context.Context, task string, asked time.Time, answer assistantwire.OutsideDecisionAnswer, byDefault bool) (_ Ask, _ OutsideDecision, ok bool, _ error) {
	defer b.mu.Unlock()
	if !b.lock(ctx) {
		return Ask{}, OutsideDecision{}, false, ErrStore
	}
	now := time.Now().UTC()
	a := b.round(task, asked)
	if a == nil || a.OutsideID == "" || !a.AcceptedAt.IsZero() ||
		byDefault && !(a.DefaultAllowed && a.Reversible && !NeverDefault(a.WhyOwner) && !a.Deadline.IsZero() && a.DueAt.IsZero() && !now.Before(a.Deadline)) {
		return Ask{}, OutsideDecision{}, false, nil
	}
	was := *a
	answer.AnsweredAt, answer.AnsweredBy = now, assistantwire.OutsideAnswerOwner
	if byDefault {
		answer.AnsweredBy = assistantwire.OutsideAnswerDefault
	}
	for _, option := range a.Options {
		if option.Label == answer.Option {
			answer.OptionID = assistantwire.OutsideDecisionOptionID(option.ID)
			break
		}
	}
	a.OutsideAnswer, a.Response = &answer, answer.Response
	if answer.Response == "explain_first" { // it stays open
		if !a.Deadline.IsZero() && a.DueAt.IsZero() {
			a.DueAt = now // an explanation was asked for: no default meanwhile
		}
	} else {
		a.AcceptedAt, a.Chosen = now, ""
		if answer.Option != "" && answer.Option != a.Recommend {
			a.Chosen = answer.Option
		}
		if byDefault {
			a.ByDefault, a.DueAt = true, now
		}
	}
	if err := b.write(ctx, a.OutsideID, false, false); err != nil {
		*a = was
		return Ask{}, OutsideDecision{}, false, unsaved(err)
	}
	var rec OutsideDecision
	if stored := b.outside[a.OutsideID]; stored != nil {
		rec = stored.clone()
	}
	return a.clone(), rec, true, nil
}

// outsideWaits says that a is an outside decision nobody answered or withdrew.
func (a *Ask) outsideWaits() bool {
	return a != nil && a.OutsideID != "" && a.AcceptedAt.IsZero() && a.WithdrawnAt.IsZero()
}

// OutsideWaits says that task shows an outside decision its caller still waits for.
func (b *Book) OutsideWaits(task string) bool {
	defer b.mu.Unlock()
	b.lock(context.Background())
	return b.asks[task].outsideWaits()
}

// A closing is the owner's close of a to-do that shows an outside decision: the decision is withdrawn when the close is
// written and waits again when the close is undone. Until End, no answer to it and no raise goes ahead. The zero
// closing is of a to-do that shows none.
type OutsideClosing struct {
	book  *Book
	turn  *Turn
	task  string
	saved bool
	// before and after are the decision as it waited and as it was withdrawn.
	before, after OutsideDecision
}

// CloseOutside begins the owner's close of task. It changes nothing by itself: a close that is refused never withdraws
// the decision.
func (b *Book) CloseOutside(ctx context.Context, task string) (*OutsideClosing, error) {
	if a, readable, _ := b.Read(task); readable && !a.outsideWaits() || !readable && !strings.HasPrefix(task, OutsideTaskPrefix) {
		return &OutsideClosing{}, nil
	}
	b.raising.Lock()
	c := &OutsideClosing{book: b, turn: b.turns.Begin(task), task: task}
	b.mu.Lock()
	readable := b.load(ctx)
	waits := readable && b.asks[task].outsideWaits()
	b.mu.Unlock()
	if !waits {
		c.End()
		if !readable {
			return nil, ErrStore
		}
		return &OutsideClosing{}, nil
	}
	return c, nil
}

// Pending says that the close is still to take a decision back.
func (c *OutsideClosing) Pending() bool { return c != nil && c.book != nil && !c.saved }

// Withdraw takes the decision back with the close.
func (c *OutsideClosing) Withdraw(ctx context.Context) error {
	if !c.Pending() {
		return nil
	}
	b := c.book
	b.mu.Lock()
	defer b.mu.Unlock()
	a := b.asks[c.task]
	if !a.outsideWaits() {
		return nil
	}
	was, now := *a, time.Now().UTC()
	before := OutsideDecision{ID: a.OutsideID, AskTodoID: c.task} // a card without a record is closed the same
	if rec := b.outside[a.OutsideID]; rec != nil {
		before = rec.clone()
	}
	before.Ask = was.clone()
	a.AcceptedAt, a.WithdrawnAt = now, now
	if err := b.write(ctx, before.ID, false, false); err != nil {
		*a = was
		return errors.Join(ErrOutsideStore, err)
	}
	c.before, c.after, c.saved = before, before, true
	c.after.Ask = a.clone()
	return nil
}

// Undo makes the decision wait again: the close was undone.
func (c *OutsideClosing) Undo(ctx context.Context) {
	if c == nil || !c.saved {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	b := c.book
	b.mu.Lock()
	defer b.mu.Unlock()
	c.saved = false
	if a := b.round(c.task, c.before.Ask.AskedAt); a != nil && a.OutsideID == c.before.ID {
		*a = c.before.Ask.clone()
		if b.outside[c.before.ID] != nil {
			b.outside[c.before.ID] = &c.before
		}
		if err := b.write(ctx, c.before.ID, false, true); err != nil {
			b.logf("outside decision %s: rollback: %v", c.before.ID, err)
		}
	}
}

// End lets answers and raises go ahead again.
func (c *OutsideClosing) End() {
	if c == nil || c.turn == nil {
		return
	}
	c.turn.End()
	c.turn = nil
	c.book.raising.Unlock()
}

// Withdrawn is the decision the close took back, for its cards and its caller to be told; ok is false when none was.
func (c *OutsideClosing) Withdrawn() (rec OutsideDecision, ok bool) {
	if c == nil || !c.saved {
		return OutsideDecision{}, false
	}
	return c.after, true
}
