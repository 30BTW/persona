package relay

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

// takeBack withdraws what says one of words. What else a struck message says is told again if it did not arrive.
type takeBack struct {
	words []string
	seen  []string // what it was asked about, by whether it could be taken
}

func (w *takeBack) Take(to string, n note) (note, bool) {
	w.seen = append(w.seen, "take "+n.id)
	return n, !slices.Contains(w.words, n.says)
}
func (w *takeBack) Strike(to string, n note) (note, bool) {
	w.seen = append(w.seen, "strike "+n.id)
	if !slices.Contains(w.words, n.says) || n.struck {
		return n, false
	}
	n.struck = true
	return n, true
}
func (w *takeBack) Enter(entries map[string]string) bool {
	n := len(entries)
	maps.DeleteFunc(entries, func(key, _ string) bool { return slices.Contains(w.words, key) })
	return len(entries) != n
}

func full() *mail {
	return &mail{queues: filled(map[string][]note{
		"a": {{id: "going", says: "x"}, {id: "doubt", says: "x", unsure: true}, {id: "waits", says: "x"}, {id: "other", says: "y"}},
		"b": {{id: "alone", says: "x"}},
	}), entries: map[string]string{"x": "1", "y": "2"}}
}

const (
	asFull    = "a:going(x) a:doubt(x) a:waits(x) a:other(y) b:alone(x) x=1 y=2"
	withdrawn = "a:going(x)! a:doubt(x)! a:other(y) y=2"
)

func TestWithdraw(t *testing.T) {
	all := func(p *post, owed *bool) *takeBack {
		w := &takeBack{words: []string{"x"}}
		p.outbox().WithdrawAll(context.Background(), w, owed)
		return w
	}
	t.Run("what is on its way is only struck", func(t *testing.T) {
		p, owed := newPost(full()), false
		p.sending["a"] = true
		w := all(p, &owed)
		p.want(t, withdrawn, withdrawn)
		slices.Sort(w.seen)
		if got := strings.Join(w.seen, ", "); got != "strike doubt, strike going, take alone, take other, take waits" {
			t.Errorf("asked about %s", got)
		}
		if p.saves != 1 || owed {
			t.Errorf("%d saves, owed %v", p.saves, owed)
		}
		if all(p, &owed); p.saves != 1 {
			t.Errorf("a second time, with nothing left: %d saves", p.saves)
		}
	})
	t.Run("a caller that comes back saves it then", func(t *testing.T) {
		p, owed := newPost(full()), false
		p.sending["a"], p.fault = true, refused
		all(p, &owed)
		p.want(t, withdrawn, asFull)
		if !owed || p.later != 0 {
			t.Errorf("owed %v, %d later saves", owed, p.later)
		}
		all(p, &owed)
		p.want(t, withdrawn, withdrawn)
		if owed {
			t.Error("still owed")
		}
	})
	t.Run("from one queue, saved later", func(t *testing.T) {
		p := newPost(full())
		p.fault = refused
		p.outbox().Withdraw(context.Background(), "b", &takeBack{words: []string{"x"}})
		p.want(t, "a:going(x) a:doubt(x) a:waits(x) a:other(y) y=2", asFull)
		if p.later != 1 {
			t.Errorf("%d later saves", p.later)
		}
	})
	t.Run("nothing is changed in a state nobody can read", func(t *testing.T) {
		p, owed := newPost(full()), true
		p.unread = true
		if all(p, &owed); p.saves != 0 || !owed {
			t.Errorf("%d saves, owed %v", p.saves, owed)
		}
	})
}

