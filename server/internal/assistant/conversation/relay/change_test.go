package relay

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func says(word string) func(note) bool { return func(n note) bool { return n.says == word } }

// The changes to waiting messages, with the head at rest and being sent, and what a failed save leaves.
func TestChanges(t *testing.T) {
	ctx := context.Background()
	three := func() *mail {
		return &mail{queues: filled(map[string][]note{"a": {{id: "one", says: "x"}, {id: "two", says: "x"}, {id: "three", says: "y"}}, "b": {{id: "four", says: "x"}}})}
	}
	discard := func(p *sends) bool {
		changed, _ := p.out().Discard(ctx, func(_ string, n note) bool { return n.says == "x" })
		return changed
	}
	rewrite := func(changed bool) func(p *sends) bool {
		return func(p *sends) bool {
			return p.out().Rewrite(ctx, "a", func(n note) (note, bool, bool) { return note{id: n.id, says: "new"}, n.says == "x", changed })
		}
	}
	mark := func(p *sends) bool {
		return p.out().Mark(ctx, func(_ string, n note, at, of int) (note, bool) {
			n.says += strings.Repeat("!", at+1)
			return n, of == 3
		})
	}
	attempt := func(was string) func(p *sends) bool {
		return func(p *sends) bool {
			p.Lock()
			p.Load(ctx)
			p.Unlock()
			noted, _ := p.out().Attempt("a", note{id: "one", says: was}, note{id: "one", says: "tried"}, func(a, b note) bool { return a == b })
			return noted
		}
	}
	const before = "a:one(x) a:two(x) a:three(y) b:four(x)"
	for name, tc := range map[string]struct {
		do             func(p *sends) bool
		sending        bool
		fault          string
		want           bool
		memory, stored string
		later          int
	}{
		"discard":                   {do: discard, want: true, memory: "a:three(y)", stored: "a:three(y)"},
		"discard, the head is sent": {do: discard, sending: true, want: true, memory: "a:one(x) a:three(y)", stored: "a:one(x) a:three(y)"},
		"discard, not saved":        {do: discard, fault: refused, want: true, memory: "a:three(y)", stored: before, later: 1},
		"rewrite":                   {do: rewrite(true), want: true, memory: "a:one(new) a:two(x) a:three(y) b:four(x)", stored: "a:one(new) a:two(x) a:three(y) b:four(x)"},
		"rewrite, the head is sent": {do: rewrite(true), sending: true, want: true, memory: "a:one(x) a:two(new) a:three(y) b:four(x)", stored: "a:one(x) a:two(new) a:three(y) b:four(x)"},
		"rewrite, it is to stay":    {do: rewrite(false), fault: gone, want: true, memory: before, stored: before},
		"mark":                      {do: mark, want: true, memory: "a:one(x!) a:two(x!!) a:three(y!!!) b:four(x)", stored: "a:one(x!) a:two(x!!) a:three(y!!!) b:four(x)"},
		"mark, the head is sent":    {do: mark, sending: true, want: true, memory: "a:one(x) a:two(x!!) a:three(y!!!) b:four(x)", stored: "a:one(x) a:two(x!!) a:three(y!!!) b:four(x)"},
		"mark, not saved":           {do: mark, fault: refused, memory: before, stored: before},
		"attempt":                   {do: attempt("x"), sending: true, want: true, memory: "a:one(tried) a:two(x) a:three(y) b:four(x)", stored: "a:one(tried) a:two(x) a:three(y) b:four(x)"},
		"attempt, another head":     {do: attempt("z"), sending: true, memory: before, stored: before},
		"attempt, not saved":        {do: attempt("x"), sending: true, fault: refused, memory: before, stored: before},
	} {
		t.Run(name, func(t *testing.T) {
			p := newSends(three())
			p.sending["a"], p.fault = tc.sending, tc.fault
			if got := tc.do(p); got != tc.want {
				t.Errorf("reported %v, want %v", got, tc.want)
			}
			if p.want(t, tc.memory, tc.stored); p.later != tc.later {
				t.Errorf("%d saves later, want %d", p.later, tc.later)
			}
		})
	}
	p := newSends(three())
	if p.unread = true; discard(p) || mark(p) || rewrite(true)(p) || attempt("x")(p) {
		t.Error("changed a queue nobody could read")
	}
}

