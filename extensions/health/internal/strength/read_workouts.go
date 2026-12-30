package strength

import (
	"context"
	"crypto/sha256"
	"fmt"
	"strconv"
	"strings"
	"time"
)

type WorkoutFilter struct {
	From, Until time.Time
	ExerciseID  ExerciseID
	Query       string
}

// Anchor the offset to the last inspected session, including ties and
// non-matches. Refuse a stale position after an insertion ahead of the page.
func (f WorkoutFilter) cursor(offset int, id WorkoutID) string {
	fingerprint := sha256.Sum256(fmt.Appendf(nil, "%d/%d/%q/%q/%q", f.From.Unix(), f.Until.Unix(), f.ExerciseID, f.Query, id))
	return fmt.Sprintf("%d.%x", offset, fingerprint[:12])
}

type workoutHeader struct {
	ID    WorkoutID `json:"workout_id"`
	Start time.Time `json:"start"`
	End   time.Time `json:"end"`
	Note  string    `json:"note,omitempty"`
}

type workoutList struct {
	Workouts   []workoutHeader `json:"workouts"`
	NextCursor string          `json:"next_cursor,omitempty"`
}

// ReadWorkouts bounds work independently of the number of matches. A
// sparse search may return an empty page with a continuation.
func (s *Strength) ReadWorkouts(ctx context.Context, filter WorkoutFilter, limit int, cursor string) (*workoutList, error) {
	if s.store == nil {
		return nil, ErrUnavailable
	}
	if limit < 1 || limit > 50 {
		return nil, ErrInvalidState
	}
	offset := 0
	if cursor != "" {
		prefix, _, ok := strings.Cut(cursor, ".")
		n, err := strconv.ParseInt(prefix, 10, 32)
		if !ok || err != nil || n <= 0 {
			return nil, ErrInvalidState
		}
		offset = int(n)
	}
	const candidates = 50
	start := max(0, offset-1)
	rows, err := s.store.WorkoutPage(ctx, filter.Until, start, candidates+1+offset-start)
	if err != nil {
		return nil, err
	}
	if offset != 0 {
		if len(rows) == 0 || cursor != filter.cursor(offset, rows[0].ID) {
			return nil, ErrInvalidState
		}
		rows = rows[1:]
	}
	result := workoutList{Workouts: []workoutHeader{}}
	names := map[ExerciseID]Exercise{}
	for i, w := range rows {
		if w.ID == "" {
			return nil, ErrUnavailable
		}
		if w.Start.Before(filter.From) {
			break
		}
		if i == candidates || len(result.Workouts) == limit {
			result.NextCursor = filter.cursor(offset+i, rows[i-1].ID)
			break
		}
		match, err := s.matchesWorkout(ctx, w.ID, filter, names)
		if err != nil {
			return nil, err
		}
		if match {
			result.Workouts = append(result.Workouts, workoutHeader{w.ID, w.Start, w.End, w.Note})
		}
	}
	return &result, nil
}

func (s *Strength) readExercise(ctx context.Context, id ExerciseID, cache map[ExerciseID]Exercise) (Exercise, error) {
	if ex, ok := cache[id]; ok {
		return ex, nil
	}
	ex, err := s.store.Exercise(ctx, id)
	if err != nil {
		return Exercise{}, err
	}
	if ex == nil {
		return Exercise{}, nil
	}
	cache[id] = *ex
	return *ex, nil
}

func (s *Strength) matchesWorkout(ctx context.Context, id WorkoutID, f WorkoutFilter, cache map[ExerciseID]Exercise) (bool, error) {
	if f.ExerciseID == "" && f.Query == "" {
		return true, nil
	}
	filter := SetFilter{WorkoutID: id, ExerciseID: f.ExerciseID, ActiveOnly: true, Limit: 1}
	if f.ExerciseID == "" {
		filter.Limit = 256
	}
	for {
		sets, err := s.store.ListSets(ctx, filter)
		if err != nil {
			return false, err
		}
		for _, set := range sets {
			if f.Query == "" {
				return true, nil
			}
			ex, err := s.readExercise(ctx, set.ExerciseID, cache)
			if err != nil {
				return false, err
			}
			if matchesExercise(ex, f.Query) {
				return true, nil
			}
		}
		if len(sets) < filter.Limit || f.ExerciseID != "" {
			return false, nil
		}
		filter.Offset += len(sets)
	}
}

type WorkoutSet struct {
	ID             SetID      `json:"set_id"`
	ExerciseID     ExerciseID `json:"exercise_id"`
	Name           string     `json:"name"`
	At             time.Time  `json:"at"`
	Reps           int        `json:"reps"`
	Weight         float64    `json:"weight_kg"`
	Warmup         bool       `json:"warmup"`
	EstimatedOneRM *float64   `json:"estimated_1rm_kg"`
}

type WorkoutDetail struct {
	workoutHeader
	Sets        []WorkoutSet `json:"sets"`
	WorkingSets int          `json:"working_sets"`
	Warmups     int          `json:"warmup_sets"`
	Reps        int          `json:"working_reps"`
	VolumeKg    float64      `json:"volume_kg"`
}

func (s *Strength) ReadWorkout(ctx context.Context, id WorkoutID) (*WorkoutDetail, error) {
	w, sets, err := s.Workout(ctx, id)
	if err != nil || w == nil {
		return nil, err
	}
	report := BuildReport(w.ID, w.Start, w.End, []Workout{*w}, sets, nil)
	detail := &WorkoutDetail{
		workoutHeader: workoutHeader{w.ID, w.Start, w.End, w.Note}, Sets: []WorkoutSet{},
		WorkingSets: report.Sets, Warmups: report.Warmups, Reps: report.Reps, VolumeKg: report.VolumeKg,
	}
	names := map[ExerciseID]Exercise{}
	for _, row := range sets {
		if row.DeletedAt != nil {
			continue
		}
		ex, err := s.readExercise(ctx, row.ExerciseID, names)
		if err != nil {
			return nil, err
		}
		set := WorkoutSet{
			ID: row.ID, ExerciseID: row.ExerciseID, Name: ex.Name,
			At: row.At, Reps: row.Reps, Weight: row.WeightKg, Warmup: row.Warmup,
		}
		if !row.Warmup {
			v := EstimatedOneRM(row.WeightKg, row.Reps)
			set.EstimatedOneRM = &v
		}
		detail.Sets = append(detail.Sets, set)
	}
	return detail, nil
}
