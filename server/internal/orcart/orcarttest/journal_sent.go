package orcarttest

import (
	"net/url"
	"slices"
)

// A message somebody sends, as Orca 1.4.322 keeps it in a chat's journal (seen on an isolated runtime with a stand-in
// agent, #41424): its row is there at once, but its place is only the send's (Submit). Each handover (there can be
// more than one in 1.4.324, #48621) or a rejection moves the row to that event. Accept touches the row
// and changes nothing in it. A user row's revision stays 0. A page says of every message among its rows how far it is
// (submissions).

// journalSent is how far a message is.
type journalSent struct {
	message string
	state   string // pending, accepted, rejected
	at      int    // the event the agent got it with; 0: Orca still holds it
}

// Submit takes a message and is the event's number. body is the row's whole body.
func (j *Journal) Submit(message string, body Params) int {
	j.mu.Lock()
	defer j.mu.Unlock()
	row := &journalRow{id: "orca:" + url.PathEscape(message), sequence: len(j.events) + 1, body: body, sent: &journalSent{message: message, state: "pending"}}
	j.rows, j.events = append(j.rows, row), append(j.events, row)
	return len(j.events)
}

// HandOver gives a message Orca holds to the agent.
func (j *Journal) HandOver(message string) int { return j.settle(message, "pending", true) }

// Reject says that the agent does not get a message.
func (j *Journal) Reject(message string) int { return j.settle(message, "rejected", false) }

// Accept says that the agent took a message it got.
func (j *Journal) Accept(message string) int { return j.settle(message, "accepted", false) }

func (j *Journal) settle(message, state string, given bool) int {
	j.mu.Lock()
	defer j.mu.Unlock()
	i := slices.IndexFunc(j.rows, func(r *journalRow) bool { return r.sent != nil && r.sent.message == message })
	row := j.rows[i]
	j.events = append(j.events, row)
	if at := len(j.events); row.sent.state == "pending" && (given || state == "rejected" || row.sent.at == 0) {
		row.sequence = at // the row moves behind everything written meanwhile
		j.rows = append(slices.Delete(j.rows, i, i+1), row)
	}
	if row.sent.state = state; given {
		row.sent.at = len(j.events)
	}
	return len(j.events)
}

// Work says whether a turn runs (the page's working).
func (j *Journal) Work(working bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.working = working
}

// submissions are how far the messages among rows are.
func submissions(rows []*journalRow) []any {
	out := []any{}
	for _, r := range rows {
		if r.sent == nil {
			continue
		}
		s := Params{"clientMessageId": r.sent.message, "dispatchState": r.sent.state, "handoverRecorded": true, "origin": "client"}
		if r.sent.at > 0 {
			s["handedOverAt"] = journalStart + 1000*r.sent.at
		}
		out = append(out, s)
	}
	return out
}
