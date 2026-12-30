package directionwake

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestWaitOver(t *testing.T) {
	now := time.Now()
	facts := func(asked, deadline, due time.Time) DecisionFacts {
		return NewDecisionFacts(asked, deadline, due, time.Time{}, time.Time{}, false, true)
	}
	for _, c := range []struct {
		name    string
		d       DecisionFacts
		briefed bool
		over    bool
	}{
		{"just raised", facts(now.Add(-time.Hour), now.Add(23*time.Hour), time.Time{}), true, false},
		{"the briefing is off", facts(now.Add(-time.Hour), time.Time{}, time.Time{}), false, false},
		{"the briefing is off, near its deadline", facts(now.Add(-23*time.Hour), now.Add(time.Hour), time.Time{}), false, false},
		{"the briefing is off, a day old", facts(now.Add(-WaitFor), now.Add(WaitFor), time.Time{}), false, true},
		{"a day old, two days to its deadline", facts(now.Add(-WaitFor), now.Add(2*WaitFor), time.Time{}), true, true},
		{"no default, 12 hours old", facts(now.Add(-12*time.Hour), time.Time{}, time.Time{}), true, false},
		{"no default, 13 hours old", facts(now.Add(-13*time.Hour), time.Time{}, time.Time{}), true, true},
		{"no default, the briefing is off, 13 hours old", facts(now.Add(-13*time.Hour), time.Time{}, time.Time{}), false, false},
		{"12 hours to its deadline", facts(now.Add(-2*time.Hour), now.Add(12*time.Hour), time.Time{}), true, false},
		{"11 hours to its deadline", facts(now.Add(-2*time.Hour), now.Add(WaitNotice), time.Time{}), true, true},
		{"its deadline already handled", facts(now.Add(-2*time.Hour), now.Add(time.Minute), now), true, false},
	} {
		if got := WaitOver(c.d, c.briefed, now) != ""; got != c.over {
			t.Errorf("%s: over %v, want %v", c.name, got, c.over)
		}
	}
}

// Whatever a held decision's deadline, with the briefing switched on and off: its push is due within WaitFor, it stays
// with the owner until that push goes out and for WaitNotice after it, and then not any longer.
func TestHeldDecisionStaysWithTheOwnerUntilItWasPushed(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		asked := time.Date(2026, 12, 24, 9, 0, 0, 0, time.UTC)
		var deadline, pushed time.Time
		if h := rapid.IntRange(0, 96).Draw(rt, "hours to its deadline"); h >= 12 {
			deadline = asked.Add(time.Duration(h) * time.Hour)
		}
		takenAt := asked.Add(time.Duration(rapid.IntRange(0, 48*60).Draw(rt, "minutes until the hub takes a push")) * time.Minute)
		for now := asked; now.Before(asked.Add(5 * WaitFor)); now = now.Add(10 * time.Minute) {
			d := NewDecisionFacts(asked, deadline, time.Time{}, time.Time{}, time.Time{}, false, pushed.IsZero())
			if pushed.IsZero() {
				if !WithOwner(d, pushed, now) {
					rt.Fatalf("goes back %v after it was raised without a push", now.Sub(asked))
				}
				over := WaitOver(d, rapid.Bool().Draw(rt, "a briefing is on"), now) != ""
				if now.Sub(asked) >= WaitFor && !over {
					rt.Fatalf("still waits %v after it was raised", now.Sub(asked))
				}
				if over && !now.Before(takenAt) {
					pushed = now
				}
				continue
			}
			if got, want := WithOwner(d, pushed, now), now.Sub(pushed) < WaitNotice; got != want {
				rt.Fatalf("%v after its push: with the owner %v, want %v", now.Sub(pushed), got, want)
			}
		}
	})
}