func TestRegisterAndSettle(t *testing.T) {
	const added = "a:going(x) a:doubt(x) a:waits(x) a:other(y) b:alone(x) x=1 y=2 z=3"
	add := func(entries map[string]string) bool { entries["z"] = "3"; return true }
	for fault, disk := range map[string]string{"": added, refused: asFull, unheard: added} {
		p := newPost(full())
		p.fault = fault
		err := p.outbox().Register(context.Background(), add)
		if (err == nil) != (fault == "") {
			t.Errorf("%q: %v", fault, err)
		}
		memory := asFull
		if fault == "" {
			memory = added
		}
		p.want(t, memory, disk)
		if p.later != 0 {
			t.Errorf("%q: %d later saves", fault, p.later)
		}
	}
	p := newPost(full())
	p.fault = refused
	p.outbox().Settle(context.Background(), add)
	if p.want(t, added, asFull); p.later != 1 {
		t.Errorf("%d later saves", p.later)
	}
	p.saves = 0
	p.outbox().Settle(context.Background(), func(map[string]string) bool { return false })
	if err := p.outbox().Register(context.Background(), func(map[string]string) bool { return false }); err != nil || p.saves != 0 {
		t.Errorf("nothing changed: %v, %d saves", err, p.saves)
	}
	p = newPost(&mail{})
	if err := p.outbox().Register(context.Background(), add); err != nil || p.disk.String() != "z=3" {
		t.Errorf("the first entry: %v, %q", err, p.disk)
	}
}

func TestRestoreSeesTheQueues(t *testing.T) {
	p := newPost(full())
	ok := p.outbox().Restore(context.Background(), func(queues map[string][]note, entries map[string]string) bool {
		for _, queue := range queues {
			for _, n := range queue {
				delete(entries, n.says)
			}
		}
		return true
	})
	const want = "a:going(x) a:doubt(x) a:waits(x) a:other(y) b:alone(x)"
	if p.want(t, want, want); !ok {
		t.Error("not read")
	}
	p.unread, p.loaded = true, false
	if p.outbox().Restore(context.Background(), func(map[string][]note, map[string]string) bool { panic("asked") }) ||
		p.outbox().Read(context.Background(), func(map[string][]note, map[string]string) { panic("shown") }) {
		t.Error("read a state nobody can read")
	}
}

// aside is a second record that is saved with the outbox.
type aside map[string]map[string]int

func (a aside) Entries() map[string]int     { return a["book"] }
func (a aside) SetEntries(e map[string]int) { a["book"] = e }

// The queues, the entries and a second record go together: when the save fails all three are as before, whichever operation
// it was, and nobody hears of the entries. Every revocation runs, also after one that found something.
func TestRecordsGoTogether(t *testing.T) {
	ctx := context.Background()
	for name, do := range map[string]func(o Outbox[note, string]) error{
		"Commit": func(o Outbox[note, string]) error {
			var heard map[string]string
			err := o.Commit(ctx, func(e map[string]string) { delete(e, "x") }, func(e map[string]string) { heard = maps.Clone(e) })
			if (err == nil) != (heard != nil) || err == nil && len(heard) != 1 {
				t.Errorf("Commit: %v, and the entries were published as %v", err, heard)
			}
			return err
		},
		"RegisterWithin": func(o Outbox[note, string]) error {
			return o.RegisterWithin(ctx, func(e map[string]string) bool { delete(e, "x"); return true })
		},
		"Reassign": func(o Outbox[note, string]) error {
			_, err := o.Reassign(ctx, &takeBack{words: []string{"x"}})
			return err
		},
	} {
		for _, fault := range []string{"", refused} {
			p, book := newPost(full()), aside{"book": {"old": 1}}
			p.fault = fault
			err := do(WithRecord(p.outbox(), book, func(e map[string]int) { e["new"] = 2 }))
			if (err == nil) != (fault == "") || (len(book["book"]) == 2) != (fault == "") || book["book"]["old"] != 1 {
				t.Errorf("%s, save %q: %v, the second record is %v", name, fault, err, book["book"])
			}
			if fault != "" {
				p.want(t, asFull, asFull)
			} else if _, left := p.disk.entries["x"]; left {
				t.Errorf("%s: %q was not saved", name, p.disk)
			}
		}
	}
	p, owed, asked := newPost(full()), false, 0
	found := func() bool { asked++; return true }
	p.outbox().WithdrawAll(ctx, &takeBack{words: []string{"x"}}, &owed, found, found)
	p.outbox().WithdrawAll(ctx, &takeBack{}, &owed, func() bool { asked++; return false }, found)
	if asked != 4 || p.saves != 2 {
		t.Errorf("%d of 4 revocations ran, %d saves; want 2", asked, p.saves)
	}
	if p.outbox().WithdrawAll(ctx, &takeBack{}, &owed, func() bool { return false }); p.saves != 2 {
		t.Error("saved though nothing was revoked")
	}
}

