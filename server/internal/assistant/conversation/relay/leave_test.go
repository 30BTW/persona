package relay

import (
	"context"
	"errors"
	"testing"
	"time"
)

// departing is a note on its way out. What it says is still to be said when it was struck; the rest of it is settled.
type departing struct {
	runs int
	told string
}

func (d *departing) ID(n note) string            { return n.id }
func (d *departing) Unchanged(a, b note) bool    { return a == b }
func (d *departing) Same(queued, sent note) bool { queued.tried = sent.tried; return queued == sent }
func (d *departing) Rest(queued, sent note) bool {
	return queued.id == sent.id && queued.struck && !sent.struck
}
func (d *departing) Left(st *mail, queue []note) { d.told = ids(queue); spoil(queue) }
func (d *departing) Settle(st *mail, rest bool) {
	d.runs++
	if rest {
		delete(st.entries, "x")
	} else {
		st.entries["said"] = "1"
	}
}

// Retire stores change as Admit does. A failed save has the state read again.
func (b box) Retire(change func(*mail) bool, whole func()) (bool, error) {
	whole()
	next := b.p.now.clone()
	if !change(&next) {
		return false, nil
	}
	next = b.p.now.clone()
	change(&next)
	if err := b.p.save(next); err != nil {
		b.p.loaded = false
		return false, err
	}
	b.p.now = next
	return true, nil
}

func (b box) SaveSoon() { b.p.SaveSoon() }

type sends struct {
	*post
	tries Attempts[note]
	going Occupancy
}

// sending is a process that is sending the first note of a's queue.
func sending(t *testing.T, disk *mail) (*sends, note) {
	t.Helper()
	s := &sends{post: newPost(disk)}
	s.Lock()
	if !s.Load(context.Background()) {
		t.Fatal("unreadable")
	}
	Begin(&s.going, "a", s.now.queues["a"].queue, 0)
	s.Unlock()
	return s, s.now.queues["a"].queue[0]
}

func (s *sends) retire(sent note, d *departing) (left, again bool, err error) {
	s.Lock()
	defer s.Unlock()
	_, at := s.receiver("a")
	return Retire("a", sent, at, d, &s.tries, &s.going)
}

func two() *mail {
	return &mail{queues: filled(map[string][]note{"a": {{id: "one", says: "x"}, {id: "two", says: "y"}}}), entries: map[string]string{"x": "1"}}
}

func TestRetire(t *testing.T) {
	s, sent := sending(t, two())
	s.now.queues["a"].queue[0].tried = true // the sender's own note is no other message
	s.tries.NoteDoubt("one", start)
	set(&s.tries.gone, "one", 1)
	d := &departing{}
	if left, again, err := s.retire(sent, d); !left || again || err != nil {
		t.Fatalf("left %v, again %v, err %v", left, again, err)
	}
	s.want(t, "a:two(y) said=1 x=1", "a:two(y) said=1 x=1")
	if d.runs != 2 || d.told != "two" || s.tries.InDoubt("one") || s.tries.gone["one"] != 0 || s.going.Sending("a") {
		t.Fatalf("settled %d times, told %q, sending %v", d.runs, d.told, s.going.Sending("a"))
	}
	if left, again, err := s.retire(sent, d); left || again || err != nil {
		t.Fatalf("a second time: left %v, again %v, err %v", left, again, err)
	}
	if left, _, _ := s.retire(note{id: "two", says: "y"}, d); !left || len(s.now.queues) != 0 {
		t.Fatalf("the last one: left %v, queues %v", left, s.now.queues)
	}
}

// The save is refused, or stored without an answer. In memory the queue and what is saved beside it are as before, and what
// is stored is read before anything else is sent.
func TestRetireAfterAFailedSave(t *testing.T) {
	for fault, stored := range map[string]string{refused: "a:one(x) a:two(y) x=1", unheard: "a:two(y) said=1 x=1"} {
		t.Run(fault, func(t *testing.T) {
			s, sent := sending(t, two())
			s.fault = fault
			s.tries.NoteDoubt("one", start)
			if left, _, err := s.retire(sent, &departing{}); left || !errors.Is(err, errWrite) {
				t.Fatalf("left %v, err %v", left, err)
			}
			s.want(t, "a:one(x) a:two(y) x=1", stored)
			if s.loaded || !s.tries.InDoubt("one") {
				t.Fatalf("read again %v, in doubt %v: a second try has to look for the first", !s.loaded, s.tries.InDoubt("one"))
			}
			// The next look reads what is stored: a note that is gone there is not sent again.
			next := s.restarted()
			next.Lock()
			defer next.Unlock()
			next.Load(context.Background())
			next.want(t, stored, stored)
		})
	}
}

// What was changed while it was on its way was not sent. What stayed of it after a part was taken back was.
func TestRetireWhatWasChangedMeanwhile(t *testing.T) {
	s, sent := sending(t, two())
	s.now.queues["a"].queue[0].says = "z"
	d := &departing{}
	if left, _, err := s.retire(sent, d); left || err != nil || d.runs != 0 || s.saves != 0 {
		t.Fatalf("left %v, err %v, settled %d times, %d saves", left, err, d.runs, s.saves)
	}
	s.now.queues["a"].queue[0].struck = true
	if left, _, _ := s.retire(sent, d); !left {
		t.Fatal("the rest stayed")
	}
	s.want(t, "a:two(y)", "a:two(y)")
}

