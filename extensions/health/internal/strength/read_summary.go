package strength

import (
	"context"
	"time"
)

type TrainingTotals struct {
	Completed int     `json:"completed_workouts"`
	Working   int     `json:"working_sets"`
	Warmups   int     `json:"warmup_sets"`
	Direct    int     `json:"direct_sets"`
	Volume    float64 `json:"total_working_volume"`
	PRs       int     `json:"pr_count"`
}

type TrainingDay struct {
	Date string `json:"date"`
	TrainingTotals
}

type TrainingSummary struct {
	TrainingTotals
	VolumeUnit string        `json:"volume_unit"`
	Daily      []TrainingDay `json:"daily"`
}

func trainingTotals(workouts []Workout, sets []Set) TrainingTotals {
	report := BuildReport("", time.Time{}, time.Time{}, workouts, sets, nil)
	return TrainingTotals{Completed: report.Workouts, Working: report.Sets, Warmups: report.Warmups, Direct: report.Standalone, Volume: report.VolumeKg}
}

// ReadSummary dates sessions by start and active sets by their own timestamp.
// Standalone is a membership breakdown across both working sets and warm-ups.
func (s *Strength) ReadSummary(ctx context.Context, from, until time.Time) (TrainingSummary, error) {
	if s.store == nil {
		return TrainingSummary{}, ErrUnavailable
	}
	workouts, err := s.store.WorkoutsBetween(ctx, from, until, 0)
	if err != nil {
		return TrainingSummary{}, err
	}
	sets, err := s.store.ListSets(ctx, SetFilter{From: from, Until: until, ActiveOnly: true})
	if err != nil {
		return TrainingSummary{}, err
	}
	out := TrainingSummary{TrainingTotals: trainingTotals(workouts, sets), VolumeUnit: "kg", Daily: []TrainingDay{}}
	loc := from.Location()
	sessions := make(map[string][]Workout)
	starts := make(map[WorkoutID]time.Time)
	for _, w := range workouts {
		day := w.Start.In(loc).Format(time.DateOnly)
		sessions[day] = append(sessions[day], w)
		starts[w.ID] = w.Start
	}
	rows := make(map[string][]Set)
	for _, row := range sets {
		day := row.At.In(loc).Format(time.DateOnly)
		rows[day] = append(rows[day], row)
	}
	records, err := s.recordDays(ctx, sets, starts, from, until)
	if err != nil {
		return TrainingSummary{}, err
	}
	// Step through civil dates independently of missing local midnights.
	y, m, d := from.Date()
	first := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	y, m, d = until.Date()
	end := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	for day := first; day.Before(end); day = day.AddDate(0, 0, 1) {
		date := day.Format(time.DateOnly)
		totals := trainingTotals(sessions[date], rows[date])
		totals.PRs = records[date]
		out.PRs += totals.PRs
		out.Daily = append(out.Daily, TrainingDay{date, totals})
	}
	return out, nil
}

// Compare each exercise with its pre-session best. A first session cannot
// set a PR. Standalone sets form one session per local day, as in history.
func (s *Strength) recordDays(ctx context.Context, sets []Set, starts map[WorkoutID]time.Time, from, until time.Time) (map[string]int, error) {
	type session struct {
		exercise ExerciseID
		workout  WorkoutID
		day      string
	}
	groups := map[session][]Set{}
	for _, set := range sets {
		if set.Warmup {
			continue
		}
		key := session{exercise: set.ExerciseID, workout: set.WorkoutID}
		if set.WorkoutID == "" {
			key.day = set.At.In(from.Location()).Format(time.DateOnly)
		}
		groups[key] = append(groups[key], set)
	}
	records := map[string]int{}
	history := map[ExerciseID][]Set{}
	for key, group := range groups {
		prior, ok := history[key.exercise]
		if !ok {
			var err error
			prior, err = s.store.ListSets(ctx, SetFilter{ExerciseID: key.exercise, Until: until, ActiveOnly: true, WorkingOnly: true})
			if err != nil {
				return nil, err
			}
			history[key.exercise] = prior
		}
		start := group[0].At
		if key.workout != "" {
			if _, ok := starts[key.workout]; !ok {
				w, err := s.store.Workout(ctx, key.workout)
				if err != nil {
					return nil, err
				}
				if w != nil {
					starts[w.ID] = w.Start
				}
			}
			if t := starts[key.workout]; !t.IsZero() {
				start = t
			}
		}
		var best performance
		baseline := false
		for i := range prior {
			row := &prior[i]
			if key.workout != "" && row.WorkoutID == key.workout {
				// A session can straddle the start of the requested window. Earlier
				// sets raise its running best but cannot establish a prior session.
				if row.At.Before(from) {
					best.add(row)
				}
				continue
			}
			if !row.At.Before(start) {
				continue
			}
			best.add(row)
			baseline = true
		}
		for i := range group {
			if best.record(&group[i], baseline) {
				records[group[i].At.In(from.Location()).Format(time.DateOnly)]++
			}
		}
	}
	return records, nil
}

// LinkedWorkout uses the report's unique overlap and same-day rule.
func (s *Strength) LinkedWorkout(ctx context.Context, start, end time.Time) (WorkoutID, bool, error) {
	matched, ambiguous, err := s.phoneMatch(ctx, start, end)
	if err != nil || matched == nil || matched.Start.In(s.location).Format(time.DateOnly) != start.In(s.location).Format(time.DateOnly) {
		return "", ambiguous, err
	}
	return matched.ID, false, nil
}
