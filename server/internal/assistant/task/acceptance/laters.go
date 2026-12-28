package acceptance

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

// Waiting is what of a task waits for the owner: its review (nil: none) and its open ask's time (zero: none).
type Waiting struct {
	task   string
	review *projection.DecisionReview
	asked  time.Time
}

// NewWaiting is task's review and open ask, as the caller read them.
func NewWaiting(task string, review *projection.DecisionReview, asked time.Time) Waiting {
	return Waiting{task: task, review: review, asked: asked}
}

// round names the open ask itself when there is one. Older reviews may only have a note. Zero: nothing to put off.
func (w Waiting) round(d dismissal) time.Time {
	switch {
	case d.hides(w.review):
		return time.Time{}
	case !w.asked.IsZero():
		return w.asked
	case w.review != nil:
		return w.review.ReviewAt
	}
	return time.Time{}
}

// Show tells each of rows' review with its Don't handle receipt, and what puts it off at now, all as of one moment.
func (b *Dismissals) Show(ctx context.Context, rows []Waiting, now time.Time, show func(i int, review *projection.DecisionReview, later *assistantwire.TodoDecisionLater)) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.load(ctx); err != nil {
		return err
	}
	if err := b.loadLaters(ctx); err != nil {
		return err
	}
	for i, w := range rows {
		d := b.byTask[w.task]
		var review *projection.DecisionReview
		if w.review != nil {
			review = &projection.DecisionReview{ReviewAt: w.review.ReviewAt}
			if d.hides(w.review) {
				review.DismissalID = d.DismissalID
			}
		}
		var put *assistantwire.TodoDecisionLater
		if later := b.laters[w.task]; later.LaterUntil.After(now) && later.RoundAt.Equal(w.round(d)) {
			put = &later
		}
		if review != nil || put != nil {
			show(i, review, put)
		}
	}
	return nil
}

// PutOff keeps the owner's Later on the round asked at. changed is false when it was put off already: the same receipt.
func (b *Dismissals) PutOff(ctx context.Context, turn *Turn, w Waiting, asked, now time.Time) (_ assistantwire.TodoDecisionLater, changed bool, _ error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	old, active, err := b.putOff(ctx, turn.task, w, asked, now)
	if err != nil || active {
		return old, false, err
	}
	next := assistantwire.TodoDecisionLater{RoundAt: asked, LaterUntil: now.Add(laterFor),
		Receipt: assistantwire.DecisionLaterReceipt("later_" + randomID())}
	if err := b.saveLater(ctx, turn.task, &next, now); err != nil {
		return assistantwire.TodoDecisionLater{}, false, err
	}
	return next, true, nil
}

// BringBack takes the Later with receipt back; changed is false when nothing puts the round off any more.
func (b *Dismissals) BringBack(ctx context.Context, turn *Turn, w Waiting, asked time.Time, receipt assistantwire.DecisionLaterReceipt, now time.Time) (changed bool, _ error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	old, active, err := b.putOff(ctx, turn.task, w, asked, now)
	if err != nil || !active {
		return false, err
	}
	if old.Receipt != receipt {
		return false, ErrReviewChanged
	}
	if err := b.saveLater(ctx, turn.task, nil, now); err != nil {
		return false, err
	}
	return true, nil
}

// putOff is the Later on w's round while it holds. ErrReviewChanged: asked is not that round.
func (b *Dismissals) putOff(ctx context.Context, task string, w Waiting, asked, now time.Time) (assistantwire.TodoDecisionLater, bool, error) {
	var none assistantwire.TodoDecisionLater
	if err := b.load(ctx); err != nil {
		return none, false, err
	}
	if err := b.loadLaters(ctx); err != nil {
		return none, false, err
	}
	round := w.round(b.byTask[task])
	if round.IsZero() || !round.Equal(asked) {
		return none, false, ErrReviewChanged
	}
	if old := b.laters[task]; old.RoundAt.Equal(round) && old.LaterUntil.After(now) {
		return old, true, nil
	}
	return none, false, nil
}

// saveLater writes the laters that still hold, with next as task's (nil: none), and publishes them once stored. The
// store itself enforces this manager's writer lease.
func (b *Dismissals) saveLater(ctx context.Context, task string, next *assistantwire.TodoDecisionLater, now time.Time) error {
	st := b.store()
	if st == nil {
		return ErrStore
	}
	rows := make(map[string]assistantwire.TodoDecisionLater, len(b.laters)+1)
	for id, later := range b.laters {
		if id != task && later.LaterUntil.After(now) {
			rows[id] = later
		}
	}
	if next != nil {
		rows[task] = *next
	}
	if err := st.PutSetting(ctx, latersKey, rows); err != nil {
		return ErrStore
	}
	b.laters = rows
	return nil
}