// One a briefing brought to the owner stays theirs for WaitNotice too; one that never waited goes by its age alone.
func TestWithOwner(t *testing.T) {
	now := time.Now()
	done := NewDecisionFacts(now.Add(-WaitFor), time.Time{}, time.Time{}, time.Time{}, time.Time{}, false, false)
	for _, c := range []struct {
		name string
		put  time.Time
		want bool
	}{
		{"never waited", time.Time{}, false},
		{"a briefing an hour ago", now.Add(-time.Hour), true},
		{"a briefing 11 hours ago", now.Add(-WaitNotice), false},
	} {
		if got := WithOwner(done, c.put, now); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// A grant whose own deadline keeps it from waiting is told that reason; every other reason, and a grant kept from waiting
// by its why_owner alone, stays.
func TestNoWaitReason(t *testing.T) {
	at := time.Now().Add(30 * time.Hour)
	for _, c := range []struct {
		name, reason, want string
		deadline           time.Time
		grants             bool
	}{
		{"a grant's own deadline", NoWaitNeverDefault, NoWaitGrant, at, true},
		{"a grant others will see", NoWaitNeverDefault, NoWaitNeverDefault, time.Time{}, true},
		{"no grant", NoWaitNeverDefault, NoWaitNeverDefault, at, false},
		{"another reason", NoWaitBriefingSoon, NoWaitBriefingSoon, at, true},
		{"held", "", "", at, true},
		{"its own deadline is too early for the briefing", NoWaitBriefingTime, NoWaitBriefingTime, at, false},
		{"kept waiting without a deadline", NoWaitBriefingTime, NoWaitBriefingDay, time.Time{}, false},
	} {
		if got := NoWaitReason(c.reason, c.deadline, c.grants); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// A decision its supervisor had back for a day without a word is the owner's again: pushed then, or as soon as the hub
// takes it, and every three days after that.
func TestRaiseAgainAndRemindDue(t *testing.T) {
	now := time.Now()
	for _, c := range []struct {
		name              string
		returned, turnEnd time.Time
		working, want     bool
	}{
		{"not sent back", time.Time{}, time.Time{}, false, false},
		{"sent back 23 hours ago", now.Add(-23 * time.Hour), time.Time{}, false, false},
		{"sent back a day ago", now.Add(-RaiseAgainAfter), time.Time{}, false, true},
		{"its Agent's last turn ended before", now.Add(-RaiseAgainAfter), now.Add(-2 * RaiseAgainAfter), false, true},
		{"its Agent works", now.Add(-2 * RaiseAgainAfter), time.Time{}, true, false},
		{"its Agent's turn ended an hour ago", now.Add(-2 * RaiseAgainAfter), now.Add(-time.Hour), false, false},
		{"its Agent's turn ended a day ago", now.Add(-2 * RaiseAgainAfter), now.Add(-RaiseAgainAfter), false, true},
		{"its Agent never rests", now.Add(-RemindEvery), now, true, true},
	} {
		if got := RaiseAgain(c.returned, c.turnEnd, c.working, now); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	later := now.Add(time.Minute)
	if PutOff(nil, now) || !PutOff(&later, now) || PutOff(&now, now) {
		t.Error("a task is put off until its time and no longer")
	}
	for _, c := range []struct {
		name              string
		raised, put, last time.Time
		due               bool
	}{
		{"never raised again", time.Time{}, now.Add(-30 * 24 * time.Hour), time.Time{}, false},
		{"raised again now, never pushed", now, time.Time{}, time.Time{}, true},
		{"raised again, last pushed before", now.Add(-time.Hour), now.Add(-2 * 24 * time.Hour), time.Time{}, true},
		{"raised again, another one pushed just now", now, time.Time{}, now.Add(-RemindGap + time.Minute), false},
		{"raised again, another one pushed an hour ago", now, time.Time{}, now.Add(-RemindGap), true},
		{"pushed an hour ago", now.Add(-time.Hour), now.Add(-time.Hour), now.Add(-time.Hour), false},
		{"pushed under three days ago", now.Add(-5 * 24 * time.Hour), now.Add(-RemindEvery + time.Minute), now.Add(-RemindEvery + time.Minute), false},
		{"pushed three days ago", now.Add(-5 * 24 * time.Hour), now.Add(-RemindEvery), now.Add(-RemindEvery), true},
	} {
		if got := RemindDue(c.raised, c.put, c.last, now) != ""; got != c.due {
			t.Errorf("%s: due %v, want %v", c.name, got, c.due)
		}
	}
}

// Any number of decisions that came back, by themselves or all at once after an upgrade: at most three pushes a day in
// all, none of one decision within RemindEvery, and each gets its turn before another gets its second.
func TestReturnedDecisionsTakeTurns(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		start := time.Date(2026, 12, 25, 9, 0, 0, 0, time.UTC)
		n := rapid.IntRange(1, 30).Draw(rt, "decisions")
		raised, put, pushes := map[string]time.Time{}, map[string]time.Time{}, map[string]int{}
		var ids []string
		for i := range n {
			id := fmt.Sprintf("todo_%02d", i)
			ids = append(ids, id)
			raised[id] = start.Add(time.Duration(rapid.IntRange(0, 48).Draw(rt, "hours until it comes back")) * time.Hour)
		}
		var last time.Time
		var all []time.Time
		for now := start; now.Before(start.Add(time.Duration(n+9) * RemindGap)); now = now.Add(20 * time.Minute) {
			PushOrder(ids, func(id string) time.Time { return put[id] })
			for _, id := range ids {
				if now.Before(raised[id]) || RemindDue(raised[id], put[id], last, now) == "" {
					continue
				}
				if !put[id].IsZero() && now.Sub(put[id]) < RemindEvery {
					rt.Fatalf("%s pushed again after %v", id, now.Sub(put[id]))
				}
				put[id], last, pushes[id] = now, now, pushes[id]+1
				if all = append(all, now); len(all) > 3 && now.Sub(all[len(all)-4]) < 24*time.Hour {
					rt.Fatalf("four pushes in %v", now.Sub(all[len(all)-4]))
				}
			}
		}
		for _, id := range ids {
			if pushes[id] == 0 {
				rt.Fatalf("%s had no turn among %d: %v", id, n, pushes)
			}
		}
	})
}

// The same failure of the same decision is logged once an hour, whatever numbers it carries.
func TestSaidOnceAnHour(t *testing.T) {
	var said Said
	now := time.Now()
	for _, c := range []struct {
		name, id, err string
		at            time.Duration
		want          bool
	}{
		{"the first time", "todo_1", "the hub is away after 12 ms", 0, true},
		{"a minute later", "todo_1", "the hub is away after 13 ms", time.Minute, false},
		{"another reason", "todo_1", "refused", time.Minute, true},
		{"another decision", "todo_2", "the hub is away after 12 ms", time.Minute, true},
		{"an hour later", "todo_1", "the hub is away after 9 ms", SayEvery, true},
		{"a minute after that", "todo_1", "the hub is away", SayEvery + time.Minute, true},
	} {
		if got := said.Due(c.id, errors.New(c.err), now.Add(c.at)); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
