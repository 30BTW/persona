package relay

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"pgregory.net/rapid"
)

func TestWakeMovesWhatIsDue(t *testing.T) {
	layouts(t, func(t *testing.T, d *disk) {
		m, s := &manager{disk: d}, &sender{now: start}
		woken := m.wake(s)
		if _, _, again := woken.Again(); !woken.Moved() || again || !woken.Next().Equal(start.Add(24*time.Hour)) || woken.Refused() != nil {
			t.Fatalf("woken = %+v", woken)
		}
		d.want(t, "ahead a+b", "tomorrow")
		// The queue is saved before the rows go: the other way round, a stop in between loses the messages.
		if want := map[bool][]string{false: {"save"}, true: {"save", "delete"}}[d.own]; !slices.Equal(m.writes, want) {
			t.Fatalf("writes = %q, want %q", m.writes, want)
		}
		if s.slots != 1 || s.admitted != 1 || ids(m.queue.of("")) != "ahead a+b" || ids(m.quiet) != "tomorrow" {
			t.Fatalf("holds %d slots and %d admissions, queue %q, quiet %q", s.slots, s.admitted, ids(m.queue.of("")), ids(m.quiet))
		}
	})
}

// Whatever happens to a wake's writes, the message is in the queue once after the next one, in this manager or another:
// not lost, and not twice, which row storage could never take out again (#44214).
func TestWakeAfterAFailedWrite(t *testing.T) {
	for _, write := range []string{"save", "delete"} {
		for _, fault := range []string{refused, unheard, gone, after} {
			for _, successor := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s %s, successor %v", write, fault, successor), func(t *testing.T) {
					layouts(t, func(t *testing.T, d *disk) {
						m, s := &manager{disk: d, fault: map[string]string{write: fault}}, &sender{now: start}
						first := m.wake(s)
						if stored := ids(d.queue) + " " + ids(d.quiet); write == "save" && fault == refused && stored != "ahead a b tomorrow" {
							t.Fatalf("a refused save stored %q", stored)
						}
						if at, _, again := first.Again(); again && (s.slots != 0 || s.admitted != 0 || first.Moved() || !at.Equal(start.Add(retryAfter))) {
							t.Fatalf("a wake to try again keeps %d slots and %d admissions: %+v", s.slots, s.admitted, first)
						}
						if m.stopped || successor {
							m = &manager{disk: d}
						}
						m.wake(&sender{now: start})
						d.want(t, "ahead a+b", "tomorrow")
						if ids(m.queue.of("")) != "ahead a+b" || ids(m.quiet) != "tomorrow" {
							t.Fatalf("in memory: queue %q, quiet %q", ids(m.queue.of("")), ids(m.quiet))
						}
					})
				})
			}
		}
	}
}

func TestWakeFindsItsMessageQueued(t *testing.T) {
	layouts(t, func(t *testing.T, d *disk) {
		d.queue = append(d.queue, note{id: "a+b"}, note{id: "behind"})
		m, s := &manager{disk: d}, &sender{now: start, limit: errors.New("not asked"), next: start.Add(time.Hour)}
		if woken := m.wake(s); !woken.Moved() || s.slots != 0 || s.admitted != 0 {
			t.Fatalf("woken = %+v, %d slots, %d admissions", woken, s.slots, s.admitted)
		}
		d.want(t, "ahead a+b behind", "tomorrow")
	})
}

func TestWakeWaits(t *testing.T) {
	later := start.Add(time.Hour)
	for _, tc := range []struct {
		name   string
		in     func(*manager)
		s      sender
		again  time.Time
		behind bool
	}{
		{"the state cannot be read", func(m *manager) { m.unread = true }, sender{}, start.Add(retryAfter), false},
		{"a send is under way", func(m *manager) { m.busy = true }, sender{}, start.Add(busyDelay), false},
		{"the sender's wake cap", func(*manager) {}, sender{next: later}, later, true},
		{"too many wait for the rate", func(*manager) {}, sender{limit: BacklogFull(20, 20)}, start.Add(retryAfter), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			layouts(t, func(t *testing.T, d *disk) {
				m, s := &manager{disk: d}, tc.s
				tc.in(m)
				s.now = start
				at, behind, again := m.wake(&s).Again()
				if !again || !at.Equal(tc.again) || behind != tc.behind || s.slots != 0 || len(m.writes) != 0 {
					t.Fatalf("again %v at %v, behind %v, %d slots, writes %q", again, at, behind, s.slots, m.writes)
				}
				d.want(t, "ahead", "a b tomorrow")
			})
		})
	}
}

func TestWakeRefusedForGood(t *testing.T) {
	for _, fault := range []string{"", refused} {
		layouts(t, func(t *testing.T, d *disk) {
			m, s := &manager{disk: d, fault: map[string]string{"update": fault}}, &sender{now: start, limit: errors.New("hop 9")}
			woken := m.wake(s)
			if _, _, again := woken.Again(); again || woken.Moved() || woken.Refused() != s.limit || s.slots != 0 {
				t.Fatalf("woken = %+v, %d slots", woken, s.slots)
			}
			d.want(t, "ahead", "a b tomorrow")
			if saved := d.quiet[0].due == never; saved != (fault == "" || !d.own) || m.loaded != saved {
				t.Fatalf("refusal saved %v, still in memory %v", saved, m.loaded)
			}
		})
	}
}

func TestNothingToMove(t *testing.T) {
	layouts(t, func(t *testing.T, d *disk) {
		d.quiet = d.quiet[2:]
		m := &manager{disk: d}
		woken := m.wake(&sender{now: start})
		if _, _, again := woken.Again(); again || woken.Moved() || !woken.Next().Equal(start.Add(24*time.Hour)) {
			t.Fatalf("woken = %+v", woken)
		}
		d.quiet, m.loaded = nil, false
		if taken, err := m.release(&sender{}); taken != nil || err != nil || len(m.writes) != 0 {
			t.Fatalf("release = %v, %v, writes %q", taken, err, m.writes)
		}
	})
}

