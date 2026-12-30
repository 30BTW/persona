package strength

import (
	"cmp"
	"context"
	"errors"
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

// A cold history index may span many host pages. Limit the number of
// changed records indexed in a tool call. A retry resumes after the last
// processed sequence, without ever exposing an incomplete history.
var ErrHistoryPending = errors.New("strength history is still loading")

type historyBudgetKey struct{}
type historyBudget struct{ remaining int }

// BoundedHistory limits a single read's sequential history lookups.
func BoundedHistory(ctx context.Context) context.Context {
	return context.WithValue(ctx, historyBudgetKey{}, &historyBudget{remaining: 4096})
}

// refresh returns the first position that changed. Normal logging only sorts
// the new tail. An undo or a backfill rebuilds the derived order from memory.
func (idx *timeline[T]) refresh(ctx context.Context, hub *ext.Hub, collection string, decode func(recordio.Record) (*T, error), compare func(*T, *T) int) (int, error) {
	changes := map[string]*T{}
	budget, _ := ctx.Value(historyBudgetKey{}).(*historyBudget)
	last := idx.high
	var pending error
	high, err := recordio.ScanEach(ctx, hub, wire.RecordsScanParams{
		Collection: collection, Order: "seq_asc", AfterSeq: ext.RecordSequence(idx.high), Limit: ext.RecordScanLimit,
	}, nil, func(r recordio.Record) (bool, error) {
		if budget != nil {
			if budget.remaining == 0 {
				pending = ErrHistoryPending
				return false, nil
			}
			budget.remaining--
			last = r.Seq
		}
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
		_, err := fresh.refresh(ctx, hub, collection, decode, compare)
		if err != nil && err != ErrHistoryPending {
			return 0, err
		}
		*idx = fresh
		return 0, err
	}
	if pending != nil {
		high = last
	}
	idx.high = high
	start := len(idx.ordered)
	if len(changes) == 0 {
		return start, pending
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
	return start, pending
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
	if err != nil && err != ErrHistoryPending {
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
	return err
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
	if err := s.refreshWorkouts(ctx); err != nil {
		return nil, err
	}
	return selectWorkouts(s.workouts.ordered, from, until, offset, limit), nil
}

// Among sessions starting before the phone's end we need only the two
// latest ends: if both overlap, the phone link is ambiguous. A point
// session at the exact start wins an equal-end tie over an earlier one.
type workoutPair [2]*Workout

func (p *workoutPair) add(w *Workout) {
	if w.Start.IsZero() || w.End.Before(w.Start) {
		return
	}
	for i, candidate := range p {
		if candidate == nil || w.End.After(candidate.End) || w.End.Equal(candidate.End) && w.Start.After(candidate.Start) {
			p[i], w = w, candidate
			if w == nil {
				return
			}
		}
	}
}

func (s *RecordStore) refreshWorkouts(ctx context.Context) error {
	start, err := s.workouts.refresh(ctx, s.hub, colWorkouts, decodeWorkout, compareWorkouts)
	if err != nil && err != ErrHistoryPending {
		return err
	}
	s.latestEnds = s.latestEnds[:start]
	var pair workoutPair
	if start > 0 {
		pair = s.latestEnds[start-1]
	}
	for _, w := range s.workouts.ordered[start:] {
		pair.add(w)
		s.latestEnds = append(s.latestEnds, pair)
	}
	return err
}

func (s *RecordStore) phoneCandidates(ctx context.Context, end time.Time) (workoutPair, error) {
	if err := s.ready(); err != nil {
		return workoutPair{}, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.refreshWorkouts(ctx); err != nil {
		return workoutPair{}, err
	}
	i := sort.Search(len(s.workouts.ordered), func(i int) bool { return !s.workouts.ordered[i].Start.Before(end) })
	if i == 0 {
		return workoutPair{}, nil
	}
	return s.latestEnds[i-1], nil
}

func (m *MemoryStore) phoneCandidates(_ context.Context, end time.Time) (workoutPair, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var pair workoutPair
	for _, w := range m.workouts {
		if w.Start.Before(end) {
			pair.add(&w)
		}
	}
	return pair, nil
}

func (s *Strength) phoneMatch(ctx context.Context, start, end time.Time) (*Workout, bool, error) {
	candidates, err := s.store.phoneCandidates(ctx, end)
	if err != nil {
		return nil, false, err
	}
	var matched *Workout
	for _, w := range candidates {
		if w == nil || !(w.End.After(start) || w.Start.Equal(start)) {
			continue
		}
		if matched != nil {
			return nil, true, nil
		}
		matched = w
	}
	return matched, false, nil
}

// PhoneLink checks the same unique overlap and local day as the report.
func (s *Strength) PhoneLink(ctx context.Context, w Workout, start, end time.Time) (linked, ambiguous bool, err error) {
	if !w.Start.Before(end) || !(w.End.After(start) || w.Start.Equal(start)) || w.Start.In(s.location).Format(time.DateOnly) != start.In(s.location).Format(time.DateOnly) {
		return false, false, nil
	}
	matched, ambiguous, err := s.phoneMatch(ctx, start, end)
	return matched != nil && matched.ID == w.ID, ambiguous, err
}
