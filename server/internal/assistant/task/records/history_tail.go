package records

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/todo/timeline/timelinewire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/todohistory"
)

type historyReader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func retain[T any](events []T, keep []bool, preview json.RawMessage) []T {
	if len(events) != len(keep) {
		return events
	}
	if preview != nil && len(events) > 0 {
		var compact T
		if json.Unmarshal(preview, &compact) == nil {
			events = slices.Clone(events)
			events[len(events)-1] = compact
		}
	}
	var out []T
	for i, ok := range keep {
		if !ok && out == nil {
			out = make([]T, i)
			copy(out, events[:i])
		}
		if ok && out != nil {
			out = append(out, events[i])
		}
	}
	if out == nil {
		return events
	}
	return out
}

type reviewWriter interface {
	PutTodoSupervision(context.Context, db.TodoSupervisionRow) error
}

// SaveReviews also handles the first update of a large legacy ledger when
// only its follow-up clock or private owner instructions changed.
func SaveReviews[T any](ctx context.Context, store reviewWriter, row db.TodoSupervisionRow, reviews *[]T) error {
	if err := store.PutTodoSupervision(ctx, row); err != nil {
		return err
	}
	*reviews = ReviewTail(*reviews, row.Reviews)
	return nil
}

// ReviewTail is computed before publishing a committed ledger. Keep the
// original array intact until the transaction has archived every omission.
func ReviewTail[T any](reviews []T, raw []byte) []T {
	keep, preview, _, err := todohistory.Project(todohistory.Reviews, raw, todohistory.Summary{})
	if err != nil {
		return reviews
	}
	return retain(reviews, keep, preview)
}

// SaveBrief returns the bounded in-memory array only after durable success.
// Process-local rollback markers stay attached to the retained values.
func SaveBrief[T any](ctx context.Context, st BriefStore, id string, raw []byte, log []T, summary *todohistory.Summary) ([]T, error) {
	if st == nil {
		return log, nil
	}
	var state struct {
		Log json.RawMessage `json:"log"`
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return nil, err
	}
	keep, preview, next, err := todohistory.Project(todohistory.Brief, state.Log, *summary)
	if err != nil {
		return nil, err
	}
	ok, err := st.PutTaskBriefState(ctx, id, raw, time.Now().UTC())
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, errors.New("task brief was not updated")
	}
	*summary = next
	return retain(log, keep, preview), nil
}

// ReviewTimeline gives rounds, journey and trace the same ordered reviews.
func ReviewTimeline[T any](ctx context.Context, store any, id string, reviews *[]T) error {
	return loadTimeline(ctx, store, todohistory.Reviews, id, reviews)
}

// BriefTimeline loads only the requested brief, leaving list projections hot.
func BriefTimeline[T any](ctx context.Context, store any, id string, log *[]T) error {
	return loadTimeline(ctx, store, todohistory.Brief, id, log)
}

func loadTimeline[T any](ctx context.Context, store any, kind, id string, log *[]T) error {
	db, ok := store.(historyReader)
	if !ok || id == "" {
		return nil
	}
	full, err := todohistory.Read(ctx, db, kind, id)
	if err != nil || full == nil {
		return err
	}
	var complete []T
	if err = json.Unmarshal(full, &complete); err != nil {
		return err
	}
	*log = complete
	return nil
}

// Timeline uses the same narrow projection for archived and recent entries.
func Timeline(ctx context.Context, store any, raw json.RawMessage, t *timelinewire.Todo) error {
	if err := json.Unmarshal(raw, t); err != nil {
		return err
	}
	if t.Supervision != nil {
		if err := ReviewTimeline(ctx, store, t.ID, &t.Supervision.Reviews); err != nil {
			return err
		}
	}
	if t.Brief == nil {
		return nil
	}
	var meta struct {
		Brief struct {
			Log []struct {
				timelinewire.BriefEvent
				TitleFrom string `json:"title_from"`
				TitleTo   string `json:"title_to"`
			} `json:"log"`
		} `json:"brief"`
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return err
	}
	if err := BriefTimeline(ctx, store, t.Brief.ID, &meta.Brief.Log); err != nil {
		return err
	}
	t.Brief.Log = nil
	for _, m := range meta.Brief.Log {
		if m.TitleFrom != "" && m.TitleTo != "" {
			rename := m.TitleFrom + " -> " + m.TitleTo
			if m.Change != "" {
				m.Change += " (" + rename + ")"
			} else {
				m.Change = rename
			}
		}
		t.Brief.Log = append(t.Brief.Log, m.BriefEvent)
	}
	return nil
}

// ScopeChanges counts only changes to scope or estimate. Both kinds stay
// in the bounded log when space permits. Include displaced changes in both
// the policy check and its advisory.
func ScopeChanges[T any](log []T, kind func(T) string) int {
	n := 0
	for _, e := range log {
		switch kind(e) {
		case "scope", "estimate":
			n++
		}
	}
	return n
}

func RoundRecorded(err error) bool { return errors.Is(err, todohistory.ErrRoundRecorded) }

// ReworkInstructions reads only the immutable content of an oversized review.
// The mutable attempt and its retry key always come from the current ledger.
func ReworkInstructions[T any](ctx context.Context, store any, id string, at time.Time, round int, note string, checks []T) (string, []T, error) {
	if note != "" || len(checks) != 0 {
		return note, checks, nil
	}
	var reviews []struct {
		At     time.Time `json:"at"`
		Round  int       `json:"round"`
		Note   string    `json:"note"`
		Checks []T       `json:"checks"`
	}
	if err := ReviewTimeline(ctx, store, id, &reviews); err != nil {
		return "", nil, err
	}
	for _, r := range slices.Backward(reviews) {
		if r.Round == round && r.At.Equal(at) && (r.Note != "" || len(r.Checks) != 0) {
			return r.Note, r.Checks, nil
		}
	}
	return "", nil, db.ErrTodoSupervisionChanged
}