func TestReleaseMovesEverythingInOneWrite(t *testing.T) {
	layouts(t, func(t *testing.T, d *disk) {
		m, s := &manager{disk: d}, &sender{now: start}
		taken, err := m.release(s)
		if err != nil || ids(taken) != "a b tomorrow" || s.recorded != ids(taken) || s.told != ids(taken) || len(m.writes) != 1 {
			t.Fatalf("release = %q, %v; recorded %q, told %q, writes %q", ids(taken), err, s.recorded, s.told, m.writes)
		}
		d.want(t, "ahead all:a+b+tomorrow", "")
	})
}

// A release that fails changes nothing the owner can see: what is kept stays kept, or all of it is in the queue.
func TestReleaseAfterAFailedWrite(t *testing.T) {
	for _, fault := range []string{refused, unheard, gone, after} {
		t.Run(fault, func(t *testing.T) {
			layouts(t, func(t *testing.T, d *disk) {
				m, s := &manager{disk: d, fault: map[string]string{"save": fault, "release": fault}}, &sender{now: start}
				if taken, err := m.release(s); err == nil || taken != nil || s.recorded != "" || s.told != "" || m.loaded {
					t.Fatalf("release = %q, %v; recorded %q, told %q, in memory %v", ids(taken), err, s.recorded, s.told, m.loaded)
				}
				if ids(m.queue.of("")) != "ahead" || ids(m.quiet) != "a b tomorrow" {
					t.Fatalf("in memory: queue %q, quiet %q", ids(m.queue.of("")), ids(m.quiet))
				}
				if fault == refused || fault == gone {
					d.want(t, "ahead", "a b tomorrow")
				}
				if _, err := (&manager{disk: d}).release(s); err != nil {
					t.Fatal(err)
				}
				d.want(t, "ahead all:a+b+tomorrow", "")
			})
		})
	}
}

// The owner asks for the messages a wake has queued and could not take off their rows: they go in again, but under
// another ID, so that each copy can leave the queue.
func TestReleaseAfterAWakeThatKeptItsRows(t *testing.T) {
	layouts(t, func(t *testing.T, d *disk) {
		m := &manager{disk: d, fault: map[string]string{"delete": refused}}
		m.wake(&sender{now: start})
		if _, err := m.release(&sender{now: start}); err != nil {
			t.Fatal(err)
		}
		if d.own {
			d.want(t, "ahead a+b all:a+b+tomorrow", "")
		} else {
			d.want(t, "ahead a+b all:tomorrow", "")
		}
	})
}

func TestReleaseIsRefused(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   func(*manager)
		want error
	}{
		{"unread", func(m *manager) { m.unread = true }, errUnread},
		{"a send is under way", func(m *manager) { m.busy = true }, ErrInFlight},
		{"another send takes them along", func(m *manager) { m.reserved = true }, ErrReserved},
	} {
		t.Run(tc.name, func(t *testing.T) {
			layouts(t, func(t *testing.T, d *disk) {
				m := &manager{disk: d}
				tc.in(m)
				if taken, err := m.release(&sender{}); taken != nil || err != tc.want || len(m.writes) != 0 {
					t.Fatalf("release = %v, %v, writes %q; want %v", taken, err, m.writes, tc.want)
				}
				d.want(t, "ahead", "a b tomorrow")
			})
		})
	}
}

// Over any run of messages kept, wakes, releases, deliveries, failed writes and restarts, no kept message is lost and no
// queue holds a message twice.
func TestQuietMessagesAreNeverLostNorQueuedTwice(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		d := &disk{own: rapid.Bool().Draw(t, "own rows")}
		m, now, kept, delivered := &manager{disk: d}, start, 0, map[string]bool{}
		for range rapid.IntRange(1, 25).Draw(t, "steps") {
			if m.stopped {
				m = &manager{disk: d}
			}
			m.fault = map[string]string{}
			for _, write := range []string{"save", "delete", "release"} {
				m.fault[write] = rapid.SampledFrom([]string{"", "", refused, unheard, gone, after}).Draw(t, write)
			}
			switch rapid.SampledFrom([]string{"keep", "wake", "wake", "release", "deliver", "restart"}).Draw(t, "step") {
			case "keep":
				d.quiet = append(slices.Clone(d.quiet), note{id: fmt.Sprintf("n%d.", kept), due: now.Add(time.Duration(rapid.IntRange(0, 2).Draw(t, "due")) * time.Hour)})
				kept++
				m = &manager{disk: d}
			case "wake":
				now = now.Add(time.Hour)
				m.wake(&sender{now: now})
			case "release":
				_, _ = m.release(&sender{now: now})
			case "deliver":
				if len(d.queue) > 0 {
					delivered[d.queue[0].id], d.queue = true, slices.Clone(d.queue[1:])
				}
				m = &manager{disk: d}
			case "restart":
				m = &manager{disk: d}
			}
			seen, everywhere := map[string]bool{}, ids(d.quiet)
			for _, n := range d.queue {
				if seen[n.id] {
					t.Fatalf("%s is queued twice: %q", n.id, ids(d.queue))
				}
				seen[n.id] = true
				everywhere += "+" + n.id
			}
			for id := range delivered {
				everywhere += "+" + id
			}
			for i := range kept {
				if id := fmt.Sprintf("n%d.", i); !strings.Contains(everywhere, id) {
					t.Fatalf("%s is lost: quiet %q, queue %q, delivered %v", id, ids(d.quiet), ids(d.queue), delivered)
				}
			}
		}
	})
}
