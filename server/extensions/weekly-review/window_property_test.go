package weeklyreview

import (
	"math/rand/v2"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
)

func findMidnightGap(loc *time.Location, year int) (time.Time, bool) {
	for month := time.January; month <= time.December; month++ {
		for day := 1; day <= 31; day++ {
			civil := time.Date(year, month, day, 0, 0, 0, 0, time.UTC)
			if civil.Month() != month {
				break
			}
			ds := dayStart(year, month, day, loc)
			if ds.Day() == day && ds.Month() == month && ds.Hour() != 0 {
				return civil, true
			}
		}
	}
	return time.Time{}, false
}

func findOffsetChange(loc *time.Location, year int) (time.Time, bool) {
	_, previousOffset := time.Date(year, time.January, 1, 0, 0, 0, 0, loc).Zone()
	for day := 1; day <= 366; day++ {
		at := time.Date(year, time.January, 1, 0, 0, 0, 0, loc).AddDate(0, 0, day)
		_, offset := at.Zone()
		if offset != previousOffset {
			return at, true
		}
		previousOffset = offset
	}
	return time.Time{}, false
}

func TestWeeklyWindowPropertiesAcrossZonesAndDST(t *testing.T) {
	const seeds = 16
	gapZones := []string{"America/Havana", "America/Santiago", "Asia/Beirut", "Africa/Cairo", "Atlantic/Azores"}
	dstZones := []string{"America/New_York", "Europe/Berlin", "America/Havana", "America/Santiago", "Australia/Lord_Howe", "Pacific/Chatham"}
	zones := []string{"UTC", "Asia/Shanghai", "Asia/Kathmandu", "America/New_York", "Europe/Berlin", "Australia/Lord_Howe"}
	altZoneNames := []string{"UTC", "Asia/Shanghai", "Pacific/Honolulu", "America/Havana"}
	altZones := make([]*time.Location, 0, len(altZoneNames))
	for _, name := range altZoneNames {
		alt, err := time.LoadLocation(name)
		must(t, err)
		altZones = append(altZones, alt)
	}
	var midnightGaps, dstCrossings, reanchored, isoWeekRejected int
	for seed := range seeds {
		r := rand.New(rand.NewPCG(uint64(4201+seed), uint64(8801+seed)))
		var loc *time.Location
		var end time.Time
		switch seed % 3 {
		case 0:
			var err error
			loc, err = time.LoadLocation(gapZones[(seed/3)%len(gapZones)])
			must(t, err)
			gap, ok := findMidnightGap(loc, 2025+seed%4)
			if !ok {
				t.Fatalf("seed %d: no midnight gap in %s", seed, loc)
			}
			end = time.Date(gap.Year(), gap.Month(), gap.Day(), 17+seed%5, 0, 0, 0, loc).AddDate(0, 0, 6)
		case 1:
			var err error
			loc, err = time.LoadLocation(dstZones[(seed/3)%len(dstZones)])
			must(t, err)
			change, ok := findOffsetChange(loc, 2025+seed%4)
			if !ok {
				t.Fatalf("seed %d: no offset change in %s", seed, loc)
			}
			end = time.Date(change.Year(), change.Month(), change.Day(), 15+seed%8, 0, 0, 0, loc).AddDate(0, 0, 3)
		default:
			var err error
			loc, err = time.LoadLocation(zones[seed%len(zones)])
			must(t, err)
			end = time.Date(2025+seed%4, time.Month(1+seed%12), 1+seed%28, 12+r.IntN(12), r.IntN(60), 0, 0, loc)
		}
		from, to, id, _ := windowAt(end, loc)
		if from.In(loc).Hour() == 1 {
			midnightGaps++
		}
		_, fromOffset := from.Zone()
		_, toOffset := to.Zone()
		if fromOffset != toOffset {
			dstCrossings++
		}
		var messages []wire.ActivityHour
		total := 0
		for day := range windowDays {
			date := civilDate(from).AddDate(0, 0, day)
			morning := 1 + r.IntN(4)
			messages = append(messages, wire.ActivityHour{Date: date.Format(time.DateOnly), Hour: 9, Count: morning})
			total += morning
			if day < windowDays-1 {
				evening := 1 + r.IntN(4)
				messages = append(messages, wire.ActivityHour{Date: date.Format(time.DateOnly), Hour: 22, Count: evening})
				total += evening
			}
		}
		inputs := facts{assistantOn: true, messages: messages}
		pages, sources := pagesOf("en", loc, from, to, inputs)
		rev := reviewData{ID: id, State: reviewStateReady, Version: 1, From: stamp(from, loc), To: stamp(to, loc), Title: "Week", UpdatedAt: stamp(to, loc), Pages: pages, Sources: sources}
		stored, ok := savedWindow(rev)
		if !ok {
			t.Fatalf("seed %d %s: window %s..%s rejected", seed, loc, rev.From, rev.To)
		}
		gotFrom, gotTo, moved, ok := preparedWindow(rev, loc)
		if !ok || moved || !gotFrom.Equal(from) || !gotTo.Equal(to) {
			t.Fatalf("seed %d %s: preparedWindow in same zone returned (%s, %s, moved=%v, ok=%v)",
				seed, loc, gotFrom.Format(time.RFC3339), gotTo.Format(time.RFC3339), moved, ok)
		}
		rhythm := pageOf(pages, reviewPageKindRhythm)
		if len(rhythm.Days) != windowDays {
			t.Fatalf("seed %d %s: rhythm days = %d, want %d", seed, loc, len(rhythm.Days), windowDays)
		}
		gridTotal := 0
		for day := range windowDays {
			wantDate := stored.first.AddDate(0, 0, day).Format(time.DateOnly)
			if rhythm.Days[day].Date != wantDate {
				t.Fatalf("seed %d %s: rhythm day %d = %s, want %s", seed, loc, day, rhythm.Days[day].Date, wantDate)
			}
			for hour := range 24 {
				gridTotal += rhythm.Days[day].Hours[hour]
			}
		}
		if gridTotal != total {
			t.Fatalf("seed %d: grid total %d, want %d", seed, gridTotal, total)
		}
		if !validWeek(id.String()) {
			t.Fatalf("seed %d: invalid week %s", seed, id)
		}
		for _, altLoc := range altZones {
			wantFrom, wantTo, wantID, _ := windowAt(to, altLoc)
			altFrom, altTo, altMoved, altOK := preparedWindow(rev, altLoc)
			if wantID != rev.ID {
				if altOK {
					t.Fatalf("seed %d %s->%s: accepted ISO week change %s->%s", seed, loc, altLoc, rev.ID, wantID)
				}
				isoWeekRejected++
				continue
			}
			if !altOK || !altFrom.Equal(wantFrom) || !altTo.Equal(wantTo) {
				t.Fatalf("seed %d %s->%s: preparedWindow (%s, %s, moved=%v, ok=%v), want (%s, %s)",
					seed, loc, altLoc, altFrom.Format(time.RFC3339), altTo.Format(time.RFC3339), altMoved, altOK,
					wantFrom.Format(time.RFC3339), wantTo.Format(time.RFC3339))
			}
			if altMoved {
				reanchored++
				rebuilt := rev
				rebuilt.From, rebuilt.To = stamp(altFrom, altLoc), stamp(altTo, altLoc)
				if _, ok := savedWindow(rebuilt); !ok {
					t.Fatalf("seed %d %s->%s: rebuilt window %s..%s invalid", seed, loc, altLoc, rebuilt.From, rebuilt.To)
				}
				if _, _, againMoved, againOK := preparedWindow(rebuilt, altLoc); !againOK || againMoved {
					t.Fatalf("seed %d %s->%s: rebuilt window not stable (moved=%v ok=%v)", seed, loc, altLoc, againMoved, againOK)
				}
			}
		}
	}
	if midnightGaps == 0 || dstCrossings == 0 || reanchored == 0 || isoWeekRejected == 0 {
		t.Fatalf("insufficient generated coverage: gaps=%d crossings=%d reanchored=%d isoWeekRejected=%d",
			midnightGaps, dstCrossings, reanchored, isoWeekRejected)
	}
}
