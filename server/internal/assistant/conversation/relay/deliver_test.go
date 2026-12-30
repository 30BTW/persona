package relay

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

// chat is a receiver as a list and the features of its messages show it: Row, Sweeping and Hearing. A note due later is held
// until then, and one struck goes at once.
type chat struct {
	to                                           string
	projected, back, turn, beside, closed, stops bool
	open                                         time.Duration // it takes nothing for so long
	gate                                         time.Duration
	other                                        int // what goes in instead of the picked one, plus one
	paced                                        time.Duration
	heard                                        []string
}

// spoil writes over a queue a feature was shown: it was a copy, or the case it happens in fails.
func spoil(queue []note) {
	for i := range queue {
		queue[i] = note{id: "spoilt"}
	}
}

func (c *chat) To() string       { return c.to }
func (c *chat) ID(n note) string { return n.id }
func (c *chat) Line(queue []note, now time.Time) (line []Candidate) {
	defer spoil(queue)
	for _, n := range queue {
		line = append(line, NewCandidate(n.id, n.tier, start).Hold(n.due.Sub(now)).Gate(c.gate).AtOnce(n.struck))
	}
	return line
}
func (c *chat) Projected() bool       { return c.projected }
func (c *chat) Back() bool            { c.heard = append(c.heard, "back?"); return c.back }
func (c *chat) Working() (bool, bool) { return c.turn, c.beside }
func (c *chat) InTurn(queue []note, now time.Time) (bool, time.Duration) {
	defer spoil(queue)
	return len(queue) > 1, max(0, queue[0].due.Sub(now))
}
func (c *chat) Open(queue []note) (time.Duration, bool) {
	spoil(queue)
	return c.open, c.open == 0
}
func (c *chat) Renewed(n note, _ time.Time) note { n.unsure = false; return n }
func (c *chat) Closed(time.Duration) bool        { return c.closed }
func (c *chat) Admit(queue []note, at int, _ time.Time) (int, time.Duration, bool) {
	spoil(queue)
	if c.other > 0 {
		at = c.other - 1
	}
	return at, time.Minute, !c.stops
}
func (c *chat) Goes() { c.heard = append(c.heard, "goes") }
func (c *chat) Took(queue []note) bool {
	c.heard = append(c.heard, "took of "+ids(queue))
	spoil(queue)
	return true
}
func (c *chat) Retired(time.Time)                                   { c.heard = append(c.heard, "retired") }
func (c *chat) Again(wait time.Duration)                            { c.heard = append(c.heard, fmt.Sprint("again ", wait)) }
func (c *chat) Paced(_ time.Time, wait time.Duration) time.Duration { return max(wait, c.paced) }

func (s *sends) out() Delivery[note, *mail] { return s.delivery(&s.tries, &s.going) }

func newSends(disk *mail) *sends {
	s := &sends{post: newPost(disk)}
	s.post.going = &s.going
	return s
}

func (s *sends) round(c *chat) Turn {
	turns := s.out().Round(context.Background(), func(time.Time) { c.heard = append(c.heard, "seen") }, []Row[note]{c})
	if turns == nil {
		return Turn{}
	}
	return turns[0]
}

func (s *sends) settle(c *chat, o Outcome[note]) (Settled, bool) {
	_, at := s.receiver(c.to)
	return s.out().Settle(o, c, at, &departing{}, c)
}

