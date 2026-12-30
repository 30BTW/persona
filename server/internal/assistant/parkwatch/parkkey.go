package parkwatch

import (
	"strconv"
	"strings"
	"time"
)

// LaterTime returns the later of a and b.
func LaterTime(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// ParkKey names one park by when its review parked it.
func ParkKey(at time.Time) string { return "parked@" + at.UTC().Format(time.RFC3339Nano) }

// ParkDueKey names one parked_due reminder: the first carries ParkKey; each resend after it adds
// its number, so a resend is news to supervision dedup and an already-told reminder is not re-raised.
func ParkDueKey(at, dueAt time.Time, dueResends int) string {
	if dueAt.IsZero() {
		return ParkKey(at)
	}
	return ParkKey(at) + "#resend=" + strconv.Itoa(dueResends+1)
}

// DecisionEndsPark reports whether a recorded decision source is the owner's own call (an app/
// card/manual write, a question-card answer or a topic reply), not an agent note or a deadline
// default. The literals match db.DecisionManual/Card/Thread; parkwatch stays off the db package.
func DecisionEndsPark(source string) bool {
	return source == "manual" || source == "card" || source == "thread"
}

// WaitForDecision reports whether a park waiting_on value is answered by an owner decision.
func WaitForDecision(on string) bool {
	return on == "owner_priority" || on == "someone_else" || on == "todo_handoff"
}

// ReminderOnly reports whether an external-event wait is a reminder-only park with no hard re-park
// limit (a PR event, a recorded PR event, a merge review or a person reply).
func ReminderOnly(kind, preEvent string) bool {
	return kind == "pr_event" || preEvent != "" || kind == "merge_review" || kind == "person_reply"
}

// ConfirmReminder preserves the first receipt time. Only that receipt can create
// a follow-up, but any resend carrying the refusal can satisfy one. Older queues
// lack rendering evidence and must not change the pending flag.
func ConfirmReminder(deliveredAt *time.Time, now time.Time, pending *bool, rendered *string, refusal string) bool {
	first := deliveredAt.IsZero()
	if first {
		*deliveredAt = now
	}
	if pending != nil && rendered != nil {
		if strings.Contains(*rendered, refusal) {
			changed := *pending
			*pending = false
			return first || changed
		}
		if first {
			*pending = true
		}
	}
	return first
}
