package acceptance

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

const (
	dismissalsKey = "assistant.task_review_dismissals"
	latersKey     = "assistant.task_decision_laters"
	laterFor      = 2 * time.Hour
)

var (
	// ErrStore reports that an acceptance record could not be read or saved. Nothing was decided.
	ErrStore = errors.New("acceptance: the asks could not be read or saved")
	// ErrReviewChanged says the decision the caller names is not the one that waits.
	ErrReviewChanged = i18n.ErrEnglish("assistant-tasks.decision_review_changed")
)

// dismissal is Don't handle on one review, as stored. Undone keeps the receipt, so that repeating the undo is no error.
type dismissal struct {
	projection.DecisionReview
	Undone bool `json:"undone,omitempty"`
}

// hides says the owner's Don't handle on review still holds.
func (d dismissal) hides(review *projection.DecisionReview) bool {
	return review != nil && d.ReviewAt.Equal(review.ReviewAt) && d.DismissalID != "" && !d.Undone
}

// Dismissals are the decision reviews the owner chose Don't handle on or put off. Its lock is below the to-do lock and
// is never held over a send.
type Dismissals struct {
	store func() roundbind.RoundStore
	gate  *roundbind.Judging
	logf  func(string, ...any)

	mu           sync.Mutex
	loaded       bool
	byTask       map[string]dismissal
	latersLoaded bool
	laters       map[string]assistantwire.TodoDecisionLater
}

// NewDismissals keeps the records in store (nil: none, and nothing can be dismissed). Dismissals are written through
// gate, the gate of task supervision's writes.
func NewDismissals(store func() roundbind.RoundStore, gate *roundbind.Judging, logf func(string, ...any)) *Dismissals {
	return &Dismissals{store: store, gate: gate, logf: logf}
}

func (b *Dismissals) load(ctx context.Context) error {
	if b.loaded {
		return nil
	}
	rows := map[string]dismissal{}
	if st := b.store(); st != nil {
		if _, err := st.Setting(ctx, dismissalsKey, &rows); err != nil {
			return ErrStore
		}
	}
	if rows == nil {
		rows = map[string]dismissal{}
	}
	b.byTask, b.loaded = rows, true
	return nil
}

func (b *Dismissals) loadLaters(ctx context.Context) error {
	if b.latersLoaded {
		return nil
	}
	if st := b.store(); st != nil {
		var rows map[string]assistantwire.TodoDecisionLater
		if _, err := st.Setting(ctx, latersKey, &rows); err != nil {
			return ErrStore
		}
		b.laters = rows
	}
	b.latersLoaded = true
	return nil
}

// Dismissed says the owner chose Don't handle on review, the one task waits on (nil: none).
func (b *Dismissals) Dismissed(ctx context.Context, task string, review *projection.DecisionReview) (bool, error) {
	if review == nil {
		return false, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.load(ctx); err != nil {
		return false, err
	}
	return b.byTask[task].hides(review), nil
}

// Answering checks that an answer to task's review can take its Don't handle back, without doing so: the caller calls
// answered once the answer is accepted or delivered. review is the one answered, since delivery can move the task on. A
// failure to save then keeps the dismissal, not a retryable answer that was already sent.
func (b *Dismissals) Answering(ctx context.Context, task string, review *projection.DecisionReview) (answered func(), err error) {
	nothing := func() {}
	if review == nil {
		return nothing, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.load(ctx); err != nil {
		return nil, err
	}
	d := b.byTask[task]
	if !d.hides(review) {
		return nothing, nil
	}
	st := b.store()
	if st == nil {
		return nil, ErrStore
	}
	// Fail before sending if storage is unavailable, leaving the durable dismissal intact throughout the send.
	if err := b.gate.Gated(st).PutSetting(ctx, dismissalsKey, b.byTask); err != nil {
		return nil, ErrStore
	}
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		if b.byTask[task] != d {
			return
		}
		next := d
		next.Undone = true
		b.byTask[task] = next
		if err := b.gate.DetachPut(ctx, 5*time.Second, st, dismissalsKey, b.byTask); err != nil {
			b.byTask[task] = d
			b.gate.LogErr(err, b.logf, "task %s: answer delivered, dismissal retained: %v", task)
		}
	}, nil
}

// Dismiss keeps the owner's Don't handle on review and returns it with its receipt; again, the same receipt.
func (b *Dismissals) Dismiss(ctx context.Context, turn *Turn, review projection.DecisionReview) (*projection.DecisionReview, error) {
	return b.change(ctx, turn.task, func(old dismissal) (dismissal, error) {
		if old.hides(&review) {
			return old, nil
		}
		return dismissal{DecisionReview: projection.DecisionReview{ReviewAt: review.ReviewAt, DismissalID: "dismiss_" + randomID()}}, nil
	})
}

// Undo takes the Don't handle with receipt back. ErrReviewChanged: review was dismissed anew since, or never was.
func (b *Dismissals) Undo(ctx context.Context, turn *Turn, review projection.DecisionReview, receipt string) (*projection.DecisionReview, error) {
	_, err := b.change(ctx, turn.task, func(old dismissal) (dismissal, error) {
		if !old.ReviewAt.Equal(review.ReviewAt) || old.DismissalID != receipt {
			return old, ErrReviewChanged
		}
		old.Undone = true
		return old, nil
	})
	if err != nil {
		return nil, err
	}
	return &projection.DecisionReview{ReviewAt: review.ReviewAt}, nil
}

// change saves what decide makes of task's dismissal, or puts the old one back. A decision that changes nothing writes
// nothing.
func (b *Dismissals) change(ctx context.Context, task string, decide func(dismissal) (dismissal, error)) (*projection.DecisionReview, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if err := b.load(ctx); err != nil {
		return nil, err
	}
	st := b.store()
	if st == nil {
		return nil, ErrStore // never acknowledge what cannot survive a restart
	}
	old, exists := b.byTask[task]
	next, err := decide(old)
	if err != nil || exists && next == old {
		return &next.DecisionReview, err
	}
	b.byTask[task] = next
	if err := b.gate.Gated(st).PutSetting(ctx, dismissalsKey, b.byTask); err != nil {
		if exists {
			b.byTask[task] = old
		} else {
			delete(b.byTask, task)
		}
		return nil, ErrStore
	}
	return &next.DecisionReview, nil
}

func randomID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}
