package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"time"
)

// An explicit UTC start (or an equivalent offset spelling) distinguishes
// two readings of a repeated clock minute. Walk reviewed dates in order
// and validate the entire selection before returning any calendar data.
func (r *seriesReport) export(q seriesRequest, now time.Time) error {
	if r.Preview == "" || q.Preview != r.Preview {
		return errSeriesSelection
	}
	wanted := map[time.Time]bool{}
	for _, stamp := range q.Starts {
		at, ok := parseInstant(stamp)
		if !ok || wanted[at] || !at.After(now) {
			return errSeriesSelection
		}
		wanted[at] = true
	}
	var events []calendarEvent
	for _, day := range r.Dates {
		slots := day.Requested
		if day.Alternative != nil {
			slots = []seriesTime{*day.Alternative}
		}
		selected := false
		for _, slot := range slots {
			if !wanted[slot.Start] {
				continue
			}
			if !slot.Selectable || selected {
				return errSeriesSelection
			}
			selected = true
			// Keep the same occurrence ID across different subsets and
			// export dates. A later preview may have fewer future starts.
			data, err := json.Marshal([]any{"meeting-times-event-v1", q.seriesRules, slot.Start})
			if err != nil {
				return errScope
			}
			id := sha256.Sum256(data)
			events = append(events, calendarEvent{id: hex.EncodeToString(id[:16]), start: slot.Start, end: slot.End})
		}
	}
	if len(events) != len(wanted) || len(events) == 0 {
		return errSeriesSelection
	}
	for _, event := range events {
		r.Exported = append(r.Exported, event.start)
	}
	r.Calendar = calendarEvents(events, q.Title, now)
	return nil
}
