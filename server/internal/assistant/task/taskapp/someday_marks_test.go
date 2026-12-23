package taskapp

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
)

// markStore writes marks at rising revisions, and refuses the next refusals writes with err.
type markStore struct {
	revision int64
	refusals int
	err      error
	writes   int
}

func (s *markStore) SetTodoSomeday(_ context.Context, id string, until *time.Time) (*db.TodoRow, error) {
	s.writes++
	if s.refusals > 0 {
		s.refusals--
		return nil, s.err
	}
	s.revision++
	return &db.TodoRow{ID: id, SomedayUntil: until, StateRevision: s.revision}, nil
}

func TestSomedayMarksTellAMarkPutOnMeanwhile(t *testing.T) {
	var marks SomedayMarks
	store := &markStore{revision: 7}
	putOff := func(id string) {
		t.Helper()
		noDate := db.SomedayNoDate
		if _, err := marks.Note(store.SetTodoSomeday(t.Context(), id, &noDate)); err != nil {
			t.Fatal(err)
		}
	}
	never := marks.Unchanged("fence")
	if !never() {
		t.Fatal("a to-do that was never put off reads as put off meanwhile")
	}
	putOff("fence")
	if never() {
		t.Fatal("the first mark was not noticed")
	}
	since := marks.Unchanged("fence")
	putOff("paint")
	store.refusals, store.err = 1, errors.New("no connection")
	if _, err := marks.Note(store.SetTodoSomeday(t.Context(), "fence", nil)); err == nil {
		t.Fatal("the store's error was lost")
	}
	if !since() {
		t.Fatal("another to-do's mark, or one that was not written, counts as this one's")
	}
	putOff("fence") // again without a date: the date is the same
	if since() {
		t.Fatal("the same mark put on again was not noticed")
	}
	since = marks.Unchanged("fence")
	row := db.TodoRow{ID: "fence", StateRevision: 40}
	if err := marks.Edited(&row); err != nil || row.StateRevision != 41 || since() {
		t.Fatalf("a mark written on the row = %v, revision %d, unchanged %v", err, row.StateRevision, since())
	}
}

func TestSomedayMarksTakeOut(t *testing.T) {
	broken := errors.New("no connection")
	yes, no := func() bool { return true }, func() bool { return false }
	for _, tc := range []struct {
		name     string
		still    func() bool
		refusals int
		refusal  error
		writes   int
		err      error
	}{
		{"nobody took it up", no, 0, nil, 0, ErrStaysPutOff},
		{"taken up", yes, 0, nil, 1, nil},
		{"its supervision was written at the same moment", yes, 2, db.ErrTodoStateConflict, 3, nil},
		{"written every time", yes, 9, db.ErrTodoStateConflict, 3, db.ErrTodoStateConflict},
		{"another error is not tried again", yes, 1, broken, 1, broken},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var marks SomedayMarks
			store := &markStore{refusals: tc.refusals, err: tc.refusal}
			row, err := marks.TakeOut(t.Context(), store, "fence", tc.still)
			if !errors.Is(err, tc.err) || (err == nil) != (row != nil) || store.writes != tc.writes {
				t.Fatalf("row %+v, error %v, %d writes; want error %v and %d writes", row, err, store.writes, tc.err, tc.writes)
			}
		})
	}
}

func TestSomedayMarksPutBack(t *testing.T) {
	before, since := db.SomedayNoDate, time.Date(2030, 1, 2, 0, 0, 0, 0, time.UTC)
	broken := errors.New("no connection")
	for _, tc := range []struct {
		name          string
		since, before *time.Time
		start, mark   error // what the store says to the failed start, and to the mark
		want          *time.Time
		writes, logs  int
	}{
		{"it was put off", nil, &before, nil, nil, &before, 1, 0},
		{"the owner put it off since", &since, &before, nil, nil, &since, 1, 0},
		{"it was not put off", nil, nil, nil, nil, nil, 0, 0},
		{"the failed start was not written", nil, &before, broken, nil, nil, 0, 0},
		{"the mark was not written", nil, &before, nil, broken, nil, 1, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var marks SomedayMarks
			store, logs := &markStore{err: tc.mark}, 0
			if tc.mark != nil {
				store.refusals = 1
			}
			failed := &db.TodoRow{ID: "fence", StartError: "no such launcher"}
			if tc.start != nil {
				failed = nil
			}
			row, err := marks.PutBack(t.Context(), store, func(string, ...any) { logs++ }, tc.since, tc.before)(failed, tc.start)
			if !errors.Is(err, tc.start) || (row == nil) != (tc.start != nil) || store.writes != tc.writes || logs != tc.logs {
				t.Fatalf("row %+v, error %v, %d writes, %d logs", row, err, store.writes, logs)
			}
			if row != nil && row.SomedayUntil != tc.want {
				t.Fatalf("put off until %v, want %v", row.SomedayUntil, tc.want)
			}
		})
	}
}
