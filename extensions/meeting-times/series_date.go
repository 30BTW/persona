package main

import (
	"context"
	"time"
)

// A real minute has a single wall reading, even on a date when the
// reverse mapping is ambiguous. Scan just the neighborhood of one weekly
// occurrence at a time. Neither the index size nor the elapsed-duration
// counters depend on the number of weeks between calls.
func checkDate(ctx context.Context, people []schedule, date, now time.Time, minute, duration, flex int) (seriesDate, error) {
	day := seriesDate{Date: date.Format(time.DateOnly), Requested: []seriesTime{}}
	home := people[0].zone
	radius := 26*60 + flex
	start := date.Add(time.Duration(minute-radius-marginLimit) * time.Minute)
	size := 2*(radius+marginLimit) + 1 + duration
	p := planner{req: request{Minutes: duration}, first: start, now: now}
	for i, person := range people {
		grid, err := indexSchedule(ctx, person, start, size)
		if err != nil {
			return seriesDate{}, err
		}
		p.people = append(p.people, grid)
		p.result.Coverage = append(p.result.Coverage, coverage{Person: i + 1})
	}
	var best candidate
	var bestMove int
	upcoming := false
	for i := marginLimit; i <= marginLimit+2*radius; i++ {
		if i%256 == 0 {
			if err := ctx.Err(); err != nil {
				return seriesDate{}, err
			}
		}
		at := start.Add(time.Duration(i) * time.Minute)
		local := at.In(home)
		if dayKey(local) != dayKey(date) {
			continue
		}
		move := local.Hour()*60 + local.Minute() - minute
		if move < -flex || move > flex || move%seriesStep != 0 {
			continue
		}
		if at.Year() < 1 || at.Year() >= 9999 {
			return seriesDate{}, errSeries
		}
		if move == 0 {
			choice := p.describe(p.score(i, 0))
			choice.Past = !at.After(now)
			day.Requested = append(day.Requested, seriesSlot(choice, 0))
			upcoming = upcoming || !choice.Past
			continue
		}
		if !at.After(now) {
			continue
		}
		c := p.score(i, 0)
		if c.fit != len(people) {
			continue
		}
		// Closeness to the requested wall minute comes first. Equal
		// distances use the same fairness rules as a one-off search.
		distance, prior := max(move, -move), max(bestMove, -bestMove)
		if bestMove == 0 || distance < prior || distance == prior && rank(c, best) < 0 {
			best, bestMove = c, move
		}
	}
	switch len(day.Requested) {
	case 0:
		day.Clock = "gap"
		here := now.In(home)
		upcoming = dayKey(date) > dayKey(here) || dayKey(date) == dayKey(here) && minute > here.Hour()*60+here.Minute()
	case 1:
		day.Clock = "unique"
	case 2:
		day.Clock = "repeated"
	default:
		return seriesDate{}, errZone
	}
	if !day.hasExact() && upcoming && bestMove != 0 {
		alternative := seriesSlot(p.describe(best), bestMove)
		day.Alternative = &alternative
	}
	return day, nil
}

// Participant labels and zone names appear once in the report. Repeating
// them for every participant on every date can obscure the exceptions.
func seriesSlot(choice option, move int) seriesTime {
	slot := seriesTime{Start: choice.Start, End: choice.End, Past: choice.Past, Move: move,
		Selectable: choice.Fits && !choice.Past, Margin: choice.Margin}
	for _, person := range choice.Local {
		slot.Local = append(slot.Local, seriesLocal{Person: person.Person, Start: person.Start, End: person.End,
			Reason: person.Reason, Conflict: person.Conflict})
	}
	return slot
}
