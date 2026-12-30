// Package sessionexec owns execution across logical manager connections.
// A directory lives as long as its resident process. Operations reserve a
// place in a session's input order, never a mutex across adapter calls.
//
//persona:layer application
package sessionexec

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/keyqueue"
)

// Directory separates input, startup and recovery. A start may need to
// supply its own first prompt before queued user input can run.
type Directory struct {
	connection  ConnectionRef[context.Context]
	routes      Routes
	input       Input
	writes      keyqueue.Queue
	recovery    keyqueue.Queue
	held        keyqueue.Queue
	compactHeld keyqueue.Queue
	heldAgain   Again
	keptAt      atomic.Uint64
	deliveries  Deliveries
	order       keyqueue.Queue
	output      Output
}

// NewDirectory builds a resident execution directory. A resident process
// constructs one and shares it across every logical connection; the zero value
// is still usable for a standalone Node's own directory.
func NewDirectory() *Directory { return &Directory{} }

func (d *Directory) Connect(ctx context.Context) *Binding[context.Context] {
	return d.connection.Bind(ctx)
}

// Generation is the current connection replacement generation (zero before
// any connection binds).
func (d *Directory) Generation() uint64        { return d.connection.Snapshot().Generation() }
func (d *Directory) Routes() *Routes           { return &d.routes }
func (d *Directory) Input() *Input             { return &d.input }
func (d *Directory) Writes() *keyqueue.Queue   { return &d.writes }
func (d *Directory) Recovery() *keyqueue.Queue { return &d.recovery }

// Held sends the messages a rewind took back, one at a time.
func (d *Directory) Held() *keyqueue.Queue { return &d.held }

// CompactHeld serializes per-session held post-turn compaction sends in FIFO order.
func (d *Directory) CompactHeld() *keyqueue.Queue { return &d.compactHeld }

// HeldAgain tries the ones again that did not go in.
func (d *Directory) HeldAgain() *Again { return &d.heldAgain }

// NoteKeepsRewinds takes the manager's word on this connection that it stores what a rewind leaves (state.load, keeps_rewinds). It
// says whether that is news: each connection starts without the word, and a manager from before it never gives it.
func (d *Directory) NoteKeepsRewinds(keeps bool) (changed bool) {
	was := d.LosesRewinds()
	if keeps {
		d.keptAt.Store(d.Generation())
	}
	return was != d.LosesRewinds()
}

// LosesRewinds says that a held message or a cut may not outlive this process: the manager has not said that it stores them. A
// node that never had a connection has nobody to ask.
func (d *Directory) LosesRewinds() bool { return d.keptAt.Load() != d.Generation() }

func (d *Directory) Deliveries() *Deliveries { return &d.deliveries }
func (d *Directory) Output() *Output         { return &d.output }

// Begin records arrival before a potentially slow startup. Check the lease
// after waiting and before allowing any input to reach the adapter.
func (d *Directory) Begin(ctx context.Context, id string, a Admission, ready func() error) (func(), error) {
	finish := d.input.Arrive(id)
	leave, err := d.order.Enter(ctx, id)
	if err != nil {
		finish()
		return nil, err
	}
	defer leave()
	if ready != nil {
		if err := ready(); err != nil {
			finish()
			return nil, err
		}
	}
	release, err := d.writes.Enter(ctx, id)
	if err != nil {
		finish()
		return nil, err
	}
	if err := a.Check(); err != nil {
		release()
		finish()
		return nil, err
	}
	return func() { release(); finish() }, nil
}

// TakeIdle takes id's write lock for work that gives way to input: it refuses while an input is pending, waits for
// the lock (a reader may hold it for a moment), and refuses again if an input arrived meanwhile and now waits behind it.
func (d *Directory) TakeIdle(id string) (func(), bool) {
	if !d.input.Idle(id, 0) {
		return nil, false
	}
	release := d.writes.Take(id)
	if !d.input.Idle(id, 0) {
		release()
		return nil, false
	}
	return release, true
}

// Waiting identifies the last queued request, including one waiting for startup.
func (d *Directory) Waiting(id string) <-chan struct{} { return d.order.Tail(id) }

type Input struct {
	clock     func() time.Time
	mu        sync.Mutex
	activity  map[string]activity
	last      map[string]typedText
	nextWatch uint64
	watchers  map[string]map[uint64]func()
}

func (t *Input) UseClock(clock func() time.Time) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.clock = clock
}

func (t *Input) now() time.Time {
	if t.clock != nil {
		return t.clock()
	}
	return time.Now()
}

type activity struct {
	last    time.Time
	pending int
}

// WatchArrival registers cancel to fire immediately when new input arrives for id (or right away if input is already
// pending). The returned cleanup unregisters the watcher.
func (t *Input) WatchArrival(id string, cancel func()) func() {
	if t == nil || id == "" || cancel == nil {
		return func() {}
	}
	t.mu.Lock()
	if t.activity[id].pending > 0 {
		t.mu.Unlock()
		cancel()
		return func() {}
	}
	if t.watchers == nil {
		t.watchers = map[string]map[uint64]func(){}
	}
	t.nextWatch++
	tok := t.nextWatch
	if t.watchers[id] == nil {
		t.watchers[id] = map[uint64]func(){}
	}
	t.watchers[id][tok] = cancel
	t.mu.Unlock()
	return func() {
		t.mu.Lock()
		if m := t.watchers[id]; m != nil {
			delete(m, tok)
			if len(m) == 0 {
				delete(t.watchers, id)
			}
		}
		t.mu.Unlock()
	}
}

func (t *Input) Arrive(id string) func() {
	t.change(id, 1)
	return func() { t.change(id, -1) }
}

func (t *Input) change(id string, delta int) {
	var cancels []func()
	t.mu.Lock()
	if t.activity == nil {
		t.activity = map[string]activity{}
	}
	v := t.activity[id]
	v.last, v.pending = t.now(), v.pending+delta
	t.activity[id] = v
	if delta > 0 {
		for _, fn := range t.watchers[id] {
			cancels = append(cancels, fn)
		}
	}
	t.mu.Unlock()
	for _, fn := range cancels {
		fn()
	}
}

func (t *Input) Idle(id string, idle time.Duration) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	v := t.activity[id]
	return v.pending == 0 && t.now().Sub(v.last) >= idle
}

type typedText struct {
	text string
	at   time.Time
}

func (t *Input) Typed(pane, text string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.last == nil {
		t.last = map[string]typedText{}
	}
	t.last[pane] = typedText{text, time.Now()}
}

func (t *Input) Recent(pane string) (string, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	v, ok := t.last[pane]
	return v.text, ok && time.Since(v.at) <= 5*time.Second
}

func (t *Input) Pending(id string) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.activity[id].pending
}

// CommitIdle makes a local transition atomic with input arrival. The caller
// already owns the state being changed. commit must not wait or perform I/O.
func (t *Input) CommitIdle(id string, commit func() bool) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.activity[id].pending == 0 && commit()
}
