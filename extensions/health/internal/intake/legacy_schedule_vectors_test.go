package intake

import (
	"testing"
	"time"
)

// TestLegacyWaterScheduleDifferentialVectors carries the reference table from
// server/internal/modules/health/health_water_plan_test.go. The extension cannot
// import that package (isolation), so the verified inputs and expected outputs
// are copied as data. It covers quiet-window boundaries, restart/catch-up,
// snooze, weekends, goal completion and both DST transitions.
func TestLegacyWaterScheduleDifferentialVectors(t *testing.T) {
	base := "2026-11-16T10:00:00Z"
	at := func(value string) time.Time {
		parsed, err := time.Parse(time.RFC3339, value)
		if err != nil {
			t.Fatal(err)
		}
		return parsed
	}
	water := func(value string, ml int) []Entry {
		return []Entry{{Kind: KindWater, Amount: AmountFromTenths(int64(ml) * 10), At: at(value)}}
	}
	type change func(*WaterSettings, *ReminderState, *[]Entry, **time.Location)
	tests := []struct {
		name, now, want, reason, zone string
		change                        change
	}{
		{"saved zone", base, "2026-11-16T11:00:00Z", "", "Asia/Tokyo", func(c *WaterSettings, _ *ReminderState, _ *[]Entry, _ **time.Location) {
			c.Start, c.End = "20:00", "22:00"
		}},
		{"invalid order", base, "", "invalid", "UTC", func(c *WaterSettings, _ *ReminderState, _ *[]Entry, _ **time.Location) { c.Start = "22:00" }},
		{"equal window", base, "", "invalid", "UTC", func(c *WaterSettings, _ *ReminderState, _ *[]Entry, _ **time.Location) { c.End = c.Start }},
		{"bad clock", base, "", "invalid", "UTC", func(c *WaterSettings, _ *ReminderState, _ *[]Entry, _ **time.Location) { c.Start = "9:00" }},
		{"inclusive start", "2026-11-16T09:00:00Z", "2026-11-16T09:00:00Z", "", "UTC", nil},
		{"inclusive end", "2026-11-16T21:00:00Z", "2026-11-16T21:00:00Z", "", "UTC", nil},
		{"first at start", "2026-11-16T07:00:00Z", "2026-11-16T09:00:00Z", "", "UTC", nil},
		{"drink restarts interval", base, "2026-11-16T10:30:00Z", "", "UTC", func(_ *WaterSettings, _ *ReminderState, rows *[]Entry, _ **time.Location) {
			*rows = water("2026-11-16T09:30:00Z", 250)
		}},
		{"reminder later than drink", base, "2026-11-16T10:45:00Z", "", "UTC", func(_ *WaterSettings, state *ReminderState, rows *[]Entry, _ **time.Location) {
			state.Last = at("2026-11-16T09:45:00Z")
			*rows = water("2026-11-16T09:30:00Z", 250)
		}},
		{"drink later than reminder", base, "2026-11-16T10:50:00Z", "", "UTC", func(_ *WaterSettings, state *ReminderState, rows *[]Entry, _ **time.Location) {
			state.Last = at("2026-11-16T09:45:00Z")
			*rows = water("2026-11-16T09:50:00Z", 250)
		}},
		{"old events do not delay morning", "2026-11-16T08:00:00Z", "2026-11-16T09:00:00Z", "", "UTC", func(_ *WaterSettings, state *ReminderState, _ *[]Entry, _ **time.Location) {
			state.Last = at("2026-11-15T21:00:00Z")
		}},
		{"snooze overrides interval", base, "2026-11-16T10:10:00Z", "", "UTC", func(_ *WaterSettings, state *ReminderState, _ *[]Entry, _ **time.Location) {
			state.Last = at("2026-11-16T09:55:00Z")
			state.Snooze = at("2026-11-16T10:10:00Z")
		}},
		{"computed after end", "2026-11-16T20:30:00Z", "2026-11-17T09:00:00Z", "closed", "UTC", func(_ *WaterSettings, state *ReminderState, _ *[]Entry, _ **time.Location) {
			state.Last = at("2026-11-16T20:20:00Z")
		}},
		{"snooze after end", "2026-11-16T20:45:00Z", "2026-11-17T09:00:00Z", "closed", "UTC", func(_ *WaterSettings, state *ReminderState, _ *[]Entry, _ **time.Location) {
			state.Snooze = at("2026-11-16T21:15:00Z")
		}},
		{"Saturday", "2026-11-14T12:00:00Z", "2026-11-16T09:00:00Z", "weekend", "UTC", func(c *WaterSettings, _ *ReminderState, _ *[]Entry, _ **time.Location) { c.Weekends = false }},
		{"Sunday", "2026-11-15T12:00:00Z", "2026-11-16T09:00:00Z", "weekend", "UTC", func(c *WaterSettings, _ *ReminderState, _ *[]Entry, _ **time.Location) { c.Weekends = false }},
		{"Friday overflow", "2026-11-13T21:30:00Z", "2026-11-16T09:00:00Z", "closed", "UTC", func(c *WaterSettings, _ *ReminderState, _ *[]Entry, _ **time.Location) { c.Weekends = false }},
		{"goal reached", base, "2026-11-17T09:00:00Z", "done", "UTC", func(_ *WaterSettings, _ *ReminderState, rows *[]Entry, _ **time.Location) {
			*rows = water(base, 2000)
		}},
		{"goal ignored when stop disabled", base, "2026-11-16T11:00:00Z", "", "UTC", func(c *WaterSettings, _ *ReminderState, rows *[]Entry, _ **time.Location) {
			c.StopWhenDone = false
			*rows = water(base, 2000)
		}},
		{"Friday goal skips weekend", "2026-11-13T10:00:00Z", "2026-11-16T09:00:00Z", "done", "UTC", func(c *WaterSettings, _ *ReminderState, rows *[]Entry, _ **time.Location) {
			c.Weekends = false
			*rows = water("2026-11-13T09:30:00Z", 2100)
		}},
		{"disabled", base, "", "off", "UTC", func(c *WaterSettings, _ *ReminderState, _ *[]Entry, _ **time.Location) { c.Remind = false }},
		{"one catch-up", base, base, "", "UTC", func(_ *WaterSettings, state *ReminderState, _ *[]Entry, _ **time.Location) {
			state.Last = at("2026-11-15T10:00:00Z")
		}},
		{"no catch-up after window", "2026-11-16T22:00:00Z", "2026-11-17T09:00:00Z", "closed", "UTC", nil},
		{"spring DST window", "2026-03-08T06:30:00Z", "2026-03-08T13:00:00Z", "", "America/New_York", nil},
		{"fall DST window", "2026-11-01T05:30:00Z", "2026-11-01T14:00:00Z", "", "America/New_York", nil},
		{"local midnight excludes yesterday", "2026-03-09T04:00:00Z", "2026-03-09T13:00:00Z", "", "America/New_York", func(_ *WaterSettings, _ *ReminderState, rows *[]Entry, _ **time.Location) {
			*rows = water("2026-03-09T03:59:59Z", 2000)
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			settings := DefaultSettings().Water
			settings.Remind = true
			state := ReminderState{}
			var entries []Entry
			location, err := time.LoadLocation(tt.zone)
			if err != nil {
				t.Fatal(err)
			}
			if tt.change != nil {
				tt.change(&settings, &state, &entries, &location)
			}
			got := scheduleWater(settings, state, entries, at(tt.now), location)
			if got.Reason != tt.reason {
				t.Fatalf("reason = %q, want %q (next %v)", got.Reason, tt.reason, got.Next)
			}
			if tt.want == "" {
				if !got.Next.IsZero() {
					t.Fatalf("next = %v, want zero", got.Next)
				}
			} else if !got.Next.Equal(at(tt.want)) {
				t.Fatalf("next = %v, want %s", got.Next, tt.want)
			}
		})
	}
}