// What a round decides about one receiver, by what a list shows and what failed before.
func TestRound(t *testing.T) {
	for name, tc := range map[string]struct {
		before func(s *sends)
		chat   chat
		want   Turn
		head   string
	}{
		"goes in":       {want: Turn{due: true}, head: "one"},
		"is being sent": {before: func(s *sends) { s.sending["a"] = true }},
		"waits for the last turn": {before: func(s *sends) {
			s.going.Settling("a", start, gap)
			Begin(&s.going, "a", two().queues["a"].queue, 0)
			s.going.TurnEnded("a", true, start, gap)
			s.going.Release("a")
		}, want: Turn{wait: gap}},
		"in a turn":                {chat: chat{turn: true}, want: Turn{inTurn: true}},
		"takes nothing":            {chat: chat{open: time.Second}, want: Turn{wait: time.Second}},
		"closed":                   {chat: chat{closed: true}, want: Turn{closed: true}},
		"all held by the receiver": {chat: chat{gate: time.Hour}, want: Turn{wait: time.Hour}},
		"not admitted":             {chat: chat{stops: true}, want: Turn{wait: time.Minute}},
		"another one goes instead": {chat: chat{other: 2}, want: Turn{due: true}, head: "two"},
		"the failed one is passed": {before: func(s *sends) {
			s.tries.HeadMissed("a", "one", two().queues["a"].queue[0], start.Add(-gap), false, false)
		}, want: Turn{due: true}, head: "two"},
		"and not tried twice in a gap": {before: func(s *sends) { s.tries.HeadMissed("a", "one", two().queues["a"].queue[0], start, false, false) }, chat: chat{other: 1}, want: Turn{wait: gap}},
		"refuses until work ends":      {before: func(s *sends) { s.tries.HeadMissed("a", "one", note{}, start, true, false) }, want: Turn{wait: gap}},
		"still works":                  {before: func(s *sends) { s.tries.HeadMissed("a", "one", note{}, start, true, false) }, chat: chat{beside: true}},
		"that work has ended":          {before: func(s *sends) { s.tries.HeadMissed("a", "one", note{}, start, true, true) }, want: Turn{due: true}, head: "one"},
		"both failed":                  {before: func(s *sends) { s.tries.Missed("a", "one", start); s.tries.Missed("a", "two", start) }, want: Turn{wait: gap}},
		"both failed, it is back":      {before: func(s *sends) { s.tries.Missed("a", "one", start); s.tries.Missed("a", "two", start) }, chat: chat{back: true}, want: Turn{due: true}, head: "one"},
		"both failed, still projected": {before: func(s *sends) {
			s.tries.Missed("a", "one", start)
			s.tries.Missed("a", "two", start)
			set(&s.tries.projected, "a", true)
		}, chat: chat{projected: true, back: true}, want: Turn{wait: gap}},
		"both failed, it is listed": {before: func(s *sends) {
			s.tries.Missed("a", "one", start)
			s.tries.Missed("a", "two", start)
			set(&s.tries.projected, "a", true)
		}, want: Turn{due: true}, head: "one"},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newSends(two()), tc.chat
			if c.to = "a"; tc.before != nil {
				tc.before(s)
			}
			if got := s.round(&c); got != tc.want {
				t.Fatalf("%+v, want %+v", got, tc.want)
			}
			if tc.want.due {
				if head := s.now.queues["a"].queue[0].id; head != tc.head || !s.going.Sending("a") || !strings.HasSuffix(strings.Join(c.heard, " "), "goes") {
					t.Fatalf("%s goes in, want %s; heard %q", head, tc.head, c.heard)
				}
			} else if s.going.Sending("a") {
				t.Fatal("holds a head that does not go")
			} else if got, want := ids(s.now.queues["a"].queue), ids(two().queues["a"].queue); got != want {
				t.Fatalf("%s wait, want %s", got, want)
			}
		})
	}
	s := newSends(&mail{})
	if turns := s.out().Round(context.Background(), func(time.Time) { t.Fatal("seen") }, []Row[note]{&chat{to: "a"}}); turns != nil {
		t.Fatalf("%+v without a queue", turns)
	}
}

func TestHead(t *testing.T) {
	s, c := newSends(two()), &chat{to: "a"}
	s.round(c)
	s.now.queues["a"].queue[0].says = "changed since"
	if head, ok := s.out().Head("a", func(head note, queues map[string][]note) {
		c.heard = append(c.heard, head.says, ids(queues["a"]))
	}); !ok || head.says != "changed since" {
		t.Fatalf("%+v, %v", head, ok)
	}
	delete(s.now.queues, "a")
	if _, ok := s.out().Head("a", func(note, map[string][]note) { t.Fatal("looked at nothing") }); ok || s.going.Sending("a") {
		t.Fatal("sends what is not there")
	}
}

