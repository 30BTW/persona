package strength

import (
	"context"
	"slices"
	"time"
)

const (
	historyPageSize = 10
	trendDays       = 30
)

func (s *Strength) dayWindow(now time.Time, days int) (time.Time, time.Time) {
	local := now.In(s.location)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, s.location)
	return today.AddDate(0, 0, 1-days), now.Add(time.Nanosecond)
}

func (s *Strength) weeklySummary(ctx context.Context, now time.Time) (Summary, error) {
	from, until := s.dayWindow(now, 7)
	return summaryBetween(ctx, s.store, from, until)
}

func summaryBetween(ctx context.Context, store Store, from, until time.Time) (Summary, error) {
	sets, err := store.ListSets(ctx, SetFilter{From: from, Until: until, ActiveOnly: true})
	if err != nil {
		return Summary{}, err
	}
	workouts, err := store.WorkoutsBetween(ctx, from, until, 0)
	if err != nil {
		return Summary{}, err
	}
	return summarizeSets(sets, len(workouts)), nil
}

// Set type and membership are independent: a standalone warm-up is in both
// breakdowns and never adds to the working total.
func summarizeSets(sets []Set, workouts int) Summary {
	out := Summary{Workouts: workouts}
	for _, row := range sets {
		if row.DeletedAt != nil {
			continue
		}
		if row.Warmup {
			out.Warmups++
		} else {
			out.Sets++
		}
		if row.WorkoutID == "" {
			out.Standalone++
		}
	}
	return out
}

type historyQuery struct {
	id       ExerciseID
	location *time.Location
	offset   int
	before   time.Time
	exclude  WorkoutID
}

type performance struct {
	day           string
	weight, oneRM float64
}

func (p *performance) add(row *Set) {
	p.weight = max(p.weight, row.WeightKg)
	p.oneRM = max(p.oneRM, EstimatedOneRM(row.WeightKg, row.Reps))
}

type exerciseHistory struct {
	total    int
	page     []Set
	days     []performance
	last     performance
	lastSets []Set
}

// rows are active sets for one exercise, oldest first. Page size never
// changes the daily maxima or the all-history count used by Delete.
// Compare the most recent workout separately from other sessions that day.
// Standalone sets have no session ID, so group those by local date.
func buildHistory(rows []*Set, q historyQuery) exerciseHistory {
	result := exerciseHistory{total: len(rows)}
	end := len(rows) - min(len(rows), max(q.offset, 0))
	for i := end - 1; i >= max(0, end-historyPageSize); i-- {
		result.page = append(result.page, cloneSet(*rows[i]))
	}
	rows = beforeTime(rows, q.before)
	var lastID WorkoutID
	for i := len(rows) - 1; i >= 0; i-- {
		row := rows[i]
		if row.Warmup || q.exclude != "" && row.WorkoutID == q.exclude {
			continue
		}
		day := row.At.In(q.location).Format(time.DateOnly)
		n := len(result.days)
		if n == 0 || result.days[n-1].day != day {
			if n == trendDays {
				break
			}
			result.days = append(result.days, performance{day: day})
		}
		result.days[len(result.days)-1].add(row)
		if result.last.day == "" {
			result.last.day = day
			lastID = row.WorkoutID
		}
		if row.WorkoutID == lastID && (lastID != "" || day == result.last.day) {
			result.last.add(row)
			if len(result.lastSets) < maxDraftSets {
				result.lastSets = append(result.lastSets, cloneSet(*row))
			}
		}
	}
	slices.Reverse(result.days)
	slices.Reverse(result.lastSets)
	return result
}
