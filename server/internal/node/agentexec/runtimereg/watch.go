package runtimereg

import (
	"context"
	"sync"

	"github.com/nwverse/persona/server/internal/proto"
)

// Watches is one hub connection's book of the runtime sessions it watches. It keeps three things apart: what the hub
// wants to see, which session.watch request of each runtime connection counts, and the live status the hub was shown.
// A runtime connection that comes or goes changes only what was asked of it. Another hub connection gets a book of
// its own, so whatever still runs for the last one finds its book ended and changes nothing.
//
// The zero Watches is an open, empty book; a nil one is an ended book. Its lock is a leaf: nothing outside this
// package is called under it. Whether a runtime connection may speak for a session is the registry's to say, before it writes here.
type Watches struct {
	mu    sync.Mutex
	ended bool
	token uint64 // the last attempt's; never reused, so a late error cannot pass for a newer attempt's
	wants map[string]watchWant
	asked map[int]map[string]uint64 // runtime connection serial -> session id -> the attempt that counts
	live  map[string]shownLive
}

// watchWant is the hub's side of a watched session: the last seq it was sent, the history that seq belongs to, and
// the hub connection the watch lasts for (nil when the caller had none).
type watchWant struct {
	seq     int
	history string
	parent  context.Context
}

type shownLive struct {
	serial int // the runtime connection that said it
	status proto.SessionLive
}

// Attempt is one session.watch request to a runtime connection. It counts until a newer one for the same session and
// connection, an unwatch, or the end of its book. The zero Attempt never counts.
type Attempt struct {
	book   *Watches
	serial int
	id     string
	since  int
	token  uint64
}

// open locks w and reports true, or reports false, unlocked, when w has ended.
func (w *Watches) open() bool {
	if w == nil {
		return false
	}
	w.mu.Lock()
	if w.ended {
		w.mu.Unlock()
		return false
	}
	return true
}

// End closes the book: its hub connection is gone. Runtimes are not asked to stop: an unwatch could reach one after
// the next hub connection has watched the session again, and what they push meanwhile is harmless (the hub drops items
// nobody subscribed to).
func (w *Watches) End() {
	if !w.open() {
		return
	}
	defer w.mu.Unlock()
	w.ended, w.wants, w.asked, w.live = true, nil, nil, nil
}

// Watch records that the hub watches id from since on, for as long as parent lasts, and that runtime connection
// serial is asked for it now. ok is false when the book has ended: nothing is to be asked then.
func (w *Watches) Watch(serial int, id string, since int, history string, parent context.Context) (a Attempt, ok bool) {
	if !w.open() {
		return Attempt{}, false
	}
	defer w.mu.Unlock()
	want, had := w.wants[id]
	if !had || since > want.seq || history != "" && history != want.history {
		want.seq = since
	}
	if history != "" {
		want.history = history
	}
	want.parent = parent
	if w.wants == nil {
		w.wants = map[string]watchWant{}
	}
	w.wants[id] = want
	return w.ask(serial, id, since), true
}

// Unwatch forgets a session the hub no longer watches, on every runtime connection. It reports false when the book
// has ended: the session may be another hub connection's by now, so no runtime is to be told.
func (w *Watches) Unwatch(id string) bool {
	if !w.open() {
		return false
	}
	defer w.mu.Unlock()
	delete(w.wants, id)
	for _, sessions := range w.asked {
		delete(sessions, id)
	}
	return true
}

// Listed is the request due when runtime connection serial lists id: one from where the hub is, unless the hub does
// not watch id or this connection was asked already. It does not need the watch's parent: the hub's own connection
// may be ending, but as long as its book is open the session is still watched.
func (w *Watches) Listed(serial int, id string) (a Attempt, ok bool) {
	if !w.open() {
		return Attempt{}, false
	}
	defer w.mu.Unlock()
	want, wanted := w.wants[id]
	if _, already := w.asked[serial][id]; !wanted || already {
		return Attempt{}, false
	}
	return w.ask(serial, id, want.seq), true
}

// Moved is the request due when the content of id moved to or from a transcript and Listed asked for nothing: the
// runtime is told again what to push, from its end on. A watch whose hub connection has gone is not renewed, and what
// was asked for it before still counts.
func (w *Watches) Moved(serial int, id string) (a Attempt, ok bool) {
	if parent, _ := w.Watched(id); parent == nil || !w.open() {
		return Attempt{}, false
	}
	defer w.mu.Unlock()
	if _, wanted := w.wants[id]; !wanted {
		return Attempt{}, false
	}
	return w.ask(serial, id, 0), true
}

