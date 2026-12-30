package main

import (
	"context"
	"slices"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"

	"github.com/nwverse/persona-extensions/extensions/health/internal/activity"
	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
	"github.com/nwverse/persona-extensions/extensions/health/internal/intake"
	"github.com/nwverse/persona-extensions/extensions/health/internal/strength"
)

type summaryArgs struct {
	Window string `json:"window"`
	Days   *int   `json:"days"`
	Date   string `json:"date"`
	Live   bool   `json:"include_live_phone"`
}

func (a summaryArgs) bounds(now time.Time, loc *time.Location) (time.Time, int, error) {
	days := 1
	switch a.Window {
	case "today":
	case "7d":
		days = 7
	default:
		return time.Time{}, 0, errReadArgs
	}
	if a.Days != nil {
		days = *a.Days
	}
	if days < 1 || days > 30 {
		return time.Time{}, 0, errReadArgs
	}
	end := now.In(loc)
	if a.Date != "" {
		// Resolve noon so a DST transition at midnight cannot move the end date.
		date, err := time.ParseInLocation(time.DateOnly+" 15", a.Date+" 12", loc)
		if err != nil || date.Format(time.DateOnly) != a.Date || date.Year() < 1 {
			return time.Time{}, 0, errReadArgs
		}
		end = date
	}
	return end, days, nil
}

func (svc *service) readSummary(ctx context.Context, st *strength.Strength, raw wire.MCPToolArguments) (any, error) {
	a := summaryArgs{Window: "today", Live: true}
	if err := readArgs(raw, &a); err != nil {
		return nil, err
	}
	loc, now := svc.currentLocation(), svc.clock.Now()
	end, days, err := a.bounds(now, loc)
	if err != nil {
		return nil, err
	}
	in := svc.currentIntake()
	if in == nil {
		return nil, intake.ErrUnavailable
	}
	items, err := in.Items(ctx)
	if err != nil {
		return nil, err
	}
	dashboard, err := in.DashboardAt(ctx, end, loc, days)
	if err != nil {
		return nil, err
	}
	ctx = strength.BoundedHistory(ctx)
	training, err := st.ReadSummary(ctx, dashboard.From, dashboard.Until)
	if err != nil {
		return nil, err
	}
	d := svc.currentDevices()
	workouts, err := summarizeReceipts(ctx, d, st, dashboard.From, dashboard.Until)
	if err != nil {
		return nil, err
	}
	phone := activity.New(d, svc.currentOfflineCache().activitySummary, svc.clock, loc).ReadSummary(ctx, end, now, days, a.Live, homeDeviceBudget)
	water, protein := summarizeIntake(dashboard, items, phone)
	window := "custom"
	if days == 1 {
		window = "today"
	} else if days == 7 {
		window = "7d"
	}
	return map[string]any{
		"timezone": dashboard.Zone, "start_date": dashboard.Days[0].Date, "end_date": dashboard.Days[days-1].Date,
		"days": days, "window": window, "water": water, "protein": protein, "strength": training,
		"phone": phone, "devices_workouts": workouts,
	}, nil
}

type intakeDay struct {
	Date   string   `json:"date"`
	Amount *float64 `json:"amount"`
}

type intakeTotals struct {
	Source       string      `json:"source"`
	AsOf         time.Time   `json:"as_of,omitzero"`
	Timezone     string      `json:"timezone,omitempty"`
	Total        *float64    `json:"total"`
	DailyAverage *float64    `json:"daily_average"`
	RecordedDays int         `json:"recorded_days"`
	Daily        []intakeDay `json:"daily"`
}

type intakeSummary struct {
	Enabled      bool   `json:"enabled"`
	Unit         string `json:"unit"`
	DailyGoal    int    `json:"daily_goal"`
	AverageBasis string `json:"average_basis"`
	intakeTotals
	Phone         *intakeTotals `json:"phone,omitempty"`
	Deduplication string        `json:"deduplication,omitempty"`
}

func (s *intakeTotals) add(date string, value float64, present bool) {
	day := intakeDay{Date: date}
	if present {
		day.Amount = &value
		s.RecordedDays++
		if s.Total == nil {
			s.Total = new(float64)
		}
		*s.Total += value
		avg := *s.Total / float64(s.RecordedDays)
		s.DailyAverage = &avg
	}
	s.Daily = append(s.Daily, day)
}

func summarizeIntake(board intake.Dashboard, state intake.ItemState, phone activity.PhoneSummary) (intakeSummary, intakeSummary) {
	water := intakeSummary{Enabled: slices.Contains(state.Items, intake.ItemWater), Unit: "ml", DailyGoal: board.Water.Goal, AverageBasis: "recorded_days"}
	protein := intakeSummary{Enabled: slices.Contains(state.Items, intake.ItemProtein), Unit: "g", DailyGoal: board.Protein.Goal, AverageBasis: "recorded_days",
		Deduplication: "local_only_phone_may_include_synced_protein_do_not_add",
		Phone:         &intakeTotals{Source: "unavailable"}}
	water.Source, protein.Source = "local", "local"
	if !phone.ProteinAsOf.IsZero() {
		protein.Phone.Source = "offline_cache"
		protein.Phone.AsOf = phone.ProteinAsOf
		protein.Phone.Timezone = phone.CacheZone
	}
	for _, day := range board.Days {
		water.add(day.Date, day.Water.Float64(), day.WaterRecorded)
		protein.add(day.Date, day.Protein.Float64(), day.ProteinRecorded)
		value, ok := phone.Protein[day.Date]
		protein.Phone.add(day.Date, value, ok)
	}
	return water, protein
}

type receiptSummary struct {
	Count     int `json:"count"`
	Linked    int `json:"linked_strength_workouts"`
	Ambiguous int `json:"ambiguous_strength_workouts"`
}

func summarizeReceipts(ctx context.Context, d *devices.Devices, st *strength.Strength, from, until time.Time) (*receiptSummary, error) {
	if d == nil || d.WorkoutReceipts() == nil {
		return nil, nil
	}
	intervals, err := d.WorkoutReceipts().Intervals(ctx, from, until)
	if err != nil {
		return nil, err
	}
	out := &receiptSummary{Count: len(intervals)}
	for _, row := range intervals {
		if !row.Strength {
			continue
		}
		id, ambiguous, err := st.LinkedWorkout(ctx, row.Start, row.End)
		if err != nil {
			return nil, err
		}
		if ambiguous {
			out.Ambiguous++
		} else if id != "" {
			out.Linked++
		}
	}
	return out, nil
}
