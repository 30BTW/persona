package main

import (
	"slices"
	"time"
)

// A civil date can begin after midnight, contain two midnights or have
// no elapsed time at all. Some historical rollbacks even break a date
// into disjoint pieces. Keep the actual instants for each requested date.
type importDate struct {
	civil time.Time
	spans []interval
}

type busyDate struct {
	Date             string `json:"date"`
	Skipped          bool   `json:"skipped"`
	WindowMinutes    int    `json:"window_minutes"`
	PublishedSeconds int64  `json:"published_window_seconds"`
	BusyMinutes      int    `json:"busy_minutes"`
	AddedMinutes     int    `json:"additional_minutes"`
	ReservedMinutes  int    `json:"reserved_minutes"`
}

func intersection(a, b interval) (interval, bool) {
	overlap := interval{max(a.start, b.start), min(a.end, b.end)}
	return overlap, overlap.start < overlap.end
}

// On a segment with a constant offset, a local date is a translation of
// a 24-hour civil interval. Intersect with the segment where that offset
// actually applies. The same transition walk resolves exact event times.
func zoneSegments(first, limit time.Time, loc *time.Location, visit func(interval, int64) error) error {
	for n := 0; first.Before(limit); n++ {
		if n >= 12 {
			return errBusyClock
		}
		local := first.In(loc)
		_, offset := local.Zone()
		_, until := local.ZoneBounds()
		if until.IsZero() || until.After(limit) {
			until = limit
		}
		if !until.After(first) {
			return errBusyClock
		}
		if err := visit(interval{first.Unix(), until.Unix()}, int64(offset)); err != nil {
			return err
		}
		first = until
	}
	return nil
}

func dateSpans(day time.Time, loc *time.Location) ([]interval, error) {
	tomorrow := day.AddDate(0, 0, 1)
	var spans []interval
	err := zoneSegments(day.Add(-26*time.Hour), tomorrow.Add(26*time.Hour), loc, func(segment interval, offset int64) error {
		translated := interval{day.Unix() - offset, tomorrow.Unix() - offset}
		span, ok := intersection(translated, segment)
		if !ok {
			return nil
		}
		if span.start%60 != 0 || span.end%60 != 0 || time.Unix(span.start, 0).UTC().Year() < 1 || time.Unix(span.end, 0).UTC().Year() >= 9999 {
			return errBusyClock
		}
		spans = append(spans, span)
		return nil
	})
	if err != nil {
		return nil, err
	}
	parts, _ := combineBusy(spans, 0)
	return parts, nil
}

func (r *busyReader) selectDates(from, until time.Time) error {
	for day := from; day.Before(until); day = day.AddDate(0, 0, 1) {
		parts, err := dateSpans(day, r.home)
		if err != nil {
			return err
		}
		r.dates = append(r.dates, importDate{civil: day, spans: parts})
		r.windows = append(r.windows, parts...)
	}
	r.windows, r.result.WindowMinutes = combineBusy(r.windows, 0)
	return nil
}

// A DATE has no clock time to resolve. Directly select the local dates
// in its half-open interval, whether or not either midnight exists.
func (r *busyReader) includeDates(first, until time.Time) error {
	if !until.After(first) || until.Year() >= 9999 {
		return errBusyFormat
	}
	r.result.AllDay++
	count := len(r.busy)
	for _, d := range r.dates {
		if !d.civil.Before(first) && d.civil.Before(until) {
			r.busy = append(r.busy, d.spans...)
		}
	}
	if count == len(r.busy) {
		r.result.Outside++
	} else if first.Before(r.dates[0].civil) || until.After(r.dates[len(r.dates)-1].civil.AddDate(0, 0, 1)) {
		r.result.Clipped++
	}
	return nil
}

// combineBusy compacts its input in place. Keep the exact intervals
// intact for per-day counts. Optional joins stay inside selected dates,
// even if a clock rollback temporarily crossed the date boundary.
func (r *busyReader) joinSelected(exact []interval) ([]interval, int) {
	if len(r.windows) <= 1 || r.result.Join == 0 {
		return combineBusy(slices.Clone(exact), r.result.Join)
	}
	var joined []interval
	total := 0
	for _, window := range r.windows {
		var within []interval
		for _, span := range exact {
			if part, ok := intersection(window, span); ok {
				within = append(within, part)
			}
		}
		combined, minutes := combineBusy(within, r.result.Join)
		joined = append(joined, combined...)
		total += minutes
	}
	return joined, total
}

func coveredSeconds(day importDate, intervals []interval) int64 {
	var seconds int64
	for _, window := range day.spans {
		for _, span := range intervals {
			if span.end <= window.start {
				continue
			}
			if span.start >= window.end {
				break
			}
			if part, ok := intersection(window, span); ok {
				seconds += part.end - part.start
			}
		}
	}
	return seconds
}

func (r *busyReader) dailyBreakdown(out *busyReport, published, exact, joined []interval) {
	for _, day := range r.dates {
		row := busyDate{Date: day.civil.Format(time.DateOnly), Skipped: len(day.spans) == 0,
			WindowMinutes:    int(coveredSeconds(day, day.spans) / 60),
			PublishedSeconds: coveredSeconds(day, published),
			BusyMinutes:      int(coveredSeconds(day, exact) / 60),
			ReservedMinutes:  int(coveredSeconds(day, joined) / 60)}
		row.AddedMinutes = row.ReservedMinutes - row.BusyMinutes
		out.PublishedSeconds += row.PublishedSeconds
		out.Dates = append(out.Dates, row)
	}
	out.PublishedMinutes = int(out.PublishedSeconds / 60)
	out.PartialPublication = out.FreeBusy > 0 && out.PublishedSeconds < int64(out.WindowMinutes)*60
}