// What an operation shows of the queues is the caller's own.
func TestShownQueuesAreCopies(t *testing.T) {
	ctx, p := context.Background(), newPost(full())
	spoilAll := func(queues map[string][]note, _ map[string]string) {
		for to, queue := range queues {
			spoil(queue)
			delete(queues, to)
		}
	}
	if !p.outbox().Read(ctx, spoilAll) || !p.outbox().ReadWithin(ctx, spoilAll) ||
		!p.outbox().Restore(ctx, func(q map[string][]note, e map[string]string) bool { spoilAll(q, e); return false }) {
		t.Fatal("not read")
	}
	p.want(t, asFull, asFull)
}

// supersedes takes the place of a message that says x, unless one of the queue is still open.
type supersedes struct{ open string }

func (s supersedes) Blocked(n note) bool { return n.id == s.open }
func (s supersedes) Over(n note) (note, bool) {
	return note{id: "new", says: "x"}, n.says == "x"
}
func (s supersedes) Enter(entries map[string]string) bool { delete(entries, "x"); return true }

func TestReplace(t *testing.T) {
	replace := func(p *post, open string) bool {
		return p.outbox().Replace(context.Background(), "a", supersedes{open})
	}
	const replaced = "a:going(x) a:doubt(x) a:new(x) a:other(y) b:alone(x) y=2"
	for fault, disk := range map[string]string{"": replaced, refused: asFull, unheard: replaced, gone: asFull, after: replaced} {
		p := newPost(full())
		p.sending["a"], p.fault = true, fault
		if got := replace(p, ""); got != (fault == "") {
			t.Errorf("%q: replaced %v", fault, got)
		}
		memory := asFull
		if fault == "" {
			memory = replaced
		}
		p.want(t, memory, disk)
	}
	p := newPost(full())
	if replace(p, "other") || p.saves != 0 {
		t.Error("replaced one beside a message that is still open")
	}
	p = newPost(&mail{queues: filled(map[string][]note{"a": {{id: "sent", says: "x", tried: true}}})})
	if replace(p, "") {
		t.Error("replaced a message that was tried")
	}
	p = newPost(&mail{queues: filled(map[string][]note{"a": {{id: "sent", says: "x"}}})})
	p.sending["a"] = true
	if replace(p, "") {
		t.Error("replaced the message being sent")
	}
}

// revised is the message id with what is true of it now.
type revised struct {
	id    string
	left  *note
	moved map[string]note
	keep  string // goes back among the entries
	no    bool
}

func (r revised) Find(queue []note) ([]note, int, bool) {
	at := slices.IndexFunc(queue, func(n note) bool { return n.id == r.id })
	return queue, at, at >= 0
}
func (r revised) Left() (note, bool) {
	if r.left == nil {
		return note{}, false
	}
	return *r.left, true
}
func (r revised) Moved(map[string][]note, map[string]string) (map[string]note, bool) {
	return r.moved, !r.no
}
func (r revised) Enter(entries map[string]string) bool {
	if r.keep != "" {
		entries[r.keep] = "again"
	}
	return true
}

