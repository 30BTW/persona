package main

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
	"github.com/nwverse/persona-extensions/extensions/health/internal/strength"
)

type workoutArgs struct {
	ID       strength.WorkoutID  `json:"workout_id"`
	Start    string              `json:"start_date"`
	End      string              `json:"end_date"`
	Exercise strength.ExerciseID `json:"exercise_id"`
	Query    string              `json:"query"`
	Limit    *int                `json:"limit"`
	Cursor   string              `json:"cursor"`
}

func (svc *service) readWorkouts(ctx context.Context, st *strength.Strength, raw wire.MCPToolArguments) (any, error) {
	var a workoutArgs
	if err := readArgs(raw, &a); err != nil {
		return nil, err
	}
	ctx = strength.BoundedHistory(ctx)
	if a.ID != "" {
		if a.Start != "" || a.End != "" || a.Exercise != "" || a.Query != "" || a.Limit != nil {
			return nil, errReadArgs
		}
		detail, err := st.ReadWorkout(ctx, a.ID)
		if err != nil {
			return nil, err
		}
		if detail == nil {
			return map[string]bool{"found": false}, nil
		}
		return svc.withPhoneLinks(ctx, st, detail, a.Cursor)
	}
	limit := 10
	if a.Limit != nil {
		limit = *a.Limit
	}
	f := strength.WorkoutFilter{ExerciseID: a.Exercise, Query: a.Query}
	if a.Start != "" {
		start, err := time.ParseInLocation(time.DateOnly, a.Start, st.Location())
		if err != nil {
			return nil, errReadArgs
		}
		f.From = start
	}
	if a.End != "" {
		end, err := time.ParseInLocation(time.DateOnly, a.End, st.Location())
		if err != nil || end.Before(f.From) {
			return nil, errReadArgs
		}
		f.Until = end.AddDate(0, 0, 1)
	}
	result, err := st.ReadWorkouts(ctx, f, limit, a.Cursor)
	if errors.Is(err, strength.ErrInvalidState) {
		return nil, errReadArgs
	}
	return result, err
}

type linkedWorkout struct {
	Found         bool                       `json:"found"`
	Workout       *strength.WorkoutDetail    `json:"workout"`
	PhoneWorkouts []phoneWorkoutMeasurements `json:"phone_workouts"`
	LinkStatus    string                     `json:"phone_link_status"`
	NextCursor    string                     `json:"next_cursor,omitempty"`
}

// This reads retained phone reports only. It never requests a new sync or
// re-submits a report. A missing or ambiguous link is not a zero measurement.
func (svc *service) withPhoneLinks(ctx context.Context, st *strength.Strength, detail *strength.WorkoutDetail, cursor string) (any, error) {
	result := linkedWorkout{Found: true, Workout: detail, PhoneWorkouts: []phoneWorkoutMeasurements{}, LinkStatus: "unavailable"}
	d := svc.currentDevices()
	if d == nil || d.WorkoutReceipts() == nil {
		return result, nil
	}
	page, err := d.WorkoutReceipts().ReceiptWindow(ctx, cursor)
	if errors.Is(err, devices.ErrInvalidQuery) {
		return nil, errReadArgs
	}
	if err != nil {
		return result, nil
	}
	result.NextCursor = page.NextCursor
	result.LinkStatus = "none"
	if page.HasMore || cursor != "" {
		result.LinkStatus = "no_match_on_page"
	}
	w := strength.Workout{ID: detail.ID, Start: detail.Start, End: detail.End}
	for _, receipt := range page.Items {
		var phone *compatWorkoutReport
		if len(receipt.CompatRaw) > 0 {
			phone, err = decodePhoneStrengthWorkout(receipt)
		} else {
			phone, err = svc.phoneStrengthWorkout(ctx, receipt.WorkoutID)
		}
		if err != nil {
			return nil, err
		}
		if phone == nil {
			continue
		}
		linked, ambiguous, err := st.PhoneLink(ctx, w, phone.Start, phone.End)
		if err != nil {
			return nil, err
		}
		if ambiguous {
			result.LinkStatus = "ambiguous"
		}
		if !linked {
			continue
		}
		result.PhoneWorkouts = append(result.PhoneWorkouts, phoneWorkoutMeasurements{
			DeviceWorkoutID: phone.ID, StrengthWorkoutID: w.ID, Start: phone.Start, End: phone.End, DurationSeconds: phone.Duration,
			AverageHeartRate: phone.HeartRateAvg, MaximumHeartRate: phone.HeartRateMax, ActiveEnergy: phone.Energy, Distance: phone.Distance, ElevationGain: phone.ElevationGain,
		})
	}
	if len(result.PhoneWorkouts) > 0 {
		result.LinkStatus = "linked"
	}
	return result, nil
}
