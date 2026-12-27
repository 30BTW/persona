package main

import (
	"cmp"
	"math"
	"slices"
	"time"
)

type outingValues struct {
	Low           float64 `json:"temperature_low"`
	High          float64 `json:"temperature_high"`
	Gust          float64 `json:"peak_gust"`
	Precipitation float64 `json:"peak_hourly_precipitation_percent"`
}

type outingChoice struct {
	Number        int           `json:"number,omitempty"`
	Start         time.Time     `json:"start"`
	End           time.Time     `json:"end"`
	Status        string        `json:"status"`
	Reasons       []string      `json:"reasons,omitempty"`
	SampleFrom    time.Time     `json:"sample_from,omitzero"`
	SampleThrough time.Time     `json:"sample_through,omitzero"`
	Hours         int           `json:"overlapping_hours,omitempty"`
	Values        *outingValues `json:"values,omitempty"`
	rawGust       float64
}

type outingDay struct {
	Date       string         `json:"date"`
	Considered int            `json:"considered"`
	Incomplete int            `json:"incomplete"`
	Outside    int            `json:"outside_forecast"`
	Excluded   int            `json:"outside_preferences"`
	Matches    int            `json:"matches"`
	Missing    map[string]int `json:"missing_counts,omitempty"`
	Exclusions map[string]int `json:"preference_counts,omitempty"`
	Best       *outingChoice  `json:"best,omitempty"`
}

type outingReport struct {
	City            string         `json:"city"`
	Zone            string         `json:"time_zone"`
	Source          string         `json:"source"`
	ReadAt          time.Time      `json:"read_at"`
	AsOf            time.Time      `json:"as_of"`
	TemperatureUnit string         `json:"temperature_unit"`
	GustUnit        string         `json:"gust_unit"`
	Limits          outingLimits   `json:"preferences"`
	Windows         []outingChoice `json:"windows,omitempty"`
	Ranking         []int          `json:"ranked_window_numbers,omitempty"`
	Days            []outingDay    `json:"days,omitempty"`
	BestDate        string         `json:"best_date,omitempty"`
}

func (s outingSeries) local(unix int64) time.Time { return time.Unix(unix, 0).In(s.zone) }

// Align with the provider's hourly series even in a zone with a non-whole
// hour offset. Unix seconds before the first sample need floor division.
func (s outingSeries) floorHour(unix int64) int64 {
	rest := (unix - s.first) % secondsPerHour
	if rest < 0 {
		rest += secondsPerHour
	}
	return unix - rest
}

func (w *outingChoice) note(reason string) {
	if !slices.Contains(w.Reasons, reason) {
		w.Reasons = append(w.Reasons, reason)
	}
}

// Temperature is instantaneous. Use both bounding observations of every
// touched hour, including partial hours. Precipitation and gusts at the
// right endpoint describe the preceding hour, so skip the leftmost pair.
func (s outingSeries) evaluate(period outingInterval, now time.Time, limits outingLimits, cfg Config) outingChoice {
	w := outingChoice{Start: period.start.In(s.zone), End: period.end.In(s.zone)}
	if w.Start.Before(now) {
		w.Status = "past"
		return w
	}
	from := s.floorHour(w.Start.Unix())
	through := s.floorHour(w.End.Unix()-1) + secondsPerHour
	if from < s.first || through > s.last {
		w.Status = "outside_forecast"
		return w
	}
	w.SampleFrom = s.local(from)
	w.SampleThrough = s.local(through)
	w.Hours = int((through - from) / secondsPerHour)
	low, high := math.Inf(1), math.Inf(-1)
	var gust, precip float64
	for at := from; at <= through; at += secondsPerHour {
		p, ok := s.points[at]
		if !ok {
			w.note("hour")
			continue
		}
		if !p.temperature.OK {
			w.note("temperature")
		} else {
			low, high = min(low, p.temperature.Value), max(high, p.temperature.Value)
		}
		if at == from {
			continue
		}
		if !p.precipitation.OK {
			w.note("precipitation")
		} else {
			precip = max(precip, p.precipitation.Value)
		}
		if !p.gust.OK {
			w.note("gust")
		} else {
			gust = max(gust, p.gust.Value)
		}
	}
	if len(w.Reasons) > 0 {
		w.Status = "incomplete"
		return w
	}
	if limits.Minimum != nil && low < *limits.Minimum {
		w.note("too_cold")
	}
	if limits.Maximum != nil && high > *limits.Maximum {
		w.note("too_warm")
	}
	if limits.Precipitation != nil && precip > *limits.Precipitation {
		w.note("precipitation")
	}
	if limits.Gust != nil && gust > *limits.Gust {
		w.note("gust")
	}
	w.Status = "match"
	if len(w.Reasons) > 0 {
		w.Status = "outside_preferences"
	}
	w.rawGust = gust
	w.Values = &outingValues{
		Low: cfg.tempUnit().temp(low), High: cfg.tempUnit().temp(high),
		Precipitation: precip, Gust: cfg.windUnit().wind(gust),
	}
	return w
}

