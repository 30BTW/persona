package logicalhistory

import (
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	todoruntime "github.com/nwverse/persona/server/internal/assistant/todo/runtime"
	"github.com/nwverse/persona/server/internal/proto"
)

type sessionListEvent struct {
	machine    string
	list       []proto.Session
	byID       map[string]int
	conn       time.Time
	generation *byte
	at         time.Time
	revision   uint64
	known      bool
	listed     bool
	complete   bool
}

// A projection keeps its callbacks local until all affected roots have been updated.
// The collector is only valid during the synchronous call to SetSessionsFromNode.
type Projection struct {
	at       time.Time
	revision uint64
	full     bool
	after    func(func())
	current  func() bool
}

// Current checks the connection again after potentially slow reads.
func (p Projection) Current() bool { return p.current == nil || p.current() }

func FullProjection() Projection { return Projection{full: true} }

// Begin selects the event clock and callback destination. Direct callers
// outside the queue still schedule callbacks through the ordinary FIFO.
func (p Projection) Begin(enqueue func(func())) (time.Time, func(func()), bool) {
	if p.after == nil {
		return time.Now(), enqueue, false
	}
	return p.at, p.after, true
}

type orderedTask struct {
	run     func()
	list    *sessionListEvent
	refresh bool
}

// The same lock orders every admission and the empty-to-running transition.
// No producer waits for a channel slot. Only the worker removes tasks.
type eventQueue struct {
	mu      sync.Mutex
	running bool
	pending []orderedTask
}

func (s *Component) InOrder(fn func()) {
	s.events.put(orderedTask{run: fn})
}

func (q *eventQueue) put(task orderedTask) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if n := len(q.pending); n > 0 && task.list != nil {
		tail := &q.pending[n-1]
		if tail.list != nil && sameTurn(tail.list, task.list) {
			// The first observation owns the edge, its revision and arrival time.
			// Only the following refresh can be replaced by another refresh.
			task.refresh = true
			if tail.refresh {
				*tail = task
				return
			}
		}
	}
	q.pending = append(q.pending, task)
	if !q.running {
		q.running = true
		go q.drain()
	}
}

func (q *eventQueue) drain() {
	for {
		q.mu.Lock()
		if len(q.pending) == 0 {
			q.running = false
			q.pending = nil
			q.mu.Unlock()
			return
		}
		task := q.pending[0]
		q.pending[0] = orderedTask{}
		q.pending = q.pending[1:]
		q.mu.Unlock()
		task.run()
	}
}

// Compare the inputs to turn classification. Text, display metadata and revision
// can advance within one turn. A missing or reordered row is a barrier.
func sameTurn(a, b *sessionListEvent) bool {
	if a.machine != b.machine || a.generation != b.generation || !a.conn.Equal(b.conn) ||
		a.known != b.known || a.listed != b.listed || a.complete != b.complete || len(a.list) != len(b.list) {
		return false
	}
	for i := range a.list {
		x, y := &a.list[i], &b.list[i]
		if x.SessionID != y.SessionID || x.MachineID != y.MachineID || x.Status != y.Status ||
			x.State != y.State || x.Assistant != y.Assistant || x.Starting != y.Starting ||
			x.Archived != y.Archived || x.IsDeleted() != y.IsDeleted() || x.WokeByTask != y.WokeByTask ||
			todoruntime.BackgroundRunning(*x) != todoruntime.BackgroundRunning(*y) ||
			x.BackgroundWorking != y.BackgroundWorking || x.BackgroundWaiting != y.BackgroundWaiting ||
			x.AwaitsReply != y.AwaitsReply || x.TurnError != y.TurnError || x.TurnErrorKind != y.TurnErrorKind ||
			x.TurnErrorResumes != y.TurnErrorResumes || x.TurnErrorAfterWork != y.TurnErrorAfterWork ||
			x.GoalTurn() != y.GoalTurn() || (x.Loop == nil) != (y.Loop == nil) ||
			len(x.Queued) != len(y.Queued) || x.QueuedRelayed != y.QueuedRelayed ||
			x.PendingInteractions != y.PendingInteractions || !x.StateSince.Equal(y.StateSince) ||
			roundbind.IsStandaloneCompactionRow(x.Compaction, x.Status, x.UpdatedAt) != roundbind.IsStandaloneCompactionRow(y.Compaction, y.Status, y.UpdatedAt) ||
			taskapp.ProvenStoppedRow(*x) != taskapp.ProvenStoppedRow(*y) {
			return false
		}
	}
	return true
}

// currentConnection reports the connection identity and whether this connection has supplied a list.
func currentConnection(devs ports.Devices, machine string) (time.Time, *byte, bool, bool) {
	if devs == nil {
		return time.Time{}, nil, false, false
	}
	conn := devs.ConnectedAt(machine)
	generation := (*byte)(nil)
	listed := true
	if shown, ok := devs.Shown(machine); ok {
		generation = shown.Generation
		listed = shown.Listed
	}
	return conn, generation, listed, true
}

func sameConnection(event sessionListEvent, devs ports.Devices, machine string) bool {
	conn, generation, _, _ := currentConnection(devs, machine)
	return event.conn.Equal(conn) && event.generation == generation
}
