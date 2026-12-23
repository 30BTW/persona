package taskapp

import (
	"cmp"
	"context"
	"errors"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// SomedayMarks knows at which state revision the owner last wrote each to-do's Someday mark, so that work that takes long to
// hand over leaves a mark put on meanwhile alone (#39777, #39784). The date alone cannot tell: Someday without a date is
// the same date each time. Other edits move the revision too, but not the one kept here. It lives as long as the hand-overs
// that ask it, which do not outlive the process either. The zero value is ready to use.
type SomedayMarks struct {
	mu sync.Mutex
	at map[string]int64
}

// Note passes on what the store answered for a mark it was asked to write, and keeps the revision of one it wrote.
func (m *SomedayMarks) Note(row *db.TodoRow, err error) (*db.TodoRow, error) {
	if err != nil || row == nil {
		return row, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.at == nil {
		m.at = map[string]int64{}
	}
	m.at[row.ID] = row.StateRevision
	return row, nil
}

// Edited is Note for a mark written on the row itself, where there is no store.
func (m *SomedayMarks) Edited(row *db.TodoRow) error {
	row.StateRevision++
	_, err := m.Note(row, nil)
	return err
}

// somedayStore is a to-do store that writes the Someday mark.
type somedayStore interface {
	SetTodoSomeday(ctx context.Context, id string, until *time.Time) (*db.TodoRow, error)
}

// ErrStaysPutOff is a to-do left in Someday, as nobody has taken it up.
var ErrStaysPutOff = errors.New("the to-do stays put off")

// TakeOut takes the to-do out of Someday while still says so, and is ErrStaysPutOff otherwise. The caller holds the lock
// every mark is written under.
func (m *SomedayMarks) TakeOut(ctx context.Context, store somedayStore, id string, still func() bool) (*db.TodoRow, error) {
	if !still() {
		return nil, ErrStaysPutOff
	}
	return m.write(ctx, store, id, nil)
}

// PutBack is for a to-do that goes back to its failed start, which takes it out of Someday as reopening it did: the row of
// that write goes in, and comes out put off again until the mark the owner put on since, or else the one from before. A
// mark that cannot be written is only logged, as the failed start is written by then.
func (m *SomedayMarks) PutBack(ctx context.Context, store somedayStore, logf func(string, ...any), since, before *time.Time) func(*db.TodoRow, error) (*db.TodoRow, error) {
	return func(row *db.TodoRow, err error) (*db.TodoRow, error) {
		until := cmp.Or(since, before)
		if err != nil || row == nil || until == nil {
			return row, err
		}
		marked, err := m.write(ctx, store, row.ID, until)
		if err != nil {
			logf("todo %s: back to Someday: %v", row.ID, err)
			return row, nil
		}
		return marked, nil
	}
}

// write writes the mark. The to-do's supervision can be written without the caller's lock at the same moment, which refuses
// the write and says nothing about the mark, so it is tried again.
func (m *SomedayMarks) write(ctx context.Context, store somedayStore, id string, until *time.Time) (row *db.TodoRow, err error) {
	for range 3 {
		if row, err = store.SetTodoSomeday(ctx, id, until); !errors.Is(err, db.ErrTodoStateConflict) {
			break
		}
	}
	return m.Note(row, err)
}

// Unchanged is asked when a hand-over of the to-do begins. Its answer says later whether the mark is still the one of then.
func (m *SomedayMarks) Unchanged(id string) func() bool {
	begun := m.last(id)
	return func() bool { return m.last(id) == begun }
}

func (m *SomedayMarks) last(id string) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.at[id]
}