func TestGoing(t *testing.T) {
	s, c := newSends(two()), &chat{to: "a"}
	if _, ok := s.out().Going("a"); ok {
		t.Fatal("a message is sent before the round")
	}
	s.round(c)
	if n, ok := s.out().Going("a"); !ok || n.id != "one" {
		t.Fatalf("%+v, %v is being sent", n, ok)
	}
}

func TestDoubtQueued(t *testing.T) {
	s := newSends(two())
	s.round(&chat{to: "a"})
	id := func(n note) string { return n.id }
	keep := func(since time.Time) func(note) note {
		return func(n note) note { n.due = since; return n }
	}
	s.fault = refused
	if s.out().DoubtQueued("a", "one", start, id, keep) || s.later != 1 {
		t.Fatalf("says it is saved, %d saves later", s.later)
	}
	s.fault = refused // nothing on it changes any more, and it is still only in memory
	if s.out().DoubtQueued("a", "one", start, id, keep) || !s.disk.queues["a"].queue[0].due.IsZero() {
		t.Fatal("says that what was not saved before is saved")
	}
	if !s.out().DoubtQueued("a", "one", start.Add(time.Hour), id, keep) {
		t.Fatal("says it is not saved")
	}
	if since, ok := s.out().Doubted("one"); !ok || !since.Equal(start) || !s.disk.queues["a"].queue[0].due.Equal(start) {
		t.Fatalf("in doubt since %v (%v), stored %v", since, ok, s.disk.queues["a"].queue[0].due)
	}
	saves := s.saves
	kept := s.out().DoubtQueued("a", "two", start, id, func(time.Time) func(note) note { return nil })
	if s.out().DoubtQueued("a", "left", start, id, keep) || kept || s.saves != saves {
		t.Fatal("saved a doubt that no queued message keeps")
	}
}

// placed is Placing at a place the test says.
type placed struct {
	instead        int
	err            error
	first, sending bool
}

func (p *placed) Place(queue []note, _ bool) (note, int, error) {
	spoil(queue)
	return note{id: "new"}, p.instead, p.err
}
func (p *placed) Same(a, b note) bool                { return a == b }
func (p *placed) Placed(_ note, first, sending bool) { p.first, p.sending = first, sending }

func TestPlace(t *testing.T) {
	full := errors.New("full")
	for name, tc := range map[string]struct {
		in      placed
		empty   bool
		sending bool
		want    string
		first   bool
	}{
		"last":             {in: placed{instead: -1}, want: "a:one(x) a:two(y) a:new() x=1"},
		"first":            {in: placed{instead: -1}, empty: true, want: "a:new() x=1", first: true},
		"for another":      {in: placed{instead: 1}, want: "a:one(x) a:new() x=1"},
		"for the head":     {in: placed{instead: 0}, want: "a:new() a:two(y) x=1", first: true},
		"while it is sent": {in: placed{instead: 0}, sending: true, want: "a:new() a:two(y) x=1"},
		"there is no room": {in: placed{err: full}, want: "a:one(x) a:two(y) x=1"},
	} {
		t.Run(name, func(t *testing.T) {
			disk := two()
			if tc.empty {
				disk.queues = nil
			}
			s, in := newSends(disk), tc.in
			s.sending["a"] = tc.sending
			if err := s.out().Place(context.Background(), "a", &in); !errors.Is(err, tc.in.err) || in.first != tc.first || in.err == nil && in.sending != tc.sending {
				t.Fatalf("%v, first %v, sending %v", err, in.first, in.sending)
			}
			s.want(t, tc.want, tc.want)
		})
	}
}

