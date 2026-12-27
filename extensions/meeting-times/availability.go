package main

import (
	"context"
	"time"
)

type reason uint8

const (
	available reason = iota
	outsideHours
	dayOff
	busy
)

func (r reason) String() string {
	switch r {
	case outsideHours:
		return "outside_hours"
	case dayOff:
		return "day_off"
	case busy:
		return "busy"
	}
	return ""
}

// For the early part of an overnight shift use the previous weekday.
// Days off still apply to the actual date at each local minute.
func (s schedule) at(local time.Time) reason {
	if s.off[dayKey(local)] {
		return dayOff
	}
	weekday := int(local.Weekday())
	minute := local.Hour()*60 + local.Minute()
	inside := false
	for _, w := range s.shifts {
		if w.start < w.end {
			inside = w.days[weekday] && minute >= w.start && minute < w.end
		} else {
			inside = w.days[weekday] && minute >= w.start || w.days[(weekday+6)%7] && minute < w.end
		}
		if inside {
			break
		}
	}
	if !inside {
		return outsideHours
	}
	stamp := local.Unix()
	for _, hold := range s.busy {
		if stamp >= hold.start && stamp < hold.end {
			return busy
		}
	}
	return available
}

// Index consecutive usable minutes once per person. A candidate spanning a
// clock transition still needs exactly the requested elapsed duration.
// The largest possible index is below 25,000 minutes (14 dates plus both
// zone margins, meeting duration and two availability margins).
type minuteState struct {
	before, following uint16
	blocked           reason
}

type availability struct {
	person  schedule
	minutes []minuteState
}

func indexSchedule(ctx context.Context, person schedule, first time.Time, size int) (availability, error) {
	result := availability{person: person, minutes: make([]minuteState, size)}
	var run uint16
	for i := range result.minutes {
		if i%256 == 0 {
			if err := ctx.Err(); err != nil {
				return availability{}, err
			}
		}
		local := first.Add(time.Duration(i) * time.Minute).In(person.zone)
		if local.Second() != 0 {
			return availability{}, errZone
		}
		cell := &result.minutes[i]
		cell.before = run
		cell.blocked = person.at(local)
		if cell.blocked == available {
			run++
		} else {
			run = 0
		}
	}
	run = 0
	for i := size - 1; i >= 0; i-- {
		cell := &result.minutes[i]
		if cell.blocked == available {
			run++
		} else {
			run = 0
		}
		cell.following = run
	}
	return result, nil
}

type observation struct {
	margin   int
	conflict int
	reason   reason
}

func (a availability) check(index, duration int) observation {
	cell := a.minutes[index]
	length := int(cell.following)
	if length < duration {
		bad := index + length
		return observation{conflict: bad, reason: a.minutes[bad].blocked}
	}
	return observation{margin: min(int(cell.before), length-duration, marginLimit)}
}

type coverage struct {
	Person    int `json:"participant"`
	Available int `json:"available"`
	Outside   int `json:"outside_hours"`
	Off       int `json:"day_off"`
	Busy      int `json:"busy"`
}

func (c *coverage) count(block reason) {
	switch block {
	case available:
		c.Available++
	case outsideHours:
		c.Outside++
	case dayOff:
		c.Off++
	case busy:
		c.Busy++
	}
}