// What is remembered, what stays, and when it is looked at again, by what came of the try.
func TestSettle(t *testing.T) {
	one := two().queues["a"].queue[0]
	noted := one
	noted.tried = true
	for name, tc := range map[string]struct {
		o      Outcome[note]
		chat   chat
		fault  string
		want   Settled
		heard  string // by others, in order
		queue  string
		wait   time.Duration // of the first message then
		passed bool
	}{
		"accepted":          {o: Tried(one, noted).Accepted().Leaves(), want: Settled{left: true, absent: true, more: true}, heard: "took of one two, retired", queue: "a:two(y) said=1 x=1"},
		"arrived earlier":   {o: Tried(one, noted).Arrived().Leaves(), want: Settled{left: true, absent: true, more: true}, heard: "took of one two, retired", queue: "a:two(y) said=1 x=1"},
		"dropped":           {o: Tried(one, noted).Leaves(), want: Settled{left: true, absent: true, more: true}, heard: "retired", queue: "a:two(y) said=1 x=1"},
		"not saved":         {o: Tried(one, noted).Accepted().Leaves().After(time.Second), fault: refused, want: Settled{more: true}, heard: "took of one two, again 1s", queue: "a:one(x) a:two(y) x=1"},
		"not saved, silent": {o: Tried(one, noted).Leaves(), fault: refused, want: Settled{more: true}, heard: "again 2s", queue: "a:one(x) a:two(y) x=1"},
		"in doubt":          {o: Tried(one, noted), want: Settled{more: true}, queue: "a:one(x) a:two(y) x=1", passed: true},
		"looked at later":   {o: Tried(one, noted).After(time.Minute), want: Settled{more: true}, heard: "again 1m0s", queue: "a:one(x) a:two(y) x=1", passed: true},
		"makes way":         {o: Tried(one, noted).After(time.Minute).MakesWay(), want: Settled{more: true}, heard: "again 0s", queue: "a:one(x) a:two(y) x=1", passed: true},
		"makes no way":      {o: Tried(one, noted).After(time.Minute).MakesWay(), chat: chat{gate: time.Hour}, want: Settled{more: true}, heard: "again 1m0s", queue: "a:one(x) a:two(y) x=1", passed: true},
		"not asked":         {o: Tried(one, noted).Untried(), want: Settled{more: true}, queue: "a:one(x) a:two(y) x=1"},
		"lets others go":    {o: Tried(one, noted).LetOthers(), want: Settled{more: true}, heard: "again 0s", queue: "a:one(x) a:two(y) x=1", passed: true, wait: gap},
		"failed":            {o: Tried(one, noted).Failed(0), want: Settled{more: true}, heard: "again 30s", queue: "a:one(x) a:two(y) x=1", passed: true, wait: gap},
		"failed, longer":    {o: Tried(one, noted).Failed(time.Hour).After(time.Hour), want: Settled{more: true}, heard: "again 1h0m0s", queue: "a:one(x) a:two(y) x=1", passed: true, wait: time.Hour},
		"failed, paced":     {o: Tried(one, noted).Failed(0).After(time.Second), chat: chat{paced: time.Minute}, want: Settled{more: true}, heard: "again 1m0s", queue: "a:one(x) a:two(y) x=1", passed: true, wait: gap},
		"refused, stays":    {o: Tried(one, noted).Failed(0).Refused(), want: Settled{more: true}, queue: "a:one(x) a:two(y) x=1", passed: true, wait: gap},
		"its origin":        {o: Tried(one, noted).Failed(0).OriginRefused(), want: Settled{more: true, lookAgain: true}, heard: "again 30s", queue: "a:one(x) a:two(y) x=1", passed: true, wait: gap},
	} {
		t.Run(name, func(t *testing.T) {
			s, c := newSends(two()), tc.chat
			c.to = "a"
			s.round(&c)
			c.heard, s.fault = nil, tc.fault
			set(&s.tries.projected, "a", true)
			set(&s.tries.working, "a", true)
			got, ok := s.settle(&c, tc.o)
			if heard := strings.Join(c.heard, ", "); !ok || got != tc.want || heard != tc.heard {
				t.Errorf("%+v, heard %q; want %+v, %q", got, heard, tc.want, tc.heard)
			}
			if s.now.String() != tc.queue || s.going.Sending("a") {
				t.Errorf("queue %q, sending %v", s.now, s.going.Sending("a"))
			}
			first := s.now.queues["a"].queue[0]
			if wait := s.tries.wait("a", "one", one, start, 0, gap); wait != tc.wait || s.tries.isPassed("a", noted) != tc.passed {
				t.Errorf("waits %v, passed over %v", wait, s.tries.isPassed("a", noted))
			}
			if first.id == "one" && tc.fault == "" && !first.tried {
				t.Error("the queue does not have what the sender noted")
			}
			if len(s.tries.projected)+len(s.tries.working) != 0 {
				t.Error("what held until this try holds on")
			}
		})
	}
}