// Everything that waits for a receiver goes where its feature says, in one save, and the feature that is not ready is asked
// again with nothing done.
func TestClear(t *testing.T) {
	s := newSends(two())
	counts, ctx := map[string]int{}, context.Background()
	refs := NewRefCounts(s, &counts)
	if s.sending["a"] = true; !s.out().Vacate(ctx, "a", refs, func(queue []note, sending bool) {
		defer spoil(queue)
		if ids(queue) != "one two" || !sending {
			t.Errorf("saw %q, sending %v", ids(queue), sending)
		}
	}) || counts["a"] != 1 {
		t.Fatalf("held %v", counts)
	}
	where := func(queue []note, sending bool) ([]note, []Moved[note]) {
		return queue[:1], []Moved[note]{MovedTo("b", queue[1]), MovedTo("b", note{id: "more"})}
	}
	if s.out().Clear("a", func() bool { return false }, where, func() { t.Error("done though it was not ready") }) || s.saves != 0 {
		t.Fatal("moved though it was not ready")
	}
	s.fault = refused
	if !s.out().Clear("a", func() bool { return true }, where, func() { refs.ReleaseLocked("a") }) || len(counts) != 0 || s.later != 1 {
		t.Fatalf("held %v, %d saves later", counts, s.later)
	}
	s.want(t, "a:one(x) b:two(y) b:more() x=1", "a:one(x) a:two(y) x=1")
}

func TestListed(t *testing.T) {
	s := newSends(two())
	if !s.out().Listed(context.Background(), func() bool { return false }) || s.saves != 0 {
		t.Fatalf("%d saves", s.saves)
	}
	s = newSends(&mail{})
	if s.out().Listed(context.Background(), func() bool { return true }) || s.saves != 1 {
		t.Fatalf("%d saves", s.saves)
	}
}

// held holds "a" and "c", and has notes that say "later" wait for the end of that.
type held struct {
	any, changed bool
	ended        []string
}

func (h *held) Any() bool { return h.any }
func (h *held) Release(to string) ([]string, bool) {
	if !h.any {
		return nil, h.changed
	}
	return []string{"a", "c"}, h.changed
}
func (h *held) Due(_ string, n note) (note, bool) {
	return note{id: n.id, says: "now"}, n.says == "later"
}
func (h *held) Ended(to string, waits bool) { h.ended = append(h.ended, fmt.Sprint(to, " ", waits)) }

func TestResume(t *testing.T) {
	const before, all = "a:one(later) a:two(x) b:three(later)", "a:one(now) a:two(x) b:three(now)"
	for name, tc := range map[string]struct {
		to                        string
		held                      held
		unloaded, unread, sending bool
		memory, ended             string
		saves                     int
	}{
		"everybody":                {held: held{any: true}, memory: all, ended: "a true,c false,b true", saves: 1},
		"only messages wait":       {memory: all, ended: "a true,b true", saves: 1},
		"one of them":              {to: "b", memory: "a:one(later) a:two(x) b:three(now)", ended: "b true", saves: 1},
		"the head is sent":         {sending: true, memory: all, ended: "a false,b true", saves: 1},
		"nothing waits for it":     {to: "d", memory: before},
		"what was told is forgot":  {to: "d", held: held{changed: true}, memory: before, saves: 1},
		"not loaded, nothing held": {unloaded: true},
		"not loaded":               {unloaded: true, held: held{any: true, changed: true}, ended: "a false,c false"},
		"not readable":             {to: "b", unloaded: true, unread: true, held: held{changed: true}},
	} {
		t.Run(name, func(t *testing.T) {
			s := newSends(&mail{queues: filled(map[string][]note{"a": {{id: "one", says: "later"}, {id: "two", says: "x"}}, "b": {{id: "three", says: "later"}}})})
			if !tc.unloaded {
				s.Lock()
				s.Load(context.Background())
				s.Unlock()
			}
			s.sending["a"], s.unread = tc.sending, tc.unread
			s.out().Resume(context.Background(), tc.to, &tc.held)
			if got := strings.Join(tc.held.ended, ","); got != tc.ended || s.saves != tc.saves {
				t.Errorf("tried %q and saved %d times, want %q and %d", got, s.saves, tc.ended, tc.saves)
			}
			if !tc.unloaded {
				s.want(t, tc.memory, map[bool]string{true: tc.memory, false: before}[tc.saves > 0])
			}
		})
	}
}

