package activity

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
	"github.com/nwverse/persona-extensions/extensions/health/internal/healthapi"
)

var phoneMetrics = []devices.DataType{
	devices.TypeSteps, devices.TypeActiveEnergy, devices.TypeSleep, devices.TypeHeartRate,
}

// CachedSummary is the opted-in snapshot for the selected phone. It keeps the
// capture zone because the stored date buckets cannot be moved to another day.
type CachedSummary struct {
	AsOf       time.Time
	TimeZone   string
	WindowDays int
	Rows       json.RawMessage
}

type readings struct {
	state      devices.Availability
	slow       bool
	incomplete bool
	blocked    map[devices.DataType]bool
	values     map[string]map[devices.DataType]float64
	asOf       time.Time
}

func (a *Activity) phoneReadings(ctx context.Context, days []time.Time, now time.Time, loc *time.Location) readings {
	if a.phone == nil {
		return readings{state: devices.AvailabilityUnknown}
	}
	reader, err := a.phone.SelectedSummaries(ctx)
	if err != nil {
		return a.phoneFailure(ctx, err, now)
	}
	result := readings{
		state: devices.AvailabilityReady, blocked: make(map[devices.DataType]bool),
		values: make(map[string]map[devices.DataType]float64, len(days)),
	}
	var kinds []devices.DataType
	for _, kind := range phoneMetrics {
		if reader.CanRead(kind) {
			kinds = append(kinds, kind)
		} else {
			result.blocked[kind] = true
		}
	}
	if len(kinds) == 0 {
		return readings{state: devices.AvailabilityPermissionRequired}
	}
	// The relay produces one aggregate for a requested time window and
	// serializes reads on the phone. Read newest days first so a slow read
	// still leaves the user with the most recent confirmed values.
	for i := len(days) - 1; i >= 0; i-- {
		day := days[i]
		from := dayStart(day, loc)
		until := dayStart(day.AddDate(0, 0, 1), loc)
		if now.Before(until) {
			until = now
		}
		if !until.After(from) {
			continue
		}
		values, err := reader.Read(ctx, from, until, kinds)
		if len(values) != 0 {
			result.values[day.Format(time.DateOnly)] = values
		}
		if err != nil {
			failure := a.phoneFailure(ctx, err, now)
			if failure.state != devices.AvailabilityUnknown || errors.Is(err, devices.ErrDeviceMismatch) || len(result.values) == 0 {
				return failure
			}
			result.incomplete = true
			break
		}
	}
	if !reader.IsCurrent() {
		return readings{state: devices.AvailabilityUnknown}
	}
	return result
}

func (a *Activity) phoneFailure(ctx context.Context, err error, now time.Time) readings {
	result := readings{state: devices.AvailabilityUnknown, slow: errors.Is(err, context.DeadlineExceeded)}
	var unavailable *devices.UnavailableError
	if !errors.As(err, &unavailable) {
		return result
	}
	result.state = unavailable.Availability
	if a.cached == nil || (result.state != devices.AvailabilityOffline && result.state != devices.AvailabilityUnpaired) ||
		unavailable.DeviceID == "" || a.phone.SelectedDevice() != unavailable.DeviceID {
		return result
	}
	snapshot, err := a.cached(ctx, unavailable.DeviceID, now)
	if err != nil || snapshot.AsOf.IsZero() || a.phone.SelectedDevice() != unavailable.DeviceID {
		return result
	}
	if values, _, ok := snapshot.dailyValues(); ok {
		result.asOf, result.values = snapshot.AsOf, values
	}
	return result
}

func (s CachedSummary) dailyValues() (map[string]map[devices.DataType]float64, map[string]float64, bool) {
	var rows map[string]struct {
		Protein      *float64 `json:"protein"`
		Steps        *float64 `json:"steps"`
		ActiveEnergy *float64 `json:"active_energy"`
		SleepHours   *float64 `json:"sleep"`
		HeartRate    *struct {
			Average *float64 `json:"average"`
		} `json:"heart_rate"`
	}
	if err := json.Unmarshal(s.Rows, &rows); err != nil || rows == nil || s.WindowDays < 1 {
		return nil, nil, false
	}
	loc := time.UTC
	if s.TimeZone != "" {
		var err error
		loc, err = time.LoadLocation(s.TimeZone)
		if err != nil {
			return nil, nil, false
		}
	}
	last := calendarDate(s.AsOf, loc)
	firstDay := last.AddDate(0, 0, 1-s.WindowDays).Format(time.DateOnly)
	lastDay := last.Format(time.DateOnly)
	result := make(map[string]map[devices.DataType]float64)
	protein := make(map[string]float64)
	for day, row := range rows {
		if day < firstDay || day > lastDay {
			continue
		}
		values := make(map[devices.DataType]float64, len(phoneMetrics))
		if row.Protein != nil && *row.Protein >= 0 {
			protein[day] = *row.Protein
		}
		if row.Steps != nil && *row.Steps >= 0 {
			values[devices.TypeSteps] = *row.Steps
		}
		if row.ActiveEnergy != nil && *row.ActiveEnergy >= 0 {
			values[devices.TypeActiveEnergy] = *row.ActiveEnergy
		}
		if row.SleepHours != nil && *row.SleepHours >= 0 && *row.SleepHours <= 24 {
			values[devices.TypeSleep] = *row.SleepHours * 60
		}
		if row.HeartRate != nil && row.HeartRate.Average != nil && *row.HeartRate.Average > 0 {
			values[devices.TypeHeartRate] = *row.HeartRate.Average
		}
		if len(values) != 0 {
			result[day] = values
		}
	}
	return result, protein, true
}

func (a *Activity) HealthStatus(ctx context.Context, req healthapi.StatusRequest) (healthapi.Status, error) {
	loc := req.Location
	if loc == nil {
		loc = a.location
	}
	today := calendarDate(req.Now, loc)
	day := today.Format(time.DateOnly)
	data := a.phoneReadings(ctx, []time.Time{today}, req.Now, loc)
	if data.slow && data.asOf.IsZero() {
		return healthapi.Status{}, context.DeadlineExceeded
	}

	detail := readingStatus(req.Locale, data, loc)
	if !data.asOf.IsZero() {
		// Readings can predate today when the phone is offline.
		day = ""
		for date := range data.values {
			if date > day {
				day = date
			}
		}
		if day != "" {
			detail += " · " + day
		}
	} else if data.state.Ready() && len(data.values) == 0 && !data.incomplete {
		detail = tr(req.Locale, "summary.empty")
	} else if data.state.Ready() && !data.incomplete {
		detail = tr(req.Locale, "summary.today")
	}

	for _, kind := range phoneMetrics {
		if value, ok := data.values[day][kind]; ok {
			if kind == devices.TypeSleep {
				detail += " · " + tr(req.Locale, "metric.sleep")
			}
			return healthapi.Status{
				Ready: true, Detail: detail, Value: measurement(req.Locale, value, kind.Unit()),
			}, nil
		}
	}
	return healthapi.Status{Detail: detail}, nil
}

func calendarDate(now time.Time, loc *time.Location) time.Time {
	y, m, d := now.In(loc).Date()
	return time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
}

func dayStart(day time.Time, loc *time.Location) time.Time {
	y, m, d := day.Date()
	boundary := time.Date(y, m, d, 0, 0, 0, 0, loc)
	if boundary.Year() != y || boundary.Month() != m || boundary.Day() != d {
		// Some zones move the clock forward at midnight.
		if _, transition := boundary.ZoneBounds(); !transition.IsZero() {
			return transition
		}
	}
	return boundary
}
