// Package runtimebind owns the temporary read-only restriction around a start: the sessions a runtime may have made
// for a read-only start that has not been answered yet, and those a failed one may have left behind. A session caught
// here takes no writable start, message or mode until the start is settled in its favour.
//
// The lasting restriction of a session is its record's (sessionexec/record); nothing here clears that one.
//
//persona:layer library
package runtimebind

import "github.com/nwverse/persona/server/internal/proto"

// Windows is every read-only start under way and what the failed ones left. Its holder serializes the calls with the
// session lists and owners they are about: a check and the acceptance it allows are one step under that lock.
//
// A connection is named by its serial, which starts at 1 and is never used twice, so a runtime that connects again
// under the same name inherits neither a window nor the right to clear one.
type Windows struct {
	split func(id string) (parent, child string, ok bool)
	seq   uint64
	open  map[uint64]*window
	marks map[string]mark
}

// window is one read-only start that has not been settled.
type window struct {
	conn      int
	predicted map[string]bool // the sessions it asked for or continues
	owned     map[string]bool // those a runtime already ran when it began
	caught    map[string]bool // those its connection listed for the first time since
}

// mark is what is remembered of a session that a window caught, or that a failed start left behind.
type mark struct {
	blocked bool // a start failed: it stays restricted
	failed  bool // that start named it, so no plain start may take it back
	seq     uint64
	conn    int // the connection that listed it first, 0 once that one left
}

// Start is one start as it began: read-only with a window of its own, or plain. The zero Start is a plain one that
// expects no particular session.
type Start struct {
	conn     int
	window   uint64
	seq      uint64
	expected string
	owned    map[string]bool
}

// Clearance lets the plain start that earned it take back one session (CheckPlain). The zero Clearance clears nothing.
type Clearance struct{ id string }

// New makes an empty Windows. split tells the parent of a subagent's session id.
func New(split func(id string) (parent, child string, ok bool)) *Windows {
	return &Windows{split: split, open: map[uint64]*window{}, marks: map[string]mark{}}
}

// BeginReadonly opens the window of a read-only start on conn. owned are the sessions a runtime runs already, which
// the Start keeps; predicted are those the start asks for or continues. Every Start it returns is settled by Finish.
func (w *Windows) BeginReadonly(conn int, owned map[string]bool, predicted ...string) Start {
	w.seq++
	win := &window{conn: conn, predicted: map[string]bool{}, owned: owned, caught: map[string]bool{}}
	for _, id := range predicted {
		if id != "" {
			win.predicted[id] = true
		}
	}
	w.open[w.seq] = win
	return Start{conn: conn, window: w.seq, seq: w.seq, owned: owned}
}

// BeginPlain notes when a plain start on conn began. expected is the session id it was given, "" when the runtime
// chooses one: only an expected id can be taken back from a window that caught it later.
func (w *Windows) BeginPlain(conn int, expected string) Start {
	return Start{conn: conn, seq: w.seq, expected: expected}
}

// Readonly reports whether the start is a read-only one.
func (s Start) Readonly() bool { return s.window != 0 }

// AlreadyOwned reports whether a runtime ran session id before this read-only start began.
func (s Start) AlreadyOwned(id string) bool { return s.owned[id] }

// Observe takes conn's new session list, which replaces before: each session it lists for the first time may be the
// one an open window of conn is waiting for.
func (w *Windows) Observe(conn int, before, after []proto.Session) {
	var mine []*window
	for _, win := range w.open {
		if win.conn == conn {
			mine = append(mine, win)
		}
	}
	if len(mine) == 0 {
		return
	}
	listed := make(map[string]bool, len(before))
	for i := range before {
		listed[before[i].SessionID] = true
	}
	for i := range after {
		id := after[i].SessionID
		if id == "" || listed[id] {
			continue
		}
		first, caught := !w.caught(id), false
		for _, win := range mine {
			if win.owned[id] && !win.predicted[id] {
				continue
			}
			win.caught[id], caught = true, true
		}
		if !caught || !first {
			continue
		}
		m := w.marks[id]
		if m.conn == 0 {
			m.conn = conn
		}
		w.marks[id] = w.ordered(m)
	}
}

