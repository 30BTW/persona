package travel

import (
	"slices"
	"testing"
	"time"
)

// Independently mark each minute of a small morning. This catches a lost
// boundary when a nested booking shares an end or two transfer buffers touch.
func TestOpeningsAgreeWithMinuteCalendar(t *testing.T) {
	date := "2026-03-08"
	at := time.Date(2026, 3, 8, 9, 0, 0, 0, time.UTC)
	blocks := [][2]int{{-30, 5}, {5, 20}, {10, 15}, {28, 52}, {50, 61}, {80, 83}, {100, 140}}
	for mask := 0; mask < 1<<len(blocks); mask++ {
		var periods []occupiedPeriod
		var busy [120]bool
		for i, b := range blocks {
			if mask&(1<<i) == 0 {
				continue
			}
			periods = append(periods, occupiedPeriod{
				start: at.Add(time.Minute * time.Duration(b[0])), end: at.Add(time.Minute * time.Duration(b[1])),
			})
			for m := max(0, b[0]); m < min(len(busy), b[1]); m++ {
				busy[m] = true
			}
		}
		slices.Reverse(periods)
		combined := combineOccupied(periods)
		for _, duration := range []int{1, 8, 30, 120} {
			day := OpeningDay{Date: date}
			q := ActivitySearch{From: date, Zone: "UTC", Earliest: "09:00", Latest: "11:00", Minutes: duration}
			choices := day.find(q, zones{"UTC": time.UTC}, combined)
			count, longest, free := 0, 0, 0
			for i := 0; i < len(busy); {
				if busy[i] {
					i++
					continue
				}
				begin := i
				for i < len(busy) && !busy[i] {
					i++
				}
				free += i - begin
				longest = max(longest, i-begin)
				if i-begin < duration {
					continue
				}
				if len(choices) <= count || !choices[count].Start.Equal(at.Add(time.Minute*time.Duration(begin))) ||
					!choices[count].Closes.Equal(at.Add(time.Minute*time.Duration(i))) ||
					choices[count].End.Sub(choices[count].Start) != time.Minute*time.Duration(duration) {
					t.Fatalf("mask %d duration %d missed [%d,%d): %+v", mask, duration, begin, i, choices)
				}
				count++
			}
			if day.Problem != "" || count != day.Matches || count != len(choices) || day.FreeMinutes != free || day.LongestMinutes != longest {
				t.Fatalf("mask %d duration %d: %+v, want %d matches %d free %d longest", mask, duration, day, count, free, longest)
			}
		}
	}
}

func TestActivityBoundaryClockErrorsStayOnTheAffectedDate(t *testing.T) {
	f := makeTrip(t, "America/New_York")
	q := sundaySearch()
	q.From, q.Through = "2026-03-07", "2026-03-09"
	q.Earliest, q.Latest, q.Preferred, q.Minutes = "01:00", "05:00", "02:45", 30
	r := mustOpenings(t, f, q)
	if r.Matches != 2 || r.Days[1].Problem != MissingClock || r.Options[0].Date != q.From ||
		r.Options[1].Date != q.Through || r.Options[0].Distance != 0 {
		t.Fatal("one skipped minute hid other dates or was silently normalized", r)
	}
	q.Latest = "00:30"
	r = mustOpenings(t, f, q)
	if r.Matches != 0 || r.Days[0].Problem != Backwards {
		t.Fatal("overnight search window accepted", r)
	}
}

func TestActivityIncludesBothAdjacentDatesWhenBuffersSpillPastMidnight(t *testing.T) {
	f := makeTrip(t, "UTC")
	q := sundaySearch()
	q.Earliest, q.Latest = "00:00", "23:59"
	first := addBlock(t, f, "Arrive", "2026-03-07", "23:00", "23:40")
	last := addBlock(t, f, "Depart", "2026-03-09", "00:15", "00:55")
	r := mustOpenings(t, f, q)
	if len(r.Options) != 1 || r.Options[0].Opens.Format("15:04") != "00:25" ||
		r.Options[0].Closes.Format("15:04") != "23:30" || r.Options[0].AfterID != first || r.Options[0].BeforeID != last {
		t.Fatal("connection lost at local midnight", r)
	}
}
