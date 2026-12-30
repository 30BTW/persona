package relay

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// note is a message: id is what it keeps through restarts, due when a quiet one wakes its receiver. says is what it tells,
// tier its place in line. tried: a send of it began; unsure: nobody knows whether it arrived, or it is struck.
type note struct {
	id            string
	due           time.Time
	says          string
	tier          int
	tried, unsure bool
	struck        bool
}

func ids(notes []note) string {
	var out []string
	for _, n := range notes {
		out = append(out, n.id)
	}
	return strings.Join(out, " ")
}

// disk is what is stored. own: quiet messages have rows of their own, apart from the document with the queue.
type disk struct {
	own          bool
	queue, quiet []note
}

// What a write does. A manager that is gone writes nothing any more.
const (
	refused = "refused" // not stored, and the writer hears so
	unheard = "unheard" // stored, but the answer is lost
	gone    = "gone"    // the manager stops before it
	after   = "after"   // the manager stops right after it
)

var errWrite = errors.New("write failed")

// manager is one process: the state in its memory over disk, as Book.
type manager struct {
	disk         *disk
	fault        map[string]string // by write: save, delete, update, release
	stopped      bool
	loaded       bool
	queue        Lines[note] // of the one receiver there is
	quiet        []note
	busy, unread bool
	reserved     bool
	writes       []string
	locked       bool
}

func (m *manager) Lock() {
	if m.locked {
		panic("locked twice")
	}
	m.locked = true
}
func (m *manager) Unlock() { m.locked = false }

func (m *manager) Load(context.Context) bool {
	if !m.locked {
		panic("read without the lock")
	}
	if !m.loaded && !m.unread {
		m.quiet, m.loaded = slices.Clone(m.disk.quiet), true
		m.queue.put("", slices.Clone(m.disk.queue))
	}
	return m.loaded
}
func (m *manager) DropExpired()              {}
func (m *manager) Same(queued, n note) bool  { return queued.id == n.id }
func (m *manager) Queued(n note, _ int) note { return n }
func (m *manager) Lines() *Lines[note]       { return &m.queue }
func (m *manager) To() string                { return "" }
func (m *manager) Quiet() []note             { return m.quiet }
func (m *manager) SetQuiet(q []note)         { m.quiet = q }
func (m *manager) Tier(n note) int           { return n.tier }
func (m *manager) Tried(n note) bool         { return n.tried || n.unsure || n.struck }
func (m *manager) Sending() bool             { return m.busy }
func (m *manager) Busy() bool                { return m.busy }
func (m *manager) Reserved([]note) bool      { return m.reserved }
func (m *manager) OwnRows() bool             { return m.disk.own }
func (m *manager) Reload()                   { m.loaded = false }

// write stores through store unless the fault of name says otherwise.
func (m *manager) write(name string, store func()) error {
	if !m.locked {
		panic("wrote without the lock")
	}
	fault := m.fault[name]
	delete(m.fault, name)
	m.stopped = m.stopped || fault == gone
	if m.stopped || fault == refused {
		return errWrite
	}
	m.writes = append(m.writes, name)
	store()
	m.stopped = fault == after
	if m.stopped || fault == unheard {
		return errWrite
	}
	return nil
}

func (m *manager) Save() error {
	return m.write("save", func() {
		m.disk.queue = slices.Clone(m.queue.of(""))
		if !m.disk.own {
			m.disk.quiet = slices.Clone(m.quiet)
		}
	})
}

func (m *manager) DeleteRows(quiet []note) bool {
	return m.write("delete", func() {
		m.disk.quiet = slices.DeleteFunc(slices.Clone(m.disk.quiet), func(n note) bool { return slices.Contains(quiet, n) })
	}) == nil
}

func (m *manager) UpdateRows(quiet []note) bool {
	return m.write("update", func() {
		for i, n := range m.disk.quiet {
			for _, changed := range quiet {
				if n.id == changed.id {
					m.disk.quiet[i] = changed
				}
			}
		}
	}) == nil
}

func (m *manager) SaveReleased(_ context.Context, quiet []note) error {
	return m.write("release", func() {
		m.disk.queue = slices.Clone(m.queue.of(""))
		m.disk.quiet = slices.DeleteFunc(slices.Clone(m.disk.quiet), func(n note) bool { return slices.Contains(quiet, n) })
	})
}

// sender is Waking and Releasing for notes: those due join under their ids, and it counts what it holds of its limits.
type sender struct {
	now             time.Time
	next            time.Time // no slot before
	limit           error
	slots, admitted int
	recorded, told  string
}

var never = time.Unix(1<<40, 0)

func (s *sender) Due(quiet []note) (due, rest []note, next time.Time) {
	for _, n := range quiet {
		switch {
		case !n.due.After(s.now):
			due = append(due, n)
		default:
			rest = append(rest, n)
			if n.due != never && (next.IsZero() || n.due.Before(next)) {
				next = n.due
			}
		}
	}
	return due, rest, next
}
func (s *sender) Message(quiet []note) note {
	return note{id: strings.ReplaceAll(ids(quiet), " ", "+")}
}
func (s *sender) TakeSlot() (time.Time, bool) {
	if !s.next.IsZero() {
		return s.next, false
	}
	s.slots++
	return time.Time{}, true
}
func (s *sender) ReturnSlot() { s.slots-- }
func (s *sender) Admit(n note) (note, error) {
	if s.limit != nil {
		return note{}, s.limit
	}
	s.admitted++
	return n, nil
}
func (s *sender) Withdraw() {
	if s.recorded != "" {
		s.recorded = ""
		return
	}
	s.admitted--
}
func (s *sender) Refused(quiet []note, _ error) (kept, changed []note) {
	for _, n := range quiet {
		if !n.due.After(s.now) {
			n.due = never
			changed = append(changed, n)
		}
		kept = append(kept, n)
	}
	return kept, changed
}
func (s *sender) Record(quiet []note)   { s.recorded = ids(quiet) }
func (s *sender) Released(quiet []note) { s.told = ids(quiet) }

// releaser is a sender's notes released by the owner: one message, under an ID of its own.
type releaser struct{ *sender }

func (r releaser) Message(quiet []note) note { return note{id: "all:" + r.sender.Message(quiet).id} }

var start = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

// layouts runs test with quiet messages saved beside the queue, and in rows of their own.
func layouts(t *testing.T, test func(t *testing.T, d *disk)) {
	for name, own := range map[string]bool{"one save": false, "own rows": true} {
		t.Run(name, func(t *testing.T) {
			test(t, &disk{own: own, queue: []note{{id: "ahead"}}, quiet: []note{{id: "a"}, {id: "b"}, {id: "tomorrow", due: start.Add(24 * time.Hour)}}})
		})
	}
}

func (m *manager) wake(s *sender) Woken {
	return NewReceiver(m, Book[note](m)).Wake(context.Background(), s, s.now)
}
func (m *manager) release(s *sender) ([]note, error) {
	return NewReceiver(m, Book[note](m)).Release(context.Background(), releaser{s})
}

func (d *disk) want(t *testing.T, queue, quiet string) {
	t.Helper()
	if ids(d.queue) != queue || ids(d.quiet) != quiet {
		t.Fatalf("stored queue %q and quiet %q, want %q and %q", ids(d.queue), ids(d.quiet), queue, quiet)
	}
}
