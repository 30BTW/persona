package travel

import (
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"
)

func sundaySearch() ActivitySearch {
	return ActivitySearch{From: "2026-03-08", Minutes: 90, Title: "Museum", Place: "Central square"}
}

func addBlock(t *testing.T, f *fixture, name, day, start, end string) string {
	t.Helper()
	return f.add(t, "plan", name, map[string]any{"date": day, "start_time": start, "end_time": end})
}

func mustOpenings(t *testing.T, f *fixture, q ActivitySearch) OpeningReport {
	t.Helper()
	r, err := f.open(t).Openings(q)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func TestOpeningsMergeOverlapsApplyBothBuffersAndAddOneStop(t *testing.T) {
	f := makeTrip(t, "Europe/Paris")
	q := sundaySearch()
	long := addBlock(t, f, "Station", q.From, "08:50", "11:00")
	addBlock(t, f, "Inside", q.From, "09:25", "09:45")
	addBlock(t, f, "Next", q.From, "10:55", "11:20")
	train := addBlock(t, f, "Train", q.From, "14:20", "16:00")
	f.add(t, "plan", "Stay", map[string]any{"date": q.From, "start_time": "08:00", "end_time": "20:00", "allow_overlap": true, "cost": 80})
	f.add(t, "pack", "Coat", map[string]any{"packed": true})
	before := snapshot(t, f)
	r := mustOpenings(t, f, q)
	if before != snapshot(t, f) || r.Buffer != 45 || r.Parallel != 1 || r.Matches != 1 || len(r.Options) != 1 || len(r.Days) != 1 {
		t.Fatalf("unexpected plan or mutation: %+v", r)
	}
	option := r.Options[0]
	if option.Start.Format("15:04") != "12:05" || option.End.Format("15:04") != "13:35" ||
		!option.Start.Equal(option.Opens) || !option.End.Equal(option.Closes) ||
		option.BeforeID != train || option.AfterID == long || option.AfterID == "" ||
		r.Days[0].FreeMinutes != 165 || r.Days[0].LongestMinutes != 90 || option.Preview == "" {
		t.Fatalf("wrong opening or rounded tight transfer: %+v / %+v", option, r.Days)
	}
	saved, err := f.open(t).AddActivity(f.b, fixed.Add(time.Hour), q, option.Preview)
	if err != nil {
		t.Fatal(err)
	}
	real := f.open(t).Report()
	i := slices.IndexFunc(real.Plans, func(p Plan) bool { return p.ID == saved.ID })
	if i < 0 || len(real.Plans) != 6 || real.Totals.Packed != 1 || real.Totals.Tight != 0 ||
		real.Plans[i].Title != q.Title || real.Plans[i].Place != q.Place || !real.Plans[i].Start.Equal(option.Start) ||
		!real.Plans[i].End.Equal(option.End) || real.Plans[i].Cost != "" || real.Plans[i].Duration != 90 {
		t.Fatalf("unexpected saved activity: %+v", real)
	}
	after := snapshot(t, f)
	if _, err := f.open(t).AddActivity(f.b, fixed, q, option.Preview); !errors.Is(err, ErrStale) || after != snapshot(t, f) {
		t.Fatal("lost reply duplicated a local plan", err)
	}
	if fresh := mustOpenings(t, f, q); fresh.Matches != 0 || fresh.Days[0].LongestMinutes != 75 {
		t.Fatal("saved plan not blocking refreshed search", fresh)
	}
}

func TestOpeningsUseActualInstantsAndPreferNearestStart(t *testing.T) {
	f := makeTrip(t, "Europe/Paris")
	q := sundaySearch()
	q.Zone = "Europe/London"
	q.Preferred = "11:45"
	// The prior civil date in California still blocks the next morning in London.
	f.add(t, "plan", "Late", map[string]any{"date": "2026-03-07", "start_time": "22:30", "start_zone": "America/Los_Angeles", "end_date": "2026-03-08", "end_time": "01:30"})
	f.add(t, "plan", "Lunch", map[string]any{"date": q.From, "start_time": "13:45", "end_time": "14:45"})
	q.Minutes = 45
	r := mustOpenings(t, f, q)
	if r.Matches != 2 || r.Options[0].Opens.Format("15:04") != "10:15" || r.Options[0].Closes.Format("15:04") != "12:00" ||
		r.Options[0].Start.Format("15:04") != "11:15" || r.Options[0].Distance != 30 ||
		r.Options[1].Start.Format("15:04") != "14:30" || r.Options[1].Distance != 165 {
		t.Fatalf("cross-zone windows: %+v", r)
	}
	q.Preferred = "16:10"
	r = mustOpenings(t, f, q)
	if r.Options[0].Distance != 0 || r.Options[0].Start.Format("15:04") != "16:10" || r.Options[0].End.Format("15:04") != "16:55" {
		t.Fatal("did not prioritize closest start", r.Options)
	}
}

func TestOpeningsDateOnlyRangesAndUnknownPlans(t *testing.T) {
	f := makeTrip(t, "UTC")
	q := sundaySearch()
	q.From, q.Through = "2026-03-07", "2026-03-10"
	f.add(t, "plan", "Festival", map[string]any{"date": "2026-03-08", "end_date": "2026-03-09"})
	f.add(t, "plan", "Stay", map[string]any{"date": q.From, "end_date": q.Through, "allow_overlap": true})
	r := mustOpenings(t, f, q)
	if r.Matches != 2 || r.Parallel != 1 || len(r.Days) != 4 ||
		r.Days[1].AllDay != 1 || r.Days[2].AllDay != 1 || r.Days[0].FreeMinutes != 540 || r.Days[3].Matches != 1 {
		t.Fatalf("inclusive date-only block: %+v", r)
	}
	missing := f.add(t, "plan", "No date", map[string]any{})
	incomplete := f.add(t, "plan", "No finish", map[string]any{"date": q.From, "start_time": "09:00"})
	blocked := mustOpenings(t, f, q)
	if blocked.Unresolved != 2 || blocked.Matches != 0 || len(blocked.Options) != 0 || len(blocked.Days) != 0 ||
		!slices.Contains(blocked.ReviewIDs, missing) || !slices.Contains(blocked.ReviewIDs, incomplete) {
		t.Fatal("incomplete trip produced a free time claim", blocked)
	}
	if _, err := f.open(t).AddActivity(f.b, fixed, q, r.Options[0].Preview); !errors.Is(err, ErrStale) {
		t.Fatal(err)
	}
}

func TestOpeningsClockChangesPreserveElapsedMinutes(t *testing.T) {
	f := makeTrip(t, "America/New_York")
	q := sundaySearch()
	q.Earliest, q.Latest = "01:30", "04:00"
	spring := mustOpenings(t, f, q)
	if spring.Matches != 1 || spring.Days[0].FreeMinutes != 90 || spring.Options[0].End.Format("15:04") != "04:00" {
		t.Fatal(spring)
	}
	q.Earliest = "02:30"
	gap := mustOpenings(t, f, q)
	if gap.Matches != 0 || gap.Days[0].Problem != MissingClock {
		t.Fatal(gap)
	}
	f.edit(t, f.id, map[string]any{"start": "2026-10-31", "end": "2026-11-02"})
	q.From = "2026-11-01"
	q.Earliest, q.Latest = "01:15", "03:00"
	fold := mustOpenings(t, f, q)
	if fold.Matches != 0 || fold.Days[0].Problem != AmbiguousClock {
		t.Fatal(fold)
	}
	q.Earliest, q.Minutes = "01:15-04:00", 60
	repeated := mustOpenings(t, f, q)
	if repeated.Matches != 1 || repeated.Days[0].FreeMinutes != 165 ||
		repeated.Options[0].Start.Format("15:04-07:00") != "01:15-04:00" ||
		repeated.Options[0].End.Format("15:04-07:00") != "01:15-05:00" {
		t.Fatal(repeated)
	}
	_, err := f.open(t).AddActivity(f.b, fixed, q, repeated.Options[0].Preview)
	if err != nil {
		t.Fatal(err)
	}
	saved := f.open(t).Report().Plans[0]
	if !saved.Timed() || saved.Duration != 60 || saved.StartClock != "01:15-04:00" || saved.EndClock != "01:15-05:00" {
		t.Fatal("lost offset at a repeated minute", saved)
	}
}

func TestOpeningsBindEverySavedFieldAndTheRelevantTrip(t *testing.T) {
	f := makeTrip(t, "UTC")
	q := sundaySearch()
	r := mustOpenings(t, f, q)
	token := r.Options[0].Preview
	before := snapshot(t, f)
	for i, mutate := range []func(*ActivitySearch){
		func(p *ActivitySearch) { p.Title = "Other" }, func(p *ActivitySearch) { p.Place = "Other" },
		func(p *ActivitySearch) { p.Minutes++ }, func(p *ActivitySearch) { p.Zone = "Europe/London" },
		func(p *ActivitySearch) { p.Through = "2026-03-09" }, func(p *ActivitySearch) { p.Earliest = "08:55" },
		func(p *ActivitySearch) { p.Latest = "17:00" }, func(p *ActivitySearch) { p.Preferred = "09:00" },
	} {
		other := q
		mutate(&other)
		if _, err := f.open(t).AddActivity(f.b, fixed, other, token); !errors.Is(err, ErrStale) || snapshot(t, f) != before {
			t.Fatal("accepted altered proposal", i, err)
		}
	}
	other := f.add(t, "trip", "Elsewhere", map[string]any{})
	f.add(t, "plan", "Elsewhere", map[string]any{"trip": other, "date": q.From})
	if _, err := f.open(t).AddActivity(f.b, fixed, q, token); err != nil {
		t.Fatal("unrelated trip invalidated selection", err)
	}
}

func TestOpeningsRejectInvalidDatesMissingConfigurationAndLongSpans(t *testing.T) {
	disabled := makeTrip(t, "")
	if _, err := disabled.open(t).Openings(sundaySearch()); !errors.Is(err, ErrDisabled) {
		t.Fatal(err)
	}
	f := makeTrip(t, "UTC")
	f.edit(t, f.id, map[string]any{"end": "2026-04-30"})
	for _, patch := range []func(*ActivitySearch){
		func(q *ActivitySearch) { q.Minutes = 0 }, func(q *ActivitySearch) { q.Minutes = 1441 },
		func(q *ActivitySearch) { q.From = "2026-03-06" }, func(q *ActivitySearch) { q.From = "2026-02-30" },
		func(q *ActivitySearch) { q.Through = "2026-03-07" }, func(q *ActivitySearch) { q.Through = "2026-03-22" },
		func(q *ActivitySearch) { q.Zone = "Local" }, func(q *ActivitySearch) { q.Place = "\nextra" },
		func(q *ActivitySearch) { q.Title = fmt.Sprintf("%0201d", 1) }, func(q *ActivitySearch) { q.Title = "" },
	} {
		q := sundaySearch()
		patch(&q)
		if _, err := f.open(t).Openings(q); err == nil {
			t.Fatal("invalid request:", q)
		}
	}
	q := sundaySearch()
	q.Title, q.Place = "", ""
	if r := mustOpenings(t, f, q); r.Options[0].Preview != "" {
		t.Fatal("untitled search offered a write")
	}
}