func (w *Watches) ask(serial int, id string, since int) Attempt {
	w.token++
	if w.asked == nil {
		w.asked = map[int]map[string]uint64{}
	}
	if w.asked[serial] == nil {
		w.asked[serial] = map[string]uint64{}
	}
	w.asked[serial][id] = w.token
	return Attempt{book: w, serial: serial, id: id, since: since, token: w.token}
}

// Request is what to ask the runtime for: the seq to go on from and the history the hub's cursor belongs to now. ok
// is false when the attempt no longer counts, and nothing is to be sent.
func (a Attempt) Request() (since int, history string, ok bool) {
	if !a.book.open() {
		return 0, "", false
	}
	defer a.book.mu.Unlock()
	return a.since, a.book.wants[a.id].history, a.counts()
}

// Failed releases an attempt the runtime was not asked for or refused, so the next list asks again. It says nothing
// about a newer attempt. A success needs no word: an attempt counts from the start, so lists do not repeat it.
func (a Attempt) Failed() {
	if !a.book.open() {
		return
	}
	defer a.book.mu.Unlock()
	if a.counts() {
		delete(a.book.asked[a.serial], a.id)
	}
}

func (a Attempt) counts() bool { return a.token != 0 && a.book.asked[a.serial][a.id] == a.token }

// Left forgets what was asked of a runtime connection that is gone. What the hub watches stays, for the next one.
func (w *Watches) Left(serial int) {
	if !w.open() {
		return
	}
	defer w.mu.Unlock()
	delete(w.asked, serial)
}

// Watched says whether the hub watches id. parent is the hub connection the watch lasts for, nil once that is gone.
func (w *Watches) Watched(id string) (parent context.Context, ok bool) {
	if !w.open() {
		return nil, false
	}
	want, ok := w.wants[id]
	w.mu.Unlock()
	if want.parent != nil && want.parent.Err() != nil {
		return nil, ok
	}
	return want.parent, ok
}

// On says whether the hub watches id and runtime connection serial was asked for it.
func (w *Watches) On(serial int, id string) bool {
	if !w.open() {
		return false
	}
	defer w.mu.Unlock()
	_, wanted := w.wants[id]
	_, asked := w.asked[serial][id]
	return wanted && asked
}

// Cursor is the last seq pushed for a watched session (0: not watched, or nothing yet).
func (w *Watches) Cursor(id string) int {
	if !w.open() {
		return 0
	}
	defer w.mu.Unlock()
	return w.wants[id].seq
}

// Advance follows a push of id up to seq. A push from the start (reset) or of another history moves the cursor there
// even when that is back; any other only forward.
func (w *Watches) Advance(id string, seq int, history string, reset bool) {
	if !w.open() {
		return
	}
	defer w.mu.Unlock()
	want, ok := w.wants[id]
	if !ok {
		return
	}
	if reset || history != "" && history != want.history || seq > want.seq {
		want.seq = seq
	}
	if history != "" {
		want.history = history
	}
	w.wants[id] = want
}

// ShowLive records the live status runtime connection serial gives a session it was asked to watch, and says whether
// the hub is to be told: not when it was shown the same already, whenever that was read.
func (w *Watches) ShowLive(serial int, id string, status proto.SessionLive) bool {
	if !w.open() {
		return false
	}
	defer w.mu.Unlock()
	_, wanted := w.wants[id]
	if _, asked := w.asked[serial][id]; !wanted || !asked {
		return false
	}
	if shown, ok := w.live[id]; ok && shown.serial == serial && sameStatus(shown.status, status) {
		return false
	}
	if w.live == nil {
		w.live = map[string]shownLive{}
	}
	w.live[id] = shownLive{serial: serial, status: status}
	return true
}

// sameStatus compares two statuses without when they were read.
func sameStatus(a, b proto.SessionLive) bool {
	a.At, b.At = "", ""
	return a == b
}

// EndLive forgets the status the hub was shown for id and says whether there was one, so that it is told once.
func (w *Watches) EndLive(id string) bool {
	if !w.open() {
		return false
	}
	defer w.mu.Unlock()
	_, ok := w.live[id]
	delete(w.live, id)
	return ok
}

// EndLiveFrom is EndLive for a status that came from runtime connection serial; another's stays.
func (w *Watches) EndLiveFrom(serial int, id string) bool {
	if !w.open() {
		return false
	}
	defer w.mu.Unlock()
	shown, ok := w.live[id]
	if !ok || shown.serial != serial {
		return false
	}
	delete(w.live, id)
	return true
}

// LiveFrom is the runtime connection behind each status the hub is shown, by session id.
func (w *Watches) LiveFrom() map[string]int {
	if !w.open() {
		return nil
	}
	defer w.mu.Unlock()
	if len(w.live) == 0 {
		return nil
	}
	from := make(map[string]int, len(w.live))
	for id, shown := range w.live {
		from[id] = shown.serial
	}
	return from
}
