package travel

import (
	"cmp"
	"slices"
	"time"
)

// first and last refer to the plans defining the two outer boundaries.
// An appointment inside a longer booking cannot shorten the occupied span.
type occupiedPeriod struct {
	start, end  time.Time
	first, last string
}

func combineOccupied(periods []occupiedPeriod) []occupiedPeriod {
	slices.SortFunc(periods, func(a, b occupiedPeriod) int {
		return cmp.Or(a.start.Compare(b.start), b.end.Compare(a.end), cmp.Compare(a.first, b.first))
	})
	result := periods[:0]
	for _, p := range periods {
		if len(result) == 0 || p.start.After(result[len(result)-1].end) {
			result = append(result, p)
			continue
		}
		current := &result[len(result)-1]
		if p.end.After(current.end) {
			current.end, current.last = p.end, p.last
		}
	}
	return result
}

func (day *OpeningDay) find(q ActivitySearch, z zones, occupied []occupiedPeriod) []Opening {
	var start, end, preferred time.Time
	start, day.Problem = z.instant(day.Date, q.Earliest, q.Zone)
	if day.Problem != "" {
		return nil
	}
	end, day.Problem = z.instant(day.Date, q.Latest, q.Zone)
	if day.Problem != "" {
		return nil
	}
	if !end.After(start) {
		day.Problem = Backwards
		return nil
	}
	if q.Preferred != "" {
		preferred, day.Problem = z.instant(day.Date, q.Preferred, q.Zone)
		if day.Problem != "" {
			return nil
		}
	}
	var options []Opening
	cursor := start
	previous := ""
	loc := start.Location()
	consider := func(until time.Time, next string) {
		if !until.After(cursor) {
			return
		}
		open, close := cursor.In(loc), until.In(loc)
		// Some historical zone offsets include seconds. Round inward to
		// representable local minutes, never into the required transfer time.
		if s := open.Second(); s > 0 {
			open = open.Add(time.Duration(60-s) * time.Second)
		}
		close = close.Add(-time.Duration(close.Second()) * time.Second)
		free := int(close.Sub(open) / time.Minute)
		if free < 1 {
			return
		}
		day.FreeMinutes += free
		day.LongestMinutes = max(day.LongestMinutes, free)
		if free < q.Minutes {
			return
		}
		length := time.Duration(q.Minutes) * time.Minute
		slot := Opening{Date: day.Date, Opens: open, Closes: close, Start: open, AfterID: previous, BeforeID: next}
		if !preferred.IsZero() {
			latest := close.Add(-length)
			switch {
			case preferred.After(latest):
				slot.Start = latest
			case preferred.After(open):
				slot.Start = preferred
			}
			slot.Distance = int(preferred.Sub(slot.Start).Abs() / time.Minute)
		}
		slot.End = slot.Start.Add(length)
		options = append(options, slot)
	}
	for _, p := range occupied {
		if p.end.Before(start) {
			continue
		}
		if !p.start.Before(end) {
			break
		}
		consider(p.start, p.first)
		if !p.end.Before(cursor) {
			cursor, previous = p.end, p.last
		}
		if !cursor.Before(end) {
			break
		}
	}
	consider(end, "")
	day.Matches = len(options)
	return options
}

// Store an explicit UTC offset only where a repeated wall minute needs
// disambiguation. Resolve the result again before allocating a record ID.
func openingClock(z zones, at time.Time, name string) (string, error) {
	day, clock := at.Format(time.DateOnly), at.Format("15:04")
	resolved, reason := z.instant(day, clock, name)
	if reason == AmbiguousClock {
		clock = at.Format("15:04-07:00")
		resolved, reason = z.instant(day, clock, name)
	}
	if reason != "" || !resolved.Equal(at) {
		return "", ErrActivity
	}
	return clock, nil
}

func activityFields(choice Opening, q ActivitySearch, tripID string) (map[string]any, error) {
	z := zones{}
	start, err := openingClock(z, choice.Start, q.Zone)
	if err != nil {
		return nil, err
	}
	end, err := openingClock(z, choice.End, q.Zone)
	if err != nil {
		return nil, err
	}
	values := map[string]any{
		"trip": tripID, "date": choice.Start.Format(time.DateOnly), "start_time": start, "start_zone": q.Zone,
		"end_date": choice.End.Format(time.DateOnly), "end_time": end, "end_zone": q.Zone,
	}
	if q.Place != "" {
		values["place"] = q.Place
	}
	return values, nil
}
