package intake

import (
	"fmt"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func soleOccurrence(t *testing.T, state ReminderState) ReminderOccurrence {
	t.Helper()
	if len(state.Occurrences) != 1 {
		t.Fatalf("occurrences = %d, want 1", len(state.Occurrences))
	}
	for _, occ := range state.Occurrences {
		return occ
	}
	t.Fatal("unreachable")
	return ReminderOccurrence{}
}

// TestDueClampsOccurrenceExpiryInOwnerTimezone verifies that passing a UTC
// timestamp to Due clamps the reminder occurrence's ExpiresAt against the
// configured End clock in the owner's timezone (in.location), rather than UTC.
func TestDueClampsOccurrenceExpiryInOwnerTimezone(t *testing.T) {
	t.Run("positive_offset_clamps_to_local_end", func(t *testing.T) {
		loc := time.FixedZone("UTC+8", 8*3600)
		localNow := time.Date(2026, 12, 23, 20, 30, 0, 0, loc)
		utcNow := localNow.UTC() // 12:30 UTC

		env := newTestEnv(t, utcNow, loc)
		env.store.settings = DefaultSettings()
		env.store.settings.Water.Remind = true
		env.store.settings.Water.Start = "09:00"
		env.store.settings.Water.End = "21:00"
		env.store.settings.Water.Interval = 90
		env.store.reminder = ReminderState{Last: utcNow.Add(-2 * time.Hour)}

		if err := env.intake.Due(t.Context(), utcNow); err != nil {
			t.Fatal(err)
		}
		got, err := env.store.LoadReminder(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		occ := soleOccurrence(t, got)
		want := time.Date(2026, 12, 23, 21, 0, 0, 0, loc).UTC()
		if !occ.ExpiresAt.Equal(want) {
			t.Fatalf("ExpiresAt = %v, want %v (local 21:00)", occ.ExpiresAt, want)
		}
	})

	t.Run("negative_offset_does_not_truncate_at_utc_end", func(t *testing.T) {
		loc := time.FixedZone("UTC-8", -8*3600)
		localNow := time.Date(2026, 12, 23, 12, 30, 0, 0, loc)
		utcNow := localNow.UTC() // 20:30 UTC (30m before 21:00 UTC, but 8.5h before 21:00 local)

		env := newTestEnv(t, utcNow, loc)
		env.store.settings = DefaultSettings()
		env.store.settings.Water.Remind = true
		env.store.settings.Water.Start = "09:00"
		env.store.settings.Water.End = "21:00"
		env.store.settings.Water.Interval = 120
		env.store.reminder = ReminderState{Last: utcNow.Add(-3 * time.Hour)}

		if err := env.intake.Due(t.Context(), utcNow); err != nil {
			t.Fatal(err)
		}
		got, err := env.store.LoadReminder(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		occ := soleOccurrence(t, got)
		want := localNow.Add(2 * time.Hour).UTC()
		if !occ.ExpiresAt.Equal(want) {
			t.Fatalf("ExpiresAt = %v, want %v (2h window, not truncated at 21:00 UTC)", occ.ExpiresAt, want)
		}
	})
}

// TestDueOccurrenceExpiryInvariantToNowLocationProperty checks that Due derives
// the exact same ExpiresAt whether now carries in.location, time.UTC, or an
// arbitrary unrelated Location, and always caps it by the owner's local End.
func TestDueOccurrenceExpiryInvariantToNowLocationProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ownerOffsetHours := rapid.IntRange(-12, 14).Draw(rt, "ownerOffsetHours")
		otherOffsetHours := rapid.IntRange(-12, 14).Draw(rt, "otherOffsetHours")
		ownerLoc := time.FixedZone("owner", ownerOffsetHours*3600)
		otherLoc := time.FixedZone("other", otherOffsetHours*3600)

		startHour := rapid.IntRange(6, 12).Draw(rt, "startHour")
		endHour := rapid.IntRange(startHour+2, 23).Draw(rt, "endHour")
		interval := rapid.IntRange(30, 180).Draw(rt, "interval")
		minuteOfWindow := rapid.IntRange(0, (endHour-startHour)*60-1).Draw(rt, "minuteOfWindow")

		localNow := time.Date(2026, 12, 23, startHour, 0, 0, 0, ownerLoc).Add(time.Duration(minuteOfWindow) * time.Minute)
		settings := DefaultSettings()
		settings.Water.Remind = true
		settings.Water.Start = fmt.Sprintf("%02d:00", startHour)
		settings.Water.End = fmt.Sprintf("%02d:00", endHour)
		settings.Water.Interval = interval
		settings.Water.Weekends = true

		runWith := func(now time.Time) time.Time {
			env := newTestEnv(t, now, ownerLoc)
			env.store.settings = settings
			env.store.reminder = ReminderState{Last: now.Add(-time.Duration(interval+60) * time.Minute)}
			if err := env.intake.Due(t.Context(), now); err != nil {
				rt.Fatalf("Due failed: %v", err)
			}
			st, err := env.store.LoadReminder(t.Context())
			if err != nil {
				rt.Fatalf("LoadReminder failed: %v", err)
			}
			return soleOccurrence(t, st).ExpiresAt
		}

		expLocal := runWith(localNow)
		expUTC := runWith(localNow.UTC())
		expOther := runWith(localNow.In(otherLoc))

		if !expLocal.Equal(expUTC) {
			rt.Fatalf("ExpiresAt mismatch local=%v utc=%v (ownerOffset=%d start=%d end=%d localNow=%v)",
				expLocal, expUTC, ownerOffsetHours, startHour, endHour, localNow)
		}
		if !expLocal.Equal(expOther) {
			rt.Fatalf("ExpiresAt mismatch local=%v other=%v", expLocal, expOther)
		}
		localEnd := time.Date(2026, 12, 23, endHour, 0, 0, 0, ownerLoc).UTC()
		if expUTC.After(localEnd) {
			rt.Fatalf("ExpiresAt %v exceeds owner local End %v", expUTC, localEnd)
		}
	})
}
