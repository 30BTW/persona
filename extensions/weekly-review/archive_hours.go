package main

import (
	"bytes"
	"encoding/json"
	"io"
	"time"
)

// Validated saved hours are in the review's local wall clock. They cannot
// identify split hours, elapsed time or the messages in a particular bin.
type activityGrid [windowDays][24]int

type localHours struct {
	start, end int
	weekdays   [7]bool // ISO weekdays, Monday at index 0
}

func officeHours() localHours {
	return localHours{start: 9, end: 18, weekdays: [7]bool{true, true, true, true, true}}
}

type hourOptions struct {
	primary   localHours
	alternate *localHours
	days      bool
}

func parseLocalHours(raw json.RawMessage) (localHours, error) {
	bad := func() (localHours, error) { return localHours{}, errHistoryArgs }
	d := json.NewDecoder(bytes.NewReader(raw))
	if first, err := d.Token(); err != nil || first != json.Delim('{') {
		return bad()
	}
	seen := map[string]bool{}
	hours := officeHours()
	for d.More() {
		name, err := d.Token()
		key, ok := name.(string)
		if err != nil || !ok || seen[key] {
			return bad()
		}
		seen[key] = true
		var v json.RawMessage
		if d.Decode(&v) != nil || bytes.Equal(v, []byte("null")) {
			return bad()
		}
		switch key {
		case "start_hour":
			if json.Unmarshal(v, &hours.start) != nil {
				return bad()
			}
		case "end_hour":
			if json.Unmarshal(v, &hours.end) != nil {
				return bad()
			}
		case "weekdays":
			var days []int
			if json.Unmarshal(v, &days) != nil || len(days) == 0 || len(days) > 7 {
				return bad()
			}
			hours.weekdays = [7]bool{}
			for _, day := range days {
				if day < 1 || day > 7 || hours.weekdays[day-1] {
					return bad()
				}
				hours.weekdays[day-1] = true
			}
		default:
			return bad()
		}
	}
	if end, err := d.Token(); err != nil || end != json.Delim('}') {
		return bad()
	}
	if _, err := d.Token(); err != io.EOF {
		return bad()
	}
	if !seen["start_hour"] || !seen["end_hour"] || hours.start < 0 || hours.start > 23 || hours.end < 0 || hours.end > 24 || hours.start == hours.end {
		return bad()
	}
	if hours.end == 0 {
		hours.end = 24
	}
	return hours, nil
}

// The weekday owns the start of an interval. The early part of an
// overnight interval inherits the preceding weekday, including Sunday
// across the review's first Monday. Its messages stay on their real date.
func (s localHours) contains(date time.Time, hour int) bool {
	weekday := (int(date.Weekday()) + 6) % 7
	if s.end > s.start {
		return s.weekdays[weekday] && s.start <= hour && hour < s.end
	}
	return hour >= s.start && s.weekdays[weekday] || hour < s.end && s.weekdays[(weekday+6)%7]
}

type hoursDay struct {
	date                         string
	total, outside, otherOutside int
}

type hoursCount struct {
	inside, outside, outsideDays int
	peakHour, peakCount          int
	longest                      int
}

type hourWeek struct {
	quality            coverage
	total, active      int
	primary, alternate hoursCount
	enter, leave       int
	days               [windowDays]hoursDay
}

func outsidePeak(counts [24]int) (int, int) {
	best, peak := -1, 0
	for hour, n := range counts {
		if n > peak {
			best, peak = hour, n
		}
	}
	return best, peak
}

func (s *hoursCount) add(total, outside int, run *int) {
	s.inside += total - outside
	s.outside += outside
	if outside == 0 {
		*run = 0
		return
	}
	s.outsideDays++
	*run++
	s.longest = max(s.longest, *run)
}

func classifyWeek(point reviewPoint, opts hourOptions) hourWeek {
	out := hourWeek{quality: point.value(activeDays).coverage}
	if point.state != "ready" || point.hours == nil || out.quality != measured {
		if out.quality == measured {
			out.quality = missing
		}
		return out
	}
	var outside, alternate [24]int
	var streak, otherRun int
	for i, hours := range point.hours {
		local := point.window.first.AddDate(0, 0, i)
		row := hoursDay{date: local.Format(time.DateOnly)}
		for hour, n := range hours {
			if n == 0 {
				continue
			}
			row.total += n
			inside := opts.primary.contains(local, hour)
			if !inside {
				row.outside += n
				outside[hour] += n
			}
			if opts.alternate == nil {
				continue
			}
			inOther := opts.alternate.contains(local, hour)
			if !inOther {
				row.otherOutside += n
				alternate[hour] += n
			}
			if !inside && inOther {
				out.enter += n
			}
			if inside && !inOther {
				out.leave += n
			}
		}
		if row.total > 0 {
			out.active++
		}
		out.total += row.total
		out.primary.add(row.total, row.outside, &streak)
		if opts.alternate != nil {
			out.alternate.add(row.total, row.otherOutside, &otherRun)
		}
		out.days[i] = row
	}
	out.primary.peakHour, out.primary.peakCount = outsidePeak(outside)
	out.alternate.peakHour, out.alternate.peakCount = outsidePeak(alternate)
	return out
}

type hourReport struct {
	weeks            []hourWeek
	gaps, misaligned int
	baseline         *baseline
}

// A baseline is the median of individual comparable periods. Never add
// rolling weeks together, even if the labels appear to be consecutive.
func analyzeHours(points []reviewPoint, opts hourOptions) hourReport {
	var out hourReport
	if len(points) == 0 {
		return out
	}
	const outside measureName = "outside_by_schedule"
	latest := points[len(points)-1]
	projected := make([]reviewPoint, len(points))
	for i, p := range points {
		week := classifyWeek(p, opts)
		out.weeks = append(out.weeks, week)
		projected[i] = reviewPoint{window: p.window}
		if week.quality != measured {
			out.gaps++
			continue
		}
		if i < len(points)-1 && latest.hours != nil && compareWindows(p.window, latest.window) != aligned {
			out.misaligned++
		}
		projected[i].measures = map[measureName]metric{outside: observed(week.primary.outside)}
	}
	if b, ok := priorBaseline(projected, outside); ok {
		out.baseline = &b
	}
	return out
}