// A message enters the queue with its feature's own transaction, or not at all.
func TestCommit(t *testing.T) {
	for _, fault := range []string{"", refused} {
		p := newPost(two())
		p.fault = fault
		r, _ := p.receiver("a")
		err := Commit(context.Background(), r, "a", func(depth int) note { return note{id: "new", tier: depth} }, func(with Lines[note]) error {
			next := p.now
			next.queues = with
			return p.save(next)
		})
		want := "a:one(x) a:two(y) a:new() x=1"
		if fault != "" {
			want = "a:one(x) a:two(y) x=1"
		}
		if p.want(t, want, want); (err == nil) != (fault == "") || fault == "" && p.now.queues["a"].queue[2].tier != 3 {
			t.Fatalf("%v, %+v", err, p.now)
		}
	}
}

// The queues are saved as lists by receiver, and nobody gets at them by what they are shown.
func TestLines(t *testing.T) {
	l := filled(map[string][]int{"a": {1, 2}, "none": {}})
	raw, err := l["a"].MarshalJSON()
	if err != nil || string(raw) != "[1,2]" {
		t.Fatalf("%s, %v", raw, err)
	}
	var line Line[int]
	if err := line.UnmarshalJSON(raw); err != nil || len(line.queue) != 2 {
		t.Fatalf("%+v, %v", line, err)
	}
	l.Of("a")[0] = 7
	for to, queue := range l.Each() {
		if to == "a" {
			queue[1] = 7
		}
	}
	shown(l.queuesOf())["a"][0] = 7
	if l["a"].queue[0] != 1 || l["a"].queue[1] != 2 || l.Waiting("a") != 2 || l.Waiting("none") != 0 {
		t.Fatalf("%+v", l)
	}
	l.Mended(func(_ string, n int) int { return n * 2 })
	if got := l.Of("a"); got[0] != 2 || got[1] != 4 {
		t.Fatalf("%v", got)
	}
}

// Amend also reaches the head that is being sent. A change that is not saved stays, and is saved later.
func TestAmend(t *testing.T) {
	ctx := context.Background()
	amend := func(s *sends, id string) (found, known bool) {
		return s.out().Amend(ctx, "a", func(at int, n note) (note, bool, bool) {
			return note{id: n.id, says: fmt.Sprint("at ", at)}, n.id == id, true
		})
	}
	s := newSends(&mail{queues: filled(map[string][]note{"a": {{id: "one", says: "x"}, {id: "two", says: "x"}}})})
	s.round(&chat{to: "a"})
	s.fault = refused
	if found, known := amend(s, "one"); !found || !known || s.later != 1 {
		t.Fatalf("found %v, known %v, %d saves later", found, known, s.later)
	}
	s.want(t, "a:one(at 0) a:two(x)", "a:one(x) a:two(x)")
	s.fault = ""
	if found, known := amend(s, "two"); !found || !known {
		t.Fatalf("found %v, known %v", found, known)
	}
	s.want(t, "a:one(at 0) a:two(at 1)", "a:one(at 0) a:two(at 1)")
	saves := s.saves
	if found, known := amend(s, "left"); found || !known || s.saves != saves {
		t.Fatalf("found %v, known %v", found, known)
	}
	s.loaded, s.unread = false, true
	if found, known := amend(s, "one"); found || known {
		t.Fatalf("a state that cannot be read: found %v, known %v", found, known)
	}
}