// A message that was told of or delivered, and whose removal is not saved, is known by that until it left. One that was to
// leave without a word is not, nor one that is in the queue no more.
func TestStuck(t *testing.T) {
	one := two().queues["a"].queue[0]
	s, c := newSends(two()), &chat{to: "a"}
	leaves := Tried(one, one).Leaves()
	for _, tc := range []struct {
		name, fault string
		o           Outcome[note]
		want        bool
	}{
		{"stays", refused, Tried(one, one), false},
		{"leaves without a word", refused, leaves, false},
		{"delivered", refused, leaves.Accepted().Told(), true},
		{"leaves without a word after that", refused, leaves, true},
		{"stays after that", "", Tried(one, one), true},
		{"left", "", leaves.Told(), false},
	} {
		s.round(c)
		s.fault = tc.fault
		if s.settle(c, tc.o); s.out().Stuck("a", "one") != tc.want || s.out().Stuck("a", "two") || s.out().Stuck("b", "one") {
			t.Fatalf("%s: %v", tc.name, s.tries.stuck)
		}
		s.fault = ""
		s.out().Woken(context.Background(), "a")
	}
	s, c = newSends(two()), &chat{to: "a"}
	s.round(c)
	s.now.queues.set("a", s.now.queues["a"].queue[1:]) // somebody took it out while it was on its way
	if s.settle(c, leaves.Told()); s.out().Stuck("a", "one") {
		t.Fatal("remembers a message that is not in the queue")
	}
	setIn(&s.tries.stuck, "a", "one", c.ID)
	if s.tries.Cleared("a", false); !s.out().Stuck("a", "one") {
		t.Fatal("forgot it while the queue has messages")
	}
	if s.tries.Cleared("a", true); s.out().Stuck("a", "one") {
		t.Fatal("remembers it of an empty queue")
	}
}

