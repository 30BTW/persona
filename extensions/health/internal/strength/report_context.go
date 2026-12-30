package strength

import (
	"context"
	"sort"
	"time"
)

// StrengthReportSet is one working or warm-up set in a workout report.
// Record is set only for a non-warm-up set that beats the owner's prior
// non-warm-up best for that exercise (weight or estimated one-rep max).
type StrengthReportSet struct {
	Weight float64 `json:"weight"`
	Reps   int     `json:"reps"`
	Warmup bool    `json:"warmup"`
	Record bool    `json:"record"`
	SetID  SetID   `json:"set_id,omitempty"`
}

// StrengthReportPrevious is the most recent logged session or loose set group
// for one exercise.
type StrengthReportPrevious struct {
	Day  string              `json:"day"`
	Sets []StrengthReportSet `json:"sets"`
}

// StrengthReportExercise groups this workout's sets for one exercise with the
// previous session and all-time best before the workout.
type StrengthReportExercise struct {
	Exercise string                  `json:"exercise"`
	Sets     []StrengthReportSet     `json:"sets"`
	Previous *StrengthReportPrevious `json:"previous,omitempty"`
	Best     map[string]float64      `json:"best"`
}

// StrengthReportPlanSet is one prescribed entry of the open plan draft that
// matches the workout's local day. Plan entries carry counts only.
type StrengthReportPlanSet struct {
	Exercise string `json:"exercise"`
	Sets     int    `json:"sets"`
	Reps     int    `json:"reps"`
}

// WorkoutReportContext is the deterministic strength context a report prompt
// is assembled from. It never contains exercise IDs, draft timestamps or
// paths; the plan draft ID is used only for the show-card tool call.
type WorkoutReportContext struct {
	WorkoutID WorkoutID
	Start     time.Time
	Exercises []StrengthReportExercise
	PlanDraft DraftID
	Plan      []StrengthReportPlanSet
	Ambiguous bool
}

// WorkoutReportContext assembles the same per-set, previous-session, record
// and day-plan context the legacy Health report supplied. It returns nil
// context when the workout does not exist. The workout header, sets and plan
// draft are read at report time, so sets logged after upload are included.
func (s *Strength) WorkoutReportContext(ctx context.Context, id WorkoutID) (*WorkoutReportContext, error) {
	if s.store == nil {
		return nil, ErrUnavailable
	}
	workout, currentAll, err := s.Workout(ctx, id)
	if err != nil {
		return nil, err
	}
	if workout == nil {
		return nil, nil
	}
	prior, err := s.store.ListSets(ctx, SetFilter{Until: workout.Start, ActiveOnly: true})
	if err != nil {
		return nil, err
	}
	out := &WorkoutReportContext{WorkoutID: workout.ID, Start: workout.Start}
	return s.assembleWorkoutReport(ctx, out, activeSets(currentAll), prior)
}

// DeviceWorkoutReportContext projects a link for this report using [start, end)
// on the owner's start day. An overlapping strength workout takes precedence
// over loose sets, and competing workouts prevent a match.
func (s *Strength) DeviceWorkoutReportContext(ctx context.Context, start, end time.Time) (*WorkoutReportContext, error) {
	if s.store == nil {
		return nil, ErrUnavailable
	}
	out := &WorkoutReportContext{Start: start}
	workouts, err := s.store.WorkoutsBetween(ctx, time.Time{}, end, 0)
	if err != nil {
		return nil, err
	}

	var matched *Workout
	for _, workout := range workouts {
		// WorkoutsBetween already excludes starts at or after the device end.
		// A draft without individual set times can have a point interval.
		if workout.Start.IsZero() || workout.End.Before(workout.Start) ||
			!(workout.End.After(start) || workout.Start.Equal(start)) {
			continue
		}
		if matched != nil {
			out.Ambiguous = true
			return s.assembleWorkoutReport(ctx, out, nil, nil)
		}
		matched = &workout
	}

	loc := s.Location()
	localStart := start.In(loc)
	day := localStart.Format("2006-01-02")
	priorUntil := start
	if matched != nil {
		if matched.Start.In(loc).Format("2006-01-02") != day {
			return s.assembleWorkoutReport(ctx, out, nil, nil)
		}
		out.WorkoutID = matched.ID
		if matched.Start.Before(priorUntil) {
			priorUntil = matched.Start
		}
	}
	sets, err := s.store.ListSets(ctx, SetFilter{Until: end, ActiveOnly: true})
	if err != nil {
		return nil, err
	}
	var current, prior []Set
	for _, set := range sets {
		if set.At.Before(priorUntil) {
			prior = append(prior, set)
		} else if !set.At.Before(start) && set.WorkoutID == out.WorkoutID && set.At.In(loc).Format("2006-01-02") == day {
			current = append(current, set)
		}
	}
	return s.assembleWorkoutReport(ctx, out, current, prior)
}