// ordered gives m its place in the order of starts, once.
func (w *Windows) ordered(m mark) mark {
	if m.seq == 0 {
		w.seq++
		m.seq = w.seq
	}
	return m
}

func (w *Windows) caught(id string) bool {
	for _, win := range w.open {
		if win.caught[id] {
			return true
		}
	}
	return false
}

func (w *Windows) predicted(id string) bool {
	for _, win := range w.open {
		if win.predicted[id] {
			return true
		}
	}
	return false
}

func (w *Windows) restricted(id string) bool {
	return id != "" && (w.marks[id].blocked || w.predicted(id) || w.caught(id))
}

// Pending reports whether any of ids, or the session one of them is a subagent of, is restricted for now.
func (w *Windows) Pending(ids ...string) bool {
	for _, id := range ids {
		if w.restricted(id) {
			return true
		}
		if parent, _, ok := w.split(id); ok && w.restricted(parent) {
			return true
		}
	}
	return false
}

// Refuses reports whether read-only start s may not take session id as its own: one that a failed start left, that
// another start asked for or caught first, or whose parents are restricted.
func (w *Windows) Refuses(s Start, id string, parents ...string) bool {
	if id == "" || w.marks[id].blocked {
		return true
	}
	if parent, _, ok := w.split(id); ok && w.restricted(parent) {
		return true
	}
	for _, parent := range parents {
		if parent != id && w.restricted(parent) {
			return true
		}
	}
	own := w.open[s.window]
	for n, win := range w.open {
		if n == s.window {
			continue
		}
		if win.predicted[id] || win.caught[id] && (win.conn != s.conn || own == nil || !own.caught[id]) {
			return true
		}
	}
	return false
}

// CheckPlain reports whether plain start s may take session id. bound says that the session's record restricts it.
// One that a window caught by mistake is given back only to the start that expected this very id, was under way
// before, and runs on the connection that listed it; the Clearance does that once the session is accepted (Clear).
func (w *Windows) CheckPlain(s Start, id string, bound bool) (Clearance, bool) {
	if id == "" || !bound && !w.restricted(id) {
		return Clearance{}, true
	}
	m := w.marks[id]
	if bound || m.failed || w.predicted(id) || s.expected != id || m.conn != s.conn || m.seq <= s.seq {
		return Clearance{}, false
	}
	return Clearance{id: id}, true
}

// Clear gives the session back that c was granted for.
func (w *Windows) Clear(c Clearance) {
	delete(w.marks, c.id)
	for _, win := range w.open {
		delete(win.caught, c.id)
	}
}

// Finish settles read-only start s once. Accepted, its session (the first of ids that is not empty) is released and so
// is what its window caught, unless another start still holds it. Refused, everything it named or caught, and every
// one of ids, stays restricted, also after its connection is gone.
func (w *Windows) Finish(s Start, accepted bool, ids ...string) {
	win := w.open[s.window]
	if win == nil {
		return
	}
	delete(w.open, s.window)
	if !accepted {
		for id := range win.predicted {
			w.fail(id)
		}
		for _, id := range ids {
			w.fail(id)
		}
		for id := range win.caught {
			m := w.ordered(w.marks[id])
			m.blocked = true
			w.marks[id] = m
		}
		return
	}
	for _, id := range ids {
		if id == "" {
			continue
		}
		for _, other := range w.open {
			if other.conn == s.conn {
				delete(other.caught, id)
			}
		}
		w.forget(id)
		break
	}
	for id := range win.caught {
		w.forget(id)
	}
}

func (w *Windows) fail(id string) {
	if id == "" {
		return
	}
	m := w.marks[id]
	m.blocked, m.failed = true, true
	w.marks[id] = m
}

// forget drops what is remembered of a session that nothing restricts.
func (w *Windows) forget(id string) {
	if !w.marks[id].blocked && !w.caught(id) {
		delete(w.marks, id)
	}
}

// Left notes that conn is gone: it can take back no session, and what it left restricted stays so.
func (w *Windows) Left(conn int) {
	for id, m := range w.marks {
		if m.conn == conn {
			m.conn = 0
			w.marks[id] = m
		}
	}
}