func TestSettleAfterwards(t *testing.T) {
	one := two().queues["a"].queue[0]
	s, c := newSends(two()), &chat{to: "a"}
	s.round(c)
	s.settle(c, Tried(one, one).Failed(time.Hour).OriginRefused().Projected(true).UntilWorkEnds(true))
	if !s.tries.projected["a"] || !s.tries.stillWorking("a") {
		t.Fatal("forgot what the receiver waits for")
	}
	s.tries.Woken("a")
	Begin(&s.going, "a", s.now.queues["a"].queue, 0)
	if got, _ := s.settle(c, Tried(one, one).Failed(0).OriginRefused()); got.LookAgain() || s.tries.backoff["a"]["one"] != 0 {
		t.Fatalf("%+v: looks at the origin twice, or waits longer than the last failure says", got)
	}

	// The head was changed while it was on its way: the other one stays, and is looked at again.
	s, c = newSends(two()), &chat{to: "a"}
	s.round(c)
	s.now.queues["a"].queue[0].says = "changed"
	if got, _ := s.settle(c, Tried(one, one).Accepted().Leaves()); got.Left() || !got.Moved() || got.Absent() || c.heard[len(c.heard)-1] != "again 2s" {
		t.Fatalf("%+v, heard %q", got, c.heard)
	}

	// An answer committed meanwhile, and the state cannot be read: nothing is settled.
	s, c = newSends(two()), &chat{to: "a"}
	s.round(c)
	s.loaded, s.unread = false, true
	s.tries.Missed("a", "one", start)
	if _, ok := s.settle(c, Tried(one, one).Accepted().Leaves()); ok || s.going.Sending("a") || s.tries.wait("a", "one", one, start, 0, gap) != gap || c.heard[len(c.heard)-1] != "again 30s" {
		t.Fatalf("settled %v, heard %q", ok, c.heard)
	}
	c.heard = nil
	s.out().GiveUp("a", c.Again)
	if strings.Join(c.heard, "") != "again 30s" {
		t.Fatalf("heard %q", c.heard)
	}

	if s.out().Woken(context.Background(), "a") {
		t.Fatal("woke the messages of a queue that cannot be read")
	}
	s.unread = false
	if s.out().Woken(context.Background(), "none") || !s.out().Woken(context.Background(), "a") || s.tries.wait("a", "one", one, start, 0, gap) != 0 {
		t.Fatal("does not try what waits")
	}
	s.out().TurnSettling("none")
	s.out().TurnSettling("a")
	if turns := s.going.turns.settled; len(turns) != 1 || !turns["a"].Equal(start.Add(gap)) {
		t.Fatalf("turns ending %v", turns)
	}

	// A receiver that was only projected is not gone for good at once.
	for i, want := range []bool{true, true, false} {
		if got := s.out().Gone("one", 3); got != want {
			t.Fatalf("answer %d: waits it out %v", i+1, got)
		}
	}
	s.out().Refused("a", "one", true, func(finals int, ended bool, previous time.Duration, now time.Time) {
		if finals != 1 || ended || previous != 0 || !now.Equal(start) {
			t.Fatalf("%d in a row, ended %v, after %v at %v", finals, ended, previous, now)
		}
	})
	s.out().NoteDoubt("one", start)
	if _, ok := s.out().Doubted("one"); !ok {
		t.Fatal("not in doubt")
	}
	if s.out().Settled("one"); s.tries.InDoubt("one") {
		t.Fatal("still in doubt")
	}
}

type sweep struct{ gone, moves, overdue string }

func (w sweep) Stays(_ string, n note) (string, bool) {
	if n.id == w.moves {
		return "c", false
	}
	return "", n.id != w.gone
}
func (w sweep) Waiting(to string) Waiting[note] { return &chat{to: to} }
func (w sweep) Overdue(to string) bool          { return to == w.overdue }
func (w sweep) Swept(queues map[string][]note)  { delete(queues, "swept") }

func TestSweep(t *testing.T) {
	late := start.Add(time.Hour)
	disk := &mail{queues: filled(map[string][]note{
		"a": {{id: "stays"}, {id: "drop"}, {id: "move"}}, "b": {{id: "drop"}}, "c": {{id: "there"}, {id: "drop"}}, "d": {{id: "drop"}},
		"e": {{id: "later", due: late}}, "f": {{id: "later", due: late}},
	})}
	s := newSends(disk)
	s.sending["c"], s.held["d"] = true, true
	due, changed, ok := s.out().Sweep(context.Background(), start, sweep{gone: "drop", moves: "move", overdue: "f"})
	if !ok || !changed || len(due) != 2 || !strings.Contains("a f", due[0]) || !strings.Contains("a f", due[1]) {
		t.Fatalf("due %q, changed %v, ok %v", due, changed, ok)
	}
	want := "a:stays() c:there() c:drop() c:move() d:drop() e:later() f:later()"
	s.want(t, want, want)
	if _, changed, _ = s.out().Sweep(context.Background(), start, sweep{}); changed || s.saves != 1 {
		t.Fatalf("changed %v, %d saves, without anything to take out", changed, s.saves)
	}
	s.loaded, s.unread = false, true
	if _, _, ok = s.out().Sweep(context.Background(), start, sweep{}); ok {
		t.Fatal("swept what could not be read")
	}
}