// Only eligible windows enter this ordering. Keep raw gusts until after
// comparison so changing display units cannot break ties differently.
func compareOutingChoices(a, b outingChoice) int {
	return cmp.Or(cmp.Compare(a.Values.Precipitation, b.Values.Precipitation),
		cmp.Compare(a.rawGust, b.rawGust), a.Start.Compare(b.Start), cmp.Compare(a.Number, b.Number))
}

func (s outingSeries) compare(q outingRequest, now time.Time, cfg Config) outingReport {
	report := outingReport{Zone: s.zone.String(), AsOf: now.In(s.zone), Source: "Open-Meteo",
		TemperatureUnit: cfg.tempUnit().tempLabel(), GustUnit: cfg.windUnit().windLabel(), Limits: q.limits}
	if len(q.windows) > 0 {
		for i, period := range q.windows {
			row := s.evaluate(period, now, q.limits, cfg)
			row.Number = i + 1
			report.Windows = append(report.Windows, row)
			if row.Status == "match" {
				report.Ranking = append(report.Ranking, row.Number)
			}
		}
		slices.SortFunc(report.Ranking, func(a, b int) int { return compareOutingChoices(report.Windows[a-1], report.Windows[b-1]) })
		return report
	}
	y, m, d := now.In(s.zone).Date()
	first := time.Date(y, m, d, 0, 0, 0, 0, time.UTC)
	var best *outingChoice
	for i := range q.days {
		date := first.AddDate(0, 0, i)
		day := s.searchDate(date, q, now, cfg)
		if day.Best != nil && (best == nil || compareOutingChoices(*day.Best, *best) < 0) {
			best = day.Best
			report.BestDate = day.Date
		}
		report.Days = append(report.Days, day)
	}
	return report
}

func (d *outingDay) record(w outingChoice) {
	d.Considered++
	var reasons map[string]int
	switch w.Status {
	case "match":
		d.Matches++
		if d.Best == nil || compareOutingChoices(w, *d.Best) < 0 {
			d.Best = &w
		}
	case "incomplete":
		d.Incomplete++
		if d.Missing == nil {
			d.Missing = map[string]int{}
		}
		reasons = d.Missing
	case "outside_forecast":
		d.Outside++
	case "outside_preferences":
		d.Excluded++
		if d.Exclusions == nil {
			d.Exclusions = map[string]int{}
		}
		reasons = d.Exclusions
	}
	for _, reason := range w.Reasons {
		reasons[reason]++
	}
}

// Search the hourly lattice in absolute time and keep the requested local
// date and hours. Enumerating only saved samples would silently shorten a
// day with missing observations. A repeated local hour is two real choices.
func (s outingSeries) searchDate(date time.Time, q outingRequest, now time.Time, cfg Config) outingDay {
	result := outingDay{Date: date.Format(time.DateOnly)}
	tomorrow := date.AddDate(0, 0, 1).Format(time.DateOnly)
	start := s.floorHour(date.Add(-24 * time.Hour).Unix())
	stop := date.Add(48 * time.Hour).Unix()
	for at := start; at < stop; at += secondsPerHour {
		from := s.local(at)
		if from.Before(now) || from.Format(time.DateOnly) != result.Date || from.Hour() < q.first || from.Hour() >= q.last {
			continue
		}
		end := from.Add(time.Duration(q.hours) * time.Hour)
		endDate := end.Format(time.DateOnly)
		if endDate != result.Date {
			if q.last != 24 || endDate != tomorrow || end.Hour() != 0 || end.Minute() != 0 {
				continue
			}
		} else if end.Hour()*60+end.Minute() > q.last*60 {
			continue
		}
		result.record(s.evaluate(outingInterval{from, end}, now, q.limits, cfg))
	}
	return result
}
