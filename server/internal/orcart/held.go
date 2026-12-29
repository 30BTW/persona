package orcart

import (
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"strings"
	"time"
)

// A message somebody sends is in the journal the moment Orca takes it, but not in its place yet. Orca writes the row at
// the event of the send and moves it to the event with which the agent gets it: at once while the agent runs, seconds
// later when it has to start. When the agent never gets it (stopped first, failed to start, Orca restarted) the event
// that says so moves the row as well. Pages leave out held rows until then. Orca can record another handover of the
// same message (#48621), so the bridge still identifies a submitted row by itemId. One that waited in the chat's
// queue goes back there instead, for a row of its own the next time, and leaves the first behind: no page has that one.
// Checked on Orca 1.4.322 and 1.4.324.

// sentMessage is what a page says of one message among its rows (submissions), which is named by its ClientMessageID.
type sentMessage struct {
	ClientMessageID string  `json:"clientMessageId"`
	QueuedMessageID string  `json:"queuedMessageId"` // the waiting message it was (queue.go)
	DispatchState   string  `json:"dispatchState"`
	SubmittedAt     float64 `json:"submittedAt"` // when Orca took it up
	// HandedOverAt is when the agent got it. An Orca that keeps no note of that (HandoverRecorded) moves no row.
	HandoverRecorded bool    `json:"handoverRecorded"`
	HandedOverAt     float64 `json:"handedOverAt"`
}

// held: Orca took the message up, and the agent has not got it yet.
func (m sentMessage) held() bool { return m.DispatchState == "pending" && m.notGiven() }

// returned: the agent never got it, and it waits in the queue again.
func (m sentMessage) returned() bool {
	return m.DispatchState == "rejected" && m.notGiven() && m.QueuedMessageID != ""
}

func (m sentMessage) notGiven() bool { return m.HandoverRecorded && m.HandedOverAt == 0 }

// placed are the rows of a page without those of the messages that are not in the chat yet: Orca holds them, or they wait
// in its queue again. A message the page says nothing about is in its place.
func placed(rows []JournalItem, submissions json.RawMessage) []JournalItem {
	var sent []sentMessage
	readLoosely(submissions, &sent)
	elsewhere := map[string]bool{}
	for _, m := range sent {
		if m.held() || m.returned() {
			elsewhere[m.ClientMessageID] = true
		}
	}
	if len(elsewhere) == 0 {
		return rows
	}
	return slices.DeleteFunc(rows, func(row JournalItem) bool {
		escaped, ok := strings.CutPrefix(row.ItemID, "orca:")
		id, err := url.PathUnescape(escaped)
		return ok && err == nil && elsewhere[id]
	})
}

// unreadableRetry is the pause before a read of a journal Orca could not read is made once more.
const unreadableRetry = 100 * time.Millisecond

// unreadable: Orca could not read the chat's journal just now, which happens for a moment while the chat goes on.
func unreadable(err error) bool {
	const code = "agent_session_journal_unreadable"
	var e *Error
	return errors.As(err, &e) && (e.Code == code || e.Message == code)
}