func TestRevise(t *testing.T) {
	r := revised{id: "waits", left: &note{id: "waits", says: "less"}, moved: map[string]note{"b": {id: "moved", says: "x"}, "c": {id: "first", says: "z"}}, keep: "w"}
	const done = "a:going(x) a:doubt(x) a:waits(less) a:other(y) b:alone(x) b:moved(x) c:first(z) w=again x=1 y=2"
	for fault, disk := range map[string]string{"": done, refused: asFull, unheard: done, gone: asFull, after: done} {
		p := newPost(full())
		p.fault = fault
		if got := p.outbox().Revise(context.Background(), "a", false, r); got != (fault == "") {
			t.Errorf("%q: revised %v", fault, got)
		}
		memory := asFull
		if fault == "" {
			memory = done
		}
		if p.want(t, memory, disk); len(p.left) != 0 {
			t.Errorf("%q: left %v", fault, p.left)
		}
	}
	p := newPost(full())
	if !p.outbox().Revise(context.Background(), "b", false, revised{id: "alone"}) || p.disk.queues["b"].queue != nil || !slices.Equal(p.left, []string{"b:alone"}) {
		t.Errorf("the last message gone: %q, left %v", p.disk, p.left)
	}
	refuses := func(name string, p *post, ctx context.Context, sender bool, r revised) {
		t.Helper()
		if p.outbox().Revise(ctx, "a", sender, r) || p.disk.String() != asFull || p.now.String() != asFull {
			t.Errorf("%s: revised, stored %q", name, p.disk)
		}
	}
	p = newPost(full())
	p.held["a"] = true
	refuses("a queue being moved", p, context.Background(), false, r)
	p.held["a"], p.sending["a"] = false, true
	refuses("a queue being sent from", p, context.Background(), false, r)
	refuses("a message that is gone", p, context.Background(), true, revised{id: "nobody"})
	refuses("not now", p, context.Background(), true, revised{id: "waits", no: true})
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	refuses("a caller that gave up", p, canceled, true, r)
	if !p.outbox().Revise(context.Background(), "a", true, r) {
		t.Error("the sender itself may not revise")
	}
}

func TestMove(t *testing.T) {
	move := func(p *post, from string) (bool, error) {
		return p.outbox().Move(context.Background(), from, "b", func(n note) (note, bool) { n.id += ">"; return n, n.says == "x" })
	}
	const moved = "a:doubt(x) a:other(y) b:alone(x) b:going>(x) b:waits>(x) x=1 y=2"
	for fault, disk := range map[string]string{"": moved, refused: asFull, unheard: moved} {
		p := newPost(full())
		p.fault = fault
		ok, err := move(p, "a")
		if ok != (fault == "") || (err == nil) != ok {
			t.Errorf("%q: %v, %v", fault, ok, err)
		}
		memory := asFull
		if ok {
			memory = moved
		}
		p.want(t, memory, disk)
	}
	p := newPost(full())
	p.sending["a"] = true
	if ok, err := move(p, "a"); ok || err != nil || p.saves != 0 {
		t.Errorf("while the first is being sent: %v, %v, %d saves", ok, err, p.saves)
	}
	if ok, err := move(p, "nobody"); ok || err != nil || p.saves != 0 {
		t.Errorf("nothing to move: %v, %v, %d saves", ok, err, p.saves)
	}
}

// handOver turns every queued x back into an entry for somebody else.
type handOver struct{ takeBack }

func (h *handOver) Enter(entries map[string]string) bool {
	entries["x"] = "somebody else"
	return true
}

func TestReassign(t *testing.T) {
	const done = "a:doubt(x) a:other(y) x=somebody else y=2"
	for fault, disk := range map[string]string{"": done, refused: asFull, unheard: done} {
		p := newPost(full())
		p.fault = fault
		saved, err := p.outbox().Reassign(context.Background(), &handOver{takeBack{words: []string{"x"}}})
		if (err == nil) != (fault == "") {
			t.Errorf("%q: %v", fault, err)
		}
		if err != nil {
			p.want(t, asFull, disk)
			continue
		}
		p.want(t, done, disk)
		if saved["x"] != "somebody else" || !slices.Equal(p.left, []string{"b:"}) {
			t.Errorf("saved %v, left %v", saved, p.left)
		}
		saved["x"] = "" // the caller's own
		p.want(t, done, disk)
	}
	p := newPost(full())
	p.unread = true
	if _, err := p.outbox().Reassign(context.Background(), &handOver{}); !errors.Is(err, ErrUnreadable) {
		t.Errorf("with an unreadable state: %v", err)
	}
}

