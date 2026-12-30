package relay

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

// place is a message by where it waits.
type place struct{ to, id string }

// waitingModel is what one process and the store behind it should hold, told apart from how the package keeps it: which
// messages wait in each, whether the process read the store, and of which waiting ones somebody heard already.
type waitingModel struct {
	stored, waits, heard map[place]bool
	read                 bool
}

func (m *waitingModel) load() {
	if !m.read {
		m.waits, m.read = maps.Clone(m.stored), true
		m.forget()
	}
}

// forget: what was heard of a message counts as long as it waits.
func (m *waitingModel) forget() {
	maps.DeleteFunc(m.heard, func(p place, _ bool) bool { return !m.waits[p] })
}
func (m *waitingModel) save(fault string) {
	if fault != refused {
		m.stored = maps.Clone(m.waits)
	}
}

// Whatever happens in between, a message is stuck exactly while it waits although somebody heard what came of it, or it
// arrived, in this process: tries that end in any way, saves that fail or whose answer is lost, messages that others take
// out, move and put back, and processes that stop. The same IDs wait for both receivers, so that no mark can pass for
// another's. What could not leave is tried again after a while, never at once.
func TestRapidStuck(t *testing.T) {
	ctx := context.Background()
	var places []place
	for _, to := range []string{"a", "b"} {
		for _, id := range []string{"one", "two"} {
			places = append(places, place{to, id})
		}
	}
	rapid.Check(t, func(t *rapid.T) {
		disk := &mail{queues: filled(map[string][]note{"a": {{id: "one"}, {id: "two"}}, "b": {{id: "one"}, {id: "two"}}}), entries: map[string]string{"kept": "1"}}
		s, m := newSends(disk), &waitingModel{stored: map[place]bool{}, heard: map[place]bool{}}
		for _, p := range places {
			m.stored[p] = true
		}
		load := func() {
			s.out().Round(ctx, func(time.Time) {}, nil) // a list comes: the queues are read
			m.load()
		}
		load()
		p := places[0]
		for range rapid.IntRange(8, 30).Draw(t, "steps") {
			if rapid.IntRange(0, 2).Draw(t, "another message") == 0 { // what happens to one message in a row is what counts
				p = rapid.SampledFrom(places).Draw(t, "message")
			}
			is := func(n note) bool { return n.id == p.id }
			fault := rapid.SampledFrom([]string{"", refused, refused, unheard}).Draw(t, "fault")
			step := rapid.SampledFrom([]string{"try", "try", "try", "try", "try", "take", "take saved", "take saved", "discard", "move", "withdraw", "drop", "put back", "put back", "put back", "cleared", "emptied", "emptied", "restart"}).Draw(t, "step")
			load()
			queue := s.now.queues.of(p.to)
			at := slices.IndexFunc(queue, is)
			s.fault = fault
		step:
			switch step {
			case "try":
				if at < 0 {
					continue
				}
				Begin(&s.going, p.to, queue, at)
				o := Tried(queue[0], queue[0])
				leaves, told, arrived := rapid.IntRange(0, 3).Draw(t, "leaves") > 0, rapid.IntRange(0, 3).Draw(t, "told") > 0, rapid.Bool().Draw(t, "arrived")
				if arrived {
					o = o.Accepted()
				}
				if told {
					o = o.Told()
				}
				if leaves {
					o = o.Leaves()
				}
				if rapid.IntRange(0, 7).Draw(t, "taken out meanwhile") == 7 { // by another process, whose save this one has read
					s.now.queues.put(p.to, slices.Clone(queue[1:]))
					*s.disk = s.now.clone()
					delete(m.waits, p)
					m.save("")
					m.forget()
				}
				c := &chat{to: p.to}
				s.settle(c, o)
				switch {
				case leaves && m.waits[p]:
					if fault == "" {
						delete(m.waits, p)
						m.save("")
						m.forget()
						break
					}
					if fault == unheard {
						m.save("")
						delete(m.stored, p)
					}
					if again := c.heard[len(c.heard)-1]; again != fmt.Sprint("again ", ResaveAfter) {
						t.Fatalf("%s:%s could not leave, and is tried %q", p.to, p.id, again)
					}
					if m.read = false; told {
						m.heard[p] = true
					}
				case !leaves && arrived:
					m.save(fault)
				}
			case "take", "take saved", "discard", "move", "withdraw", "drop":
				if at < 0 {
					continue
				}
				other := place{to: map[string]string{"a": "b", "b": "a"}[p.to], id: p.id}
				if step == "move" && m.waits[other] {
					continue
				}
				switch step {
				case "take":
					s.out().Take(ctx, p.to, is)
				case "take saved":
					if len(s.out().TakeSaved(ctx, p.to, is)) == 0 { // it is as before
						if fault == unheard {
							m.save("")
							delete(m.stored, p)
						}
						break step
					}
				case "withdraw":
					NewOutbox(s, Queues[note](s), &s.tries, Record[string](s)).Withdraw(ctx, p.to, leaves(is))
				case "drop":
					Drop(ctx, s, Queues[note](s), &s.tries, p.to, is)
				case "discard":
					s.out().Discard(ctx, func(to string, n note) bool { return to == p.to && is(n) })
				case "move":
					s.out().Clear(p.to, func() bool { return true }, func(queue []note, _ bool) (stays []note, goes []Moved[note]) {
						for _, n := range queue {
							if is(n) {
								goes = append(goes, MovedTo(other.to, n))
							} else {
								stays = append(stays, n)
							}
						}
						return stays, goes
					}, func() {})
					m.waits[other] = true
				}
				delete(m.waits, p)
				m.save(fault)
				m.forget()
			case "put back":
				if s.out().PutBack(ctx, p.to, []note{{id: p.id}}, func(a, b note) bool { return a.id == b.id }) {
					m.waits[p] = true
					m.save(fault)
				}
			case "cleared":
				s.tries.Cleared(p.to, len(queue) == 0)
			case "emptied": // another process took out what waits for this receiver, and nobody read that but who tells of it
				s.now.queues.put(p.to, nil)
				*s.disk = s.now.clone()
				maps.DeleteFunc(m.waits, func(q place, _ bool) bool { return q.to == p.to })
				m.save("")
				m.forget()
				s.tries.Cleared(p.to, true)
			case "restart":
				s = newSends(disk)
				m.read, m.heard = false, map[place]bool{}
				load()
			}
			s.fault = ""
			var stuck, want []string
			for _, q := range places {
				name := fmt.Sprint(q.to, ":", q.id)
				if s.out().Stuck(q.to, q.id) {
					stuck = append(stuck, name)
				}
				if m.heard[q] {
					want = append(want, name)
				}
				if waits := hasID(s.now.queues.of(q.to), q.id, func(n note) string { return n.id }); waits != m.waits[q] {
					t.Fatalf("after %s of %v, save %q: %s waits %v, want %v", step, p, fault, name, waits, m.waits[q])
				}
			}
			if !slices.Equal(stuck, want) {
				t.Fatalf("after %s of %v, save %q: stuck are %q, want %q", step, p, fault, strings.Join(stuck, " "), strings.Join(want, " "))
			}
		}
	})
}

