package book

import (
	"testing"
	"time"
)

func TestStalledSince(t *testing.T) {
	parked := func(ledger, updated time.Time) *Todo {
		return &Todo{ID: "t", CreatedAt: *minutes(1), UpdatedAt: updated, Supervision: &Supervision{State: ReviewParked, UpdatedAt: ledger}}
	}
	for _, c := range []struct {
		todo *Todo
		want time.Time
	}{
		{parked(*minutes(3), *minutes(2)), *minutes(3)},
		{parked(time.Time{}, *minutes(2)), *minutes(2)},
		{parked(time.Time{}, time.Time{}), *minutes(1)},
	} {
		if got, ok := c.todo.StalledSince(); !ok || !got.Equal(c.want) {
			t.Errorf("stalled %v since %v, want %v", ok, got, c.want)
		}
	}
	accepted, someday, done := parked(*minutes(3), *minutes(2)), parked(*minutes(3), *minutes(2)), parked(*minutes(3), *minutes(2))
	accepted.Supervision.State, someday.SomedayUntil, done.DoneAt = ReviewAccepted, minutes(9), minutes(9)
	for _, todo := range []*Todo{accepted, someday, done, {ID: "t"}} {
		if _, ok := todo.StalledSince(); ok {
			t.Errorf("stalled: %+v", todo)
		}
	}
}

func TestReviewsEndedIn(t *testing.T) {
	ended := func(id string, at *time.Time) *Todo {
		return &Todo{ID: id, Supervision: &Supervision{AutoReview: &AutoReview{State: "failed", Error: id, EndedAt: at}}}
	}
	got := ReviewsEndedIn(rowsOf(ended("before", minutes(-1)), ended("first", minutes(0)), ended("until", minutes(5)), ended("running", nil)), sessionsAt, *minutes(5))
	if len(got) != 1 || got[0].Error != "first" || !got[0].EndedAt.Equal(sessionsAt) {
		t.Fatalf("ended in the window = %+v", got)
	}
}

func TestPRTasks(t *testing.T) {
	now := sessionsAt
	const pr = "https://github.com/example/app/pull/7"
	parked := &Supervision{State: ReviewParked, Reviews: []TaskReview{{Verdict: ReviewParked, WaitingOn: ParkExternalEvent,
		Evidence: &ParkEvidence{Kind: ParkExternalEvent, URL: pr, PREvent: "merged"}}}}
	for _, c := range []struct {
		name           string
		todo           Todo
		polls, follows bool
	}{
		{"open with a PR", Todo{PRURL: pr}, true, false},
		{"open, parked on another's PR", Todo{Supervision: parked}, true, true},
		{"open without one", Todo{Supervision: &Supervision{}}, false, true},
		{"just closed", Todo{DoneAt: minutes(-1), PRs: []string{pr}, Supervision: &Supervision{}}, true, true},
		{"closed long ago", Todo{DoneAt: minutes(-60 * 24 * 365), PRURL: pr, Supervision: &Supervision{}}, false, false},
	} {
		if polls, follows := c.todo.PollsPRs(now), c.todo.FollowsLinkedPRs(now); polls != c.polls || follows != c.follows {
			t.Errorf("%s: polls %v follows %v", c.name, polls, follows)
		}
	}
}

func TestUrgent(t *testing.T) {
	for _, c := range []struct {
		name string
		todo Todo
		want bool
	}{
		{"high", Todo{Priority: "High"}, true},
		{"overdue", Todo{DueAt: minutes(-5)}, true},
		{"due in a day", Todo{DueAt: minutes(24 * 60)}, true},
		{"due later", Todo{DueAt: minutes(24*60 + 1)}, false},
		{"due today", Todo{DueDate: "2026-05-04"}, true},
		{"due tomorrow", Todo{DueDate: "2026-05-05"}, false},
		{"no date", Todo{}, false},
	} {
		if got := c.todo.Urgent(sessionsAt); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
