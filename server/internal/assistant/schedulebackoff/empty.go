package schedulebackoff

import "time"

// EmptyAnswerCap is how many consecutive empty model answers a scheduled task may end with before automatic dispatch
// stops (#26235). The first ones keep the existing bounded retry and back off exponentially (Delay); at the cap the
// task waits for the owner: a Run now, switching it back on, or a change of what it runs (FailEmpty's recorded input).
const EmptyAnswerCap = 3

// FailEmpty extends a task's persisted streak of consecutive empty-answer failures (pointers to the root Task's
// fields, so the counters live in the assistant.tasks settings document and survive hub restarts and run generations)
// with one more empty answer for a task whose current input fingerprint is input, and arms the exponential backoff:
// 5m, 10m, 20m, ... recorded is the fingerprint the streak was counted against: a streak of other input starts over
// at one. It reports whether the streak reached EmptyAnswerCap. It is separate from the deterministic
// configuration/auth backoff (Advance, Apply) and never touches it. The caller holds the schedule lock.
func FailEmpty(fails *int, until *time.Time, recorded *string, input string, now time.Time) bool {
	if *recorded != input {
		*fails = 0
	}
	*fails++
	*recorded = input
	*until = now.UTC().Add(Delay(*fails))
	return *fails >= EmptyAnswerCap
}

// ResetEmpty clears the streak: a real success, the owner's Run now or switching the task back on. Automatic
// attempts and plain scheduler ticks never call it.
func ResetEmpty(fails *int, until *time.Time, recorded *string) {
	*fails = 0
	*until = time.Time{}
	*recorded = ""
}

// EmptyHold is how a persisted streak holds a task back at now, given the task's current input fingerprint: capped
// when automatic dispatch has stopped for good (until the owner acts), backoff when the next automatic dispatch waits
// for until. A streak recorded against other input holds nothing.
func EmptyHold(fails int, until time.Time, recorded, input string, now time.Time) (capped, backoff bool) {
	if fails <= 0 || recorded != input {
		return false, false
	}
	if fails >= EmptyAnswerCap {
		return true, false
	}
	return false, Active(until, now)
}
