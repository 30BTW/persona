package activity

import (
	"context"
	"encoding/json"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
)

type workout struct {
	day      string
	at       time.Time
	activity string
	duration float64
	energy   *float64
	heart    *float64
}

func (a *Activity) workouts(ctx context.Context, from, through string) ([]workout, error) {
	if a.phone == nil {
		return nil, devices.ErrUnavailable
	}
	store := a.phone.WorkoutReceipts()
	var workouts []workout
	query := devices.WorkoutReceiptQuery{Limit: devices.MaxQueryLimit}
	for {
		page, err := store.List(ctx, query)
		if err != nil {
			return nil, err
		}
		for _, receipt := range page.Items {
			day := receipt.TrainingDay.Date
			if day >= from && day <= through {
				workouts = append(workouts, readWorkout(ctx, store, receipt))
			}
		}
		if !page.HasMore {
			break
		}
		if page.NextCursor == "" || page.NextCursor == query.Cursor {
			return nil, devices.ErrUnavailable
		}
		query.Cursor = page.NextCursor
	}
	slices.SortStableFunc(workouts, compareWorkouts)
	return workouts, nil
}

func compareWorkouts(a, b workout) int {
	if order := strings.Compare(b.day, a.day); order != 0 {
		return order
	}
	return b.at.Compare(a.at)
}

func readWorkout(ctx context.Context, store *devices.Workouts, receipt devices.WorkoutReceipt) workout {
	result := workout{day: receipt.TrainingDay.Date, at: receipt.AcceptedAt}
	raw := receipt.CompatRaw
	if len(raw) == 0 {
		// List intentionally skips large report parts. The existing receipt
		// reader hydrates them and also handles legacy inline reports.
		if full, found, err := store.Reconcile(ctx, receipt.WorkoutID); err == nil && found {
			raw = full.CompatRaw
		}
	}
	var report devices.WorkoutReport
	if len(raw) == 0 || json.Unmarshal(raw, &report) != nil {
		return result
	}
	result.activity = report.Activity
	if !report.Start.IsZero() {
		result.at = report.Start
	}
	elapsed := report.End.Sub(report.Start).Seconds()
	if report.Duration > 0 && report.Duration <= 7*24*60*60 {
		result.duration = report.Duration
	} else if !report.Start.IsZero() && elapsed > 0 && elapsed <= 7*24*60*60 {
		result.duration = elapsed
	}
	if report.Energy != nil && *report.Energy >= 0 {
		result.energy = report.Energy
	}
	if report.HeartRateAvg != nil && *report.HeartRateAvg > 0 && *report.HeartRateAvg <= 300 {
		result.heart = report.HeartRateAvg
	}
	return result
}

func workoutSection(lang string, days []time.Time, workouts []workout, err error, modern bool, state *pageState) wire.Section {
	section := wire.Section{Key: "workouts", Title: tr(lang, "workouts.title")}
	if err != nil {
		section.Items = []wire.Component{secondary("workouts-status", tr(lang, "workouts.unavailable"))}
		return section
	}
	if len(workouts) == 0 {
		state.Offset = 0
		section.Items = []wire.Component{secondary("workouts-status", tr(lang, "workouts.empty"))}
		return section
	}

	counts, durations := workoutTotals(workouts)
	countTrend, _ := trend(lang, days, "trend-workout-count", tr(lang, "workouts.count"), "workouts", wire.ChartKindBar, counts, modern)
	section.Items = append(section.Items, countTrend)
	if chart, ok := trend(lang, days, "trend-workout-duration", tr(lang, "workouts.duration"), "min", wire.ChartKindBar, durations, modern); ok {
		section.Items = append(section.Items, chart)
	}

	state.Offset = min(state.Offset/devices.UIPageSize, (len(workouts)-1)/devices.UIPageSize) * devices.UIPageSize
	end := min(len(workouts), state.Offset+devices.UIPageSize)
	for _, workout := range workouts[state.Offset:end] {
		section.Items = append(section.Items, workoutRow(lang, workout))
	}
	if state.Offset > 0 {
		section.Items = append(section.Items, workoutPageButton(lang, "workouts.newer", state.Offset-devices.UIPageSize))
	}
	if end < len(workouts) {
		section.Items = append(section.Items, workoutPageButton(lang, "workouts.older", end))
	}
	return section
}

func workoutTotals(workouts []workout) (map[string]float64, map[string]float64) {
	counts, durations := make(map[string]float64), make(map[string]float64)
	missing := make(map[string]bool)
	for _, workout := range workouts {
		counts[workout.day]++
		if workout.duration > 0 {
			durations[workout.day] += workout.duration / 60
		} else {
			missing[workout.day] = true
		}
	}
	for day := range missing {
		delete(durations, day)
	}
	return counts, durations
}

func workoutRow(lang string, workout workout) wire.Component {
	detail := []string{workout.day}
	if workout.duration > 0 {
		detail = append(detail, measurement(lang, workout.duration/60, "min"))
	}
	if workout.energy != nil {
		detail = append(detail, measurement(lang, *workout.energy, "kcal"))
	}
	if workout.heart != nil {
		detail = append(detail, tr(lang, "workouts.average", "value", measurement(lang, *workout.heart, "bpm")))
	}
	return wire.Component{Type: "row", Title: workoutTitle(lang, workout.activity), Subtitle: strings.Join(detail, " · ")}
}

func workoutTitle(lang, name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "running":
		return tr(lang, "workout.running")
	case "walking":
		return tr(lang, "workout.walking")
	case "cycling":
		return tr(lang, "workout.cycling")
	case "swimming":
		return tr(lang, "workout.swimming")
	case "hiking":
		return tr(lang, "workout.hiking")
	case "yoga":
		return tr(lang, "workout.yoga")
	case "strength training":
		return tr(lang, "workout.strength")
	case "interval training":
		return tr(lang, "workout.interval")
	default:
		return tr(lang, "workout.other")
	}
}

func workoutPageButton(lang, key string, offset int) wire.Component {
	return wire.Component{
		Type: "button", Title: tr(lang, key),
		Action: &wire.Action{ID: actionWorkouts, Values: map[string]string{"offset": strconv.Itoa(offset)}},
	}
}
