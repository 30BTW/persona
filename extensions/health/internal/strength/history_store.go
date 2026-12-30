package strength

import (
	"cmp"
	"context"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona-extensions/extensions/health/internal/recordio"
	"github.com/nwverse/persona/sdk/go/ext"
	"github.com/nwverse/persona/sdk/go/wire"
)

// Existing sort keys are opaque IDs, and imports and edits can arrive out of
// time order. A sort-key range or an early stop on sequence would lose sets.
// Build the time index once per store in bounded pages, then request only
// revisions after the last complete round. These two collections retain
// tombstones. Never advance the watermark on a failed page.
type timeline[T any] struct {
	high    int64
	byKey   map[string]*T
	ordered []*T
}

// refresh returns the first position that changed. Normal logging only sorts
// the new tail. An undo or a backfill rebuilds the derived order from memory.
func (idx *timeline[T]) refresh(ctx context.Context, hub *ext.Hub, collection string, decode func(recordio.Record) (*T, error), compare func(*T, *T) int) (int, error) {
	changes := map[string]*T{}
	high, err := recordio.ScanEach(ctx, hub, wire.RecordsScanParams{
		Collection: collection, Order: "seq_asc", AfterSeq: ext.RecordSequence(idx.high), Limit: ext.RecordScanLimit,
	}, nil, func(r recordio.Record) (bool, error) {
		row, err := decode(r)
		if row != nil {
			changes[r.Key] = row
		}
		return true, err
	})
	if err != nil {
		return 0, err
	}
	if high < idx.high {
		var fresh timeline[T]
		if _, err := fresh.refresh(ctx, hub, collection, decode, compare); err != nil {
			return 0, err
		}
		*idx = fresh
		return 0, nil
	}
	idx.high = high
	start := len(idx.ordered)
	if len(changes) == 0 {
		return start, nil
	}
	if idx.byKey == nil {
		idx.byKey = changes
	} else {
		for key, row := range changes {
			if idx.byKey[key] != nil || start > 0 && compare(row, idx.ordered[start-1]) < 0 {
				start = 0
			}
			idx.byKey[key] = row
		}
	}
	if start == 0 {
		changes = idx.byKey
		idx.ordered = idx.ordered[:0]
	}
	for _, row := range changes {
		idx.ordered = append(idx.ordered, row)
	}
	slices.SortFunc(idx.ordered[start:], compare)
	return start, nil
}

func decodeSet(r recordio.Record) (*Set, error) {
	dto, err := decodeJSON[setDTO](r)
	if err != nil {
		return nil, err
	}
	set := setFromDTO(dto, r.Seq)
	return &set, nil
}

func decodeWorkout(r recordio.Record) (*Workout, error) {
	if !strings.HasPrefix(r.Key, workoutKeyPrefix) {
		return nil, nil
	}
	dto, err := decodeJSON[workoutDTO](r)
	if err != nil {
		return nil, err
	}
	return &Workout{ID: dto.ID, Start: dto.Start, End: dto.End, Note: dto.Note, CreatedAt: dto.CreatedAt}, nil
}

func compareSets(a, b *Set) int {
	if c := a.At.Compare(b.At); c != 0 {
		return c
	}
	if c := cmp.Compare(a.Seq, b.Seq); c != 0 {
		return c
	}
	return cmp.Compare(a.ID, b.ID)
}

func compareWorkouts(a, b *Workout) int {
	if c := a.Start.Compare(b.Start); c != 0 {
		return c
	}
	return cmp.Compare(b.ID, a.ID)
}

func (s *RecordStore) refreshSets(ctx context.Context) error {
	start, err := s.sets.refresh(ctx, s.hub, colSets, decodeSet, compareSets)
	if err != nil {
		return err
	}
	if start == 0 {
		s.byExercise = map[ExerciseID][]*Set{}
		s.byWorkout = map[WorkoutID][]*Set{}
	}
	for _, row := range s.sets.ordered[start:] {
		if row.DeletedAt == nil {
			s.byExercise[row.ExerciseID] = append(s.byExercise[row.ExerciseID], row)
		}
		if row.WorkoutID != "" {
			s.byWorkout[row.WorkoutID] = append(s.byWorkout[row.WorkoutID], row)
		}
	}
	return nil
}

func beforeTime(rows []*Set, until time.Time) []*Set {
	if until.IsZero() {
		return rows
	}
	end := sort.Search(len(rows), func(i int) bool { return !rows[i].At.Before(until) })
	return rows[:end]
}

// Filter before consuming the page quota. ListSets historically returns the
// latest matching sets in chronological order, including equal-time ties.
func selectSets(rows []*Set, f SetFilter) []Set {
	rows = beforeTime(rows, f.Until)
	out := []Set{}
	for i := len(rows) - 1; i >= 0; i-- {
		row := rows[i]
		if !f.From.IsZero() && row.At.Before(f.From) {
			break
		}
		if f.ActiveOnly && row.DeletedAt != nil || f.WorkingOnly && row.Warmup ||
			f.ExerciseID != "" && row.ExerciseID != f.ExerciseID ||
			f.WorkoutID != "" && row.WorkoutID != f.WorkoutID ||
			f.DraftID != "" && row.DraftID != f.DraftID {
			continue
		}
		if f.Offset > 0 {
			f.Offset--
			continue
		}
		out = append(out, cloneSet(*row))
		if f.Limit > 0 && len(out) == f.Limit {
			break
		}
	}
	slices.Reverse(out)
	return out
}

func selectWorkouts(rows []*Workout, from, until time.Time, offset, limit int) []Workout {
	end := sort.Search(len(rows), func(i int) bool { return !until.IsZero() && !rows[i].Start.Before(until) })
	end -= min(end, max(offset, 0))
	out := []Workout{}
	for i := end - 1; i >= 0 && !rows[i].Start.Before(from); i-- {
		out = append(out, *rows[i])
		if limit > 0 && len(out) == limit {
			break
		}
	}
	return out
}

func (s *RecordStore) ExerciseHistory(ctx context.Context, q historyQuery) (exerciseHistory, error) {
	if err := s.ready(); err != nil {
		return exerciseHistory{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refreshSets(ctx); err != nil {
		return exerciseHistory{}, err
	}
	return buildHistory(s.byExercise[q.id], q), nil
}

func (s *RecordStore) WorkoutPage(ctx context.Context, until time.Time, offset, limit int) ([]Workout, error) {
	return s.workoutWindow(ctx, time.Time{}, until, offset, limit)
}

func (s *RecordStore) workoutWindow(ctx context.Context, from, until time.Time, offset, limit int) ([]Workout, error) {
	if err := s.ready(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if _, err := s.workouts.refresh(ctx, s.hub, colWorkouts, decodeWorkout, compareWorkouts); err != nil {
		return nil, err
	}
	return selectWorkouts(s.workouts.ordered, from, until, offset, limit), nil
}
