package activity

import (
	"context"
	"time"

	"github.com/nwverse/persona-extensions/extensions/health/internal/devices"
)

type PhoneDay struct {
	Date   string   `json:"date"`
	Steps  *float64 `json:"steps"`
	Energy *float64 `json:"active_energy_kcal"`
	Sleep  *float64 `json:"sleep_minutes"`
	Heart  *float64 `json:"average_heart_rate_bpm"`
}

type PhoneSummary struct {
	Selected     bool                      `json:"selected"`
	Status       string                    `json:"status"`
	Availability devices.Availability      `json:"availability"`
	Source       string                    `json:"source,omitempty"`
	AsOf         time.Time                 `json:"as_of,omitzero"`
	CacheZone    string                    `json:"cache_timezone,omitempty"`
	TimedOut     bool                      `json:"timed_out,omitempty"`
	Incomplete   bool                      `json:"incomplete,omitempty"`
	Blocked      map[devices.DataType]bool `json:"blocked,omitempty"`
	Steps        *float64                  `json:"total_steps"`
	Energy       *float64                  `json:"total_active_energy_kcal"`
	Sleep        *float64                  `json:"total_sleep_minutes"`
	Heart        *float64                  `json:"mean_daily_heart_rate_bpm"`
	RecordedDays map[devices.DataType]int  `json:"recorded_days"`
	Daily        []PhoneDay                `json:"daily"`
	// Protein has separate provenance even when activity came from a live phone.
	Protein     map[string]float64 `json:"-"`
	ProteinAsOf time.Time          `json:"-"`
}

func metric(values map[devices.DataType]float64, kind devices.DataType) *float64 {
	if v, ok := values[kind]; ok {
		return &v
	}
	return nil
}

func (a *Activity) ReadSummary(ctx context.Context, end, now time.Time, count int, live bool, budget time.Duration) PhoneSummary {
	last := calendarDate(end, a.location)
	days := make([]time.Time, count)
	for i := range days {
		days[i] = last.AddDate(0, 0, 1-count+i)
	}
	result, values := a.summaryValues(ctx, days, now, live, budget)
	totals := map[devices.DataType]float64{}
	result.RecordedDays = map[devices.DataType]int{}
	for _, day := range days {
		date := day.Format(time.DateOnly)
		v := values[date]
		for _, kind := range phoneMetrics {
			if value, ok := v[kind]; ok {
				totals[kind] += value
				result.RecordedDays[kind]++
			}
		}
		result.Daily = append(result.Daily, PhoneDay{
			Date: date, Steps: metric(v, devices.TypeSteps), Energy: metric(v, devices.TypeActiveEnergy),
			Sleep: metric(v, devices.TypeSleep), Heart: metric(v, devices.TypeHeartRate),
		})
	}
	result.Steps = metric(totals, devices.TypeSteps)
	result.Energy = metric(totals, devices.TypeActiveEnergy)
	result.Sleep = metric(totals, devices.TypeSleep)
	if n := result.RecordedDays[devices.TypeHeartRate]; n > 0 {
		mean := totals[devices.TypeHeartRate] / float64(n)
		result.Heart = &mean
	}
	return result
}

func (a *Activity) summaryValues(ctx context.Context, days []time.Time, now time.Time, live bool, budget time.Duration) (PhoneSummary, map[string]map[devices.DataType]float64) {
	unknown := PhoneSummary{Status: "unavailable", Availability: devices.AvailabilityUnknown}
	if a.phone == nil || a.phone.LoadSelection(ctx) != nil {
		return unknown, nil
	}
	selected := a.phone.SelectedDevice()
	if selected == "" {
		return PhoneSummary{Status: "not_selected", Availability: devices.AvailabilityNoDevice}, nil
	}
	result := unknown
	result.Selected = true
	data := readings{state: devices.AvailabilityUnknown}
	if live {
		probe, cancel := context.WithTimeout(ctx, budget)
		defer cancel()
		reply := make(chan readings, 1)
		go a.sendLiveSummary(probe, days, now, reply)
		select {
		case data = <-reply:
		case <-probe.Done():
			data.slow = true
		}
		result.Availability = data.state
		result.TimedOut = data.slow
		result.Incomplete = data.incomplete
		result.Blocked = data.blocked
		switch data.state {
		case devices.AvailabilityPermissionDenied, devices.AvailabilityPermissionRequired:
			result.Status = "unauthorized"
			return result, nil
		case devices.AvailabilityReady:
			result.Status, result.Source = "live", "live"
		}
	} else {
		result.Status = "selected"
	}

	// The relay has no protein type. Only a fresh, opted-in daily snapshot
	// can supply it. Never replace a live no-record result with a cached value.
	if a.cached != nil && (!live || data.state.Ready() || data.state == devices.AvailabilityOffline || data.state == devices.AvailabilityUnpaired || data.slow) {
		snapshot, err := a.cached(ctx, selected, now)
		if err == nil && !snapshot.AsOf.IsZero() {
			if cached, protein, ok := snapshot.dailyValues(); ok {
				result.CacheZone = snapshot.TimeZone
				if result.CacheZone == "" {
					result.CacheZone = "UTC"
				}
				result.Protein, result.ProteinAsOf = protein, snapshot.AsOf
				if !data.state.Ready() {
					result.Status, result.Source, result.AsOf = "offline_cached", "offline_cache", snapshot.AsOf
					data.values = cached
				}
			}
		}
	}
	if a.phone.SelectedDevice() != selected {
		return unknown, nil
	}
	return result, data.values
}

func (a *Activity) sendLiveSummary(ctx context.Context, days []time.Time, now time.Time, reply chan<- readings) {
	// A relay may still be cancelling at the deadline. Keep the local cache
	// read on the caller's context and let this buffered send finish separately.
	live := Activity{phone: a.phone, location: a.location}
	reply <- live.phoneReadings(ctx, days, now, a.location)
}