// leaves is a Withdrawal of the messages it holds for.
type leaves func(note) bool

func (l leaves) Take(_ string, n note) (note, bool)   { return n, !l(n) }
func (l leaves) Strike(_ string, n note) (note, bool) { return n, false }
func (l leaves) Enter(map[string]string) bool         { return false }

// stuckOne is a process that delivered the first of two messages for a and could not save that it left.
func stuckOne(t *testing.T) (*sends, *chat, note) {
	t.Helper()
	one, c := note{id: "one", says: "x"}, &chat{to: "a"}
	s := newSends(&mail{queues: filled(map[string][]note{"a": {one, {id: "two"}}}), entries: map[string]string{"kept": "1"}})
	s.round(c)
	s.fault = refused
	if s.settle(c, Tried(one, one).Accepted().Told().Leaves()); !s.out().Stuck("a", "one") {
		t.Fatal("not stuck")
	}
	s.fault = ""
	s.round(&chat{to: "nobody"}) // the state is read again
	return s, c, one
}

// A stuck message goes another way while others wait. One that waits there under its ID later is news: what comes of it is
// told, though the first was. Before, its mark stayed and kept that quiet.
func TestStuckGoesWithItsMessage(t *testing.T) {
	ctx := context.Background()
	is := func(n note) bool { return n.id == "one" }
	outbox := func(s *sends) Outbox[note, string] {
		return NewOutbox(s, Queues[note](s), &s.tries, Record[string](s))
	}
	for name, away := range map[string]func(s *sends){
		"taken":       func(s *sends) { s.out().Take(ctx, "a", is) },
		"taken saved": func(s *sends) { s.out().TakeSaved(ctx, "a", is) },
		"discarded":   func(s *sends) { s.out().Discard(ctx, func(_ string, n note) bool { return is(n) }) },
		"dropped":     func(s *sends) { Drop(ctx, s, Queues[note](s), &s.tries, "a", is) },
		"moved": func(s *sends) {
			s.out().Clear("a", func() bool { return true }, func(queue []note, _ bool) ([]note, []Moved[note]) {
				return queue[1:], []Moved[note]{MovedTo("b", queue[0])}
			}, func() {})
		},
		"swept": func(s *sends) { s.out().Sweep(ctx, start, sweep{gone: "one"}) },
		"replaced": func(s *sends) {
			s.out().Rewrite(ctx, "a", func(n note) (note, bool, bool) { return note{id: "other"}, is(n), true })
		},
		"withdrawn":      func(s *sends) { outbox(s).Withdraw(ctx, "a", leaves(is)) },
		"withdrawn, all": func(s *sends) { outbox(s).WithdrawAll(ctx, leaves(is), new(bool)) },
		"reassigned":     func(s *sends) { _, _ = outbox(s).Reassign(ctx, leaves(is)) },
		"moved by its feature": func(s *sends) {
			_, _ = outbox(s).Move(ctx, "a", "b", func(n note) (note, bool) { return n, is(n) })
		},
		"gone in the store": func(s *sends) {
			s.disk.queues.put("a", s.disk.queues.of("a")[1:])
			s.loaded = false
			s.round(&chat{to: "nobody"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, c, one := stuckOne(t)
			away(s)
			if hasID(s.now.queues.of("a"), "one", c.ID) || !hasID(s.now.queues.of("a"), "two", c.ID) {
				t.Fatalf("%q waits", s.now)
			}
			r, _ := s.receiver("a")
			if saved, added := r.EnqueueOnce(ctx, one); !saved || !added || s.out().Stuck("a", "one") {
				t.Fatalf("it waits again (%v, %v), and is stuck: %v", saved, added, s.out().Stuck("a", "one"))
			}
		})
	}
}

// A message that was to go and is back, as that was not saved, is stuck still: it is told of no second time.
func TestStuckStaysWithItsMessage(t *testing.T) {
	ctx := context.Background()
	is := func(n note) bool { return n.id == "one" }
	for name, back := range map[string]func(s *sends){
		"taken saved": func(s *sends) { s.out().TakeSaved(ctx, "a", is) },
		"reassigned": func(s *sends) {
			_, _ = NewOutbox(s, Queues[note](s), &s.tries, Record[string](s)).Reassign(ctx, leaves(is))
		},
		"moved by its feature": func(s *sends) {
			_, _ = NewOutbox(s, Queues[note](s), &s.tries, Record[string](s)).Move(ctx, "a", "b", func(n note) (note, bool) { return n, is(n) })
		},
	} {
		s, _, _ := stuckOne(t)
		s.fault = refused
		if back(s); ids(s.now.queues.of("a")) != "one two" || !s.out().Stuck("a", "one") {
			t.Errorf("%s: %q waits, stuck %v", name, s.now, s.out().Stuck("a", "one"))
		}
	}
}