func TestRetireWhatIsQueuedAgain(t *testing.T) {
	s, sent := sending(t, two())
	s.now.queues["a"].queue[1] = note{id: "one", says: "again"}
	s.tries.NoteDoubt("one", start)
	if left, again, err := s.retire(sent, &departing{}); left || !again || err != nil || !s.tries.InDoubt("one") {
		t.Fatalf("again %v, err %v, in doubt %v", again, err, s.tries.InDoubt("one"))
	}
}

func TestNote(t *testing.T) {
	same := func(a, b note) bool { return a == b }
	queue := []note{{id: "a"}, {id: "b"}}
	if Note(queue, note{id: "a", says: "old"}, note{id: "a", tried: true}, same) || Note(queue, queue[0], queue[0], same) || Note(nil, note{}, note{id: "x"}, same) {
		t.Fatal("wrote over a message that was changed, or that is as it was")
	}
	if !Note(queue, note{id: "a"}, note{id: "a", tried: true}, same) || !queue[0].tried || queue[1].tried {
		t.Fatalf("queue %+v", queue)
	}
}

func (p *post) delivery(tries *Attempts[note], sending *Occupancy) Delivery[note, *mail] {
	return NewDelivery[note, *mail](p, p, tries, sending, func() time.Time { return start }).Every(gap).Within(10 * gap)
}

func TestTake(t *testing.T) {
	type take = func(Delivery[note, *mail], context.Context, string, func(note) bool) []note
	now, saved, look := take(Delivery[note, *mail].Take), take(Delivery[note, *mail].TakeSaved), take(Delivery[note, *mail].Look)
	picks := func(n note) bool { return n.id != "b" }
	for name, tc := range map[string]struct {
		take                  take
		sending               bool
		fault                 string
		taken, memory, stored string
		later                 int
	}{
		"take":                    {take: now, taken: "a c", memory: "b", stored: "b"},
		"take, the head is sent":  {take: now, sending: true, taken: "c", memory: "a b", stored: "a b"},
		"take, not saved":         {take: now, fault: refused, taken: "a c", memory: "b", stored: "a b c", later: 1},
		"saved":                   {take: saved, taken: "a c", memory: "b", stored: "b"},
		"saved, the head is sent": {take: saved, sending: true, memory: "a b c", stored: "a b c"},
		"saved, not saved":        {take: saved, fault: refused, memory: "a b c", stored: "a b c"},
		"saved, answer lost":      {take: saved, fault: unheard, memory: "a b c", stored: "b"},
		"look":                    {take: look, taken: "a c", memory: "a b c", stored: "a b c"},
		"look, the head is sent":  {take: look, sending: true, memory: "a b c", stored: "a b c"},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPost(&mail{queues: filled(map[string][]note{"to": {{id: "a"}, {id: "b"}, {id: "c"}}})})
			p.sending["to"], p.fault = tc.sending, tc.fault
			if got := ids(tc.take(p.delivery(&Attempts[note]{}, nil), context.Background(), "to", picks)); got != tc.taken {
				t.Errorf("took %q, want %q", got, tc.taken)
			}
			if got, stored := ids(p.now.queues["to"].queue), ids(p.disk.queues["to"].queue); got != tc.memory || stored != tc.stored || p.later != tc.later {
				t.Errorf("in memory %q, stored %q, %d later", got, stored, p.later)
			}
		})
	}
	p := newPost(two())
	if p.unread = true; p.delivery(&Attempts[note]{}, nil).Take(context.Background(), "a", picks) != nil {
		t.Error("took from a queue nobody could read")
	}
}

func TestPutBack(t *testing.T) {
	p := newPost(&mail{queues: filled(map[string][]note{"to": {{id: "b"}}})})
	same := func(a, b note) bool { return a.id == b.id }
	if !p.delivery(&Attempts[note]{}, nil).PutBack(context.Background(), "to", []note{{id: "a"}, {id: "b"}, {id: "a"}}, same) || ids(p.disk.queues["to"].queue) != "b a" {
		t.Fatalf("stored %q", p.disk)
	}
	if p.delivery(&Attempts[note]{}, nil).PutBack(context.Background(), "to", []note{{id: "a"}}, same) || p.saves != 1 {
		t.Fatalf("put back twice: %q, %d saves", p.disk, p.saves)
	}
}

func TestOccupancy(t *testing.T) {
	var o Occupancy
	queue := []note{{id: "a"}, {id: "b"}, {id: "c"}}
	if Begin(&o, "to", queue, 1); ids(queue) != "b a c" || !o.Sending("to") || o.Sending("other") {
		t.Fatalf("queue %q, sending %v", ids(queue), o.All())
	}
	all := o.All()
	if delete(all, "to"); !o.Sending("to") {
		t.Fatal("All lends the owner's own map")
	}
	o.Settling("to", start, time.Minute)
	o.Release("to")
	if o.Sending("to") || o.TurnEnded("to", true, start, time.Minute) || o.TurnWait("to", start) != time.Minute {
		t.Fatalf("after it was taken: sending %v, wait %v", o.All(), o.TurnWait("to", start))
	}
	Begin(&o, "to", queue, 0)
	if o.GiveUp("to", start); o.Sending("to") || o.TurnWait("to", start) != 0 {
		t.Fatal("a head that was not sent holds up the next")
	}
}