func (s *Strength) assembleWorkoutReport(ctx context.Context, out *WorkoutReportContext, current, prior []Set) (*WorkoutReportContext, error) {
	exercises, err := s.store.ListExercises(ctx, true)
	if err != nil {
		return nil, err
	}
	names := make(map[ExerciseID]string, len(exercises))
	for _, exercise := range exercises {
		names[exercise.ID] = exercise.Name
	}
	loc := s.Location()

	// Exclude pre-start sets linked to this workout from its own baseline.
	historyByExercise := make(map[ExerciseID][]Set)
	for _, set := range prior {
		if out.WorkoutID != "" && set.WorkoutID == out.WorkoutID {
			continue
		}
		historyByExercise[set.ExerciseID] = append(historyByExercise[set.ExerciseID], set)
	}

	currentByExercise := make(map[ExerciseID][]Set)
	for _, set := range current {
		currentByExercise[set.ExerciseID] = append(currentByExercise[set.ExerciseID], set)
	}

	out.Exercises = []StrengthReportExercise{}
	for _, exercise := range exercises {
		rows := currentByExercise[exercise.ID]
		if len(rows) == 0 {
			continue
		}
		history := historyByExercise[exercise.ID]
		bestWeight, bestE1RM, hasBaseline := strengthBestHistory(history)
		item := StrengthReportExercise{
			Exercise: exercise.Name,
			Sets:     []StrengthReportSet{},
			Previous: previousReportSession(history, loc),
			Best:     map[string]float64{"weight": bestWeight, "e1rm": bestE1RM},
		}
		for _, set := range rows {
			record := false
			if !set.Warmup {
				e1rm := estimateOneRM(set.WeightKg, set.Reps)
				record = hasBaseline && (set.WeightKg > bestWeight || e1rm > bestE1RM)
				bestWeight = max(bestWeight, set.WeightKg)
				bestE1RM = max(bestE1RM, e1rm)
			}
			row := StrengthReportSet{
				Weight: set.WeightKg, Reps: set.Reps, Warmup: set.Warmup, Record: record,
			}
			if out.WorkoutID == "" {
				row.SetID = set.ID
			}
			item.Sets = append(item.Sets, row)
		}
		out.Exercises = append(out.Exercises, item)
	}

	if draft, plan, ok := s.matchingPlanDraft(ctx, out.Start.In(loc), names); ok {
		out.PlanDraft = draft.ID
		out.Plan = plan
	}
	return out, nil
}

func activeSets(sets []Set) []Set {
	out := make([]Set, 0, len(sets))
	for _, set := range sets {
		if set.DeletedAt == nil {
			out = append(out, set)
		}
	}
	return out
}

func previousReportSession(history []Set, loc *time.Location) *StrengthReportPrevious {
	if len(history) == 0 {
		return nil
	}
	last := history[len(history)-1]
	day := last.At.In(loc).Format("2006-01-02")
	if last.WorkoutID == "" {
		// Without a session ID, use the latest day's trailing loose sets.
		first := len(history) - 1
		for first > 0 && history[first-1].WorkoutID == "" && history[first-1].At.In(loc).Format("2006-01-02") == day {
			first--
		}
		history = history[first:]
	}
	previous := &StrengthReportPrevious{Day: day}
	for _, set := range history {
		if set.WorkoutID == last.WorkoutID {
			previous.Sets = append(previous.Sets, StrengthReportSet{Weight: set.WeightKg, Reps: set.Reps, Warmup: set.Warmup})
		}
	}
	return previous
}

// strengthBestHistory returns the best non-warm-up weight and estimated
// one-rep max across all prior sets, plus whether a non-warm-up baseline exists.
func strengthBestHistory(history []Set) (weight, e1rm float64, hasBaseline bool) {
	for _, set := range history {
		if set.Warmup {
			continue
		}
		hasBaseline = true
		weight = max(weight, set.WeightKg)
		e1rm = max(e1rm, estimateOneRM(set.WeightKg, set.Reps))
	}
	return weight, e1rm, hasBaseline
}

// matchingPlanDraft returns the latest open plan draft whose local plan day
// equals the workout day, with exercise names resolved including deleted
// exercises. A missing name is an assembly failure: the caller falls back to
// the stored prompt rather than emitting an unidentified plan entry.
func (s *Strength) matchingPlanDraft(ctx context.Context, day time.Time, names map[ExerciseID]string) (Draft, []StrengthReportPlanSet, bool) {
	drafts, err := s.store.OpenDrafts(ctx)
	if err != nil {
		return Draft{}, nil, false
	}
	dayText := day.Format("2006-01-02")
	sort.Slice(drafts, func(i, j int) bool {
		if !drafts[i].UpdatedAt.Equal(drafts[j].UpdatedAt) {
			return drafts[i].UpdatedAt.After(drafts[j].UpdatedAt)
		}
		if !drafts[i].CreatedAt.Equal(drafts[j].CreatedAt) {
			return drafts[i].CreatedAt.After(drafts[j].CreatedAt)
		}
		return drafts[i].ID > drafts[j].ID
	})
	for _, draft := range drafts {
		if draft.Kind != DraftPlan || draft.PlanDay == nil {
			continue
		}
		if draft.PlanDay.In(s.Location()).Format("2006-01-02") != dayText {
			continue
		}
		plan := make([]StrengthReportPlanSet, 0, len(draft.Body.PlanEntries))
		for _, entry := range draft.Body.PlanEntries {
			name := names[entry.ExerciseID]
			if name == "" {
				return Draft{}, nil, false
			}
			plan = append(plan, StrengthReportPlanSet{Exercise: name, Sets: entry.Sets, Reps: entry.Reps})
		}
		return draft, plan, true
	}
	return Draft{}, nil, false
}