// Whatever happens in between, with saves that fail, saves whose answer is lost, and processes that stop: a word that was
// registered is stored among the entries or in a queue until it is taken back, and a message that is being sent or may have
// arrived is never changed but for the mark that it is not to be sent again.
func TestRapidNothingIsLostAndNothingSentIsChanged(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		p := newPost(&mail{queues: filled(map[string][]note{}), entries: map[string]string{}})
		owned := map[string]bool{} // registered, and saved
		next, owed := 0, false
		ctx := context.Background()
		receivers := []string{"a", "b"}
		stored := func(word string) bool {
			if _, ok := p.disk.entries[word]; ok {
				return true
			}
			for _, queue := range p.disk.queues {
				for _, n := range queue.queue {
					if slices.Contains(strings.Fields(n.says), word) {
						return true
					}
				}
			}
			return false
		}
		for range rapid.IntRange(5, 30).Draw(t, "steps") {
			if p.stopped || rapid.IntRange(0, 9).Draw(t, "restart") == 0 {
				p, owed = p.restarted(), false
			}
			if !p.loaded {
				p.outbox().Read(ctx, func(map[string][]note, map[string]string) {})
			}
			fixed := map[string]note{}
			for to, queue := range p.now.queues {
				for i, n := range queue.queue {
					if i == 0 && p.sending[to] || p.Unsure(n) {
						fixed[to+n.id] = n
					}
				}
			}
			p.fault = rapid.SampledFrom([]string{"", "", "", refused, unheard, gone, after}).Draw(t, "fault")
			to := rapid.SampledFrom(receivers).Draw(t, "to")
			words := slices.Sorted(maps.Keys(owned))
			switch op := rapid.SampledFrom([]string{"register", "register", "enqueue", "enqueue", "enqueue", "send", "withdraw", "replace", "move", "revise"}).Draw(t, "op"); op {
			case "register":
				next++
				word := fmt.Sprint("w", next)
				if p.outbox().Register(ctx, func(entries map[string]string) bool { entries[word] = "1"; return true }) == nil {
					owned[word] = true
				}
			case "enqueue":
				if waiting := slices.Sorted(maps.Keys(p.now.entries)); len(waiting) > 0 {
					next++
					n := note{id: fmt.Sprint("n", next), says: waiting[0], tier: rapid.IntRange(0, 2).Draw(t, "tier")}
					_, _ = enqueue(p, to, n, true)
				}
			case "send":
				p.sending[to] = !p.sending[to] && len(p.now.queues[to].queue) > 0
				if queue := p.now.queues[to].queue; !p.sending[to] && len(queue) > 0 && !p.Tried(queue[0]) {
					p.now.queues[to] = Line[note]{slices.Clone(queue)}
					p.now.queues[to].queue[0].tried, p.now.queues[to].queue[0].unsure = true, true
				}
				p.fault = ""
				fixed = nil
			case "withdraw":
				if len(words) > 0 {
					word := rapid.SampledFrom(words).Draw(t, "word")
					delete(owned, word)
					p.outbox().WithdrawAll(ctx, &takeBack{words: []string{word}}, &owed)
				}
			case "replace":
				p.outbox().Replace(ctx, to, joins{})
			case "move":
				_, _ = p.outbox().Move(ctx, to, "a", func(n note) (note, bool) { return n, to != "a" })
			case "revise":
				if queue := p.now.queues[to].queue; len(queue) > 0 && !p.Tried(queue[0]) {
					p.outbox().Revise(ctx, to, false, revised{id: queue[0].id, keep: queue[0].says})
				}
			}
			p.fault = ""
			for to, queue := range p.now.queues {
				for _, n := range queue.queue {
					was, ok := fixed[to+n.id]
					if n.struck = was.struck; ok && n != was {
						t.Fatalf("%+v became %+v", was, n)
					}
					delete(fixed, to+n.id)
				}
			}
			if len(fixed) > 0 && !p.stopped {
				t.Fatalf("left its queue while it was being sent: %+v", fixed)
			}
			for word := range owned {
				if !stored(word) {
					t.Fatalf("%s is lost: stored %q, in memory %q", word, p.disk, p.now)
				}
			}
		}
	})
}

// joins takes the place of a message with all it says.
type joins struct{}

func (joins) Blocked(note) bool            { return false }
func (joins) Over(n note) (note, bool)     { n.id += "'"; return n, true }
func (joins) Enter(map[string]string) bool { return false }
