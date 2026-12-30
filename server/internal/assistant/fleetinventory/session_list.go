package fleetinventory

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/cardanswer"
	"github.com/nwverse/persona/server/internal/assistant/fleetstate"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/relaypriority"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

// SessionList owns the manager's per-machine session-list state: the last observed turns, held display rows, read
// receipts and engagement, published state marks, hook facts, upstream streaks, clients and the publish gate. Its
// mutex is the list lock L; cardbook.Book's lock C comes before it (see conversation/cardbook/doc.go).
//
//persona:layer application
type SessionList struct {
	mu sync.Mutex

	previous map[string]Previous

	heldRows map[string]map[string]proto.Session

	seen             map[[2]string]time.Time
	seenLoaded       bool
	seenRev          atomic.Uint64
	engagement       map[[2]string]db.SessionEngagement
	engagementLoaded bool

	clients assistantwire.Clients

	stateMarks fleetstate.Book

	hooked map[[2]string]bool

	upstream map[[2]string]upstreamStreak

	gate *SessionPublishGate
}

// Previous is one machine's immutable last list: its turns by session id and the connection it arrived on.
type Previous struct {
	rows map[string]PriorTurn
	conn time.Time
}

// PriorTurn is the subset of a session row the list rules read; it never carries the whole proto.Session.
type PriorTurn struct {
	nativeLoop, goalTurn, a2aIdle bool
	status                        string
	wokeByTask                    bool
	rev                           int64
	lastText                      string
	updatedAt                     time.Time
	capacityTurn                  models.SessionTurnOutcome

	workingBeforeUnknown, reconnectedBeforeUnknown, lateRecovery bool
	launcher, lastNonPlanMode                                    string
	readOnly                                                     bool
}

// Observation is a list built outside the list lock, consumed once by KeepObserved.
type Observation struct {
	machine string
	before  Previous
	next    Previous
	unsure  []proto.Session
}

// Previous returns the machine's immutable snapshot. A machine never seen returns the zero value (nil rows).
func (l *SessionList) Previous(machine string) Previous {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.previous[machine]
}

// Len is the number of rows in the snapshot.
func (v Previous) Len() int { return len(v.rows) }

// Connection is the node connection the snapshot arrived on; zero when unknown.
func (v Previous) Connection() time.Time { return v.conn }

// Lookup returns the turn for a session.
func (v Previous) Lookup(id string) (PriorTurn, bool) {
	p, ok := v.rows[id]
	return p, ok
}

// WorkingCount counts rows currently working. ok is false only for a machine never observed; an observed empty list
// reports 0, true.
func (v Previous) WorkingCount() (count int, ok bool) {
	if v.rows == nil {
		return 0, false
	}
	for _, p := range v.rows {
		if p.status == proto.StatusWorking {
			count++
		}
	}
	return count, true
}

// WorkingLauncher returns a row's launcher and whether it is working. A missing row returns "", false; a non-working
// row keeps its launcher with working false.
func (v Previous) WorkingLauncher(id string) (launcher string, working bool) {
	p, ok := v.rows[id]
	if !ok {
		return "", false
	}
	return p.launcher, p.status == proto.StatusWorking
}

// Listed reports whether the snapshot has the session at all.
func (v Previous) Listed(id string) bool {
	_, ok := v.rows[id]
	return ok
}

// LastObservation returns the status, revision, last text and update time used by turn-edge rules.
func (p PriorTurn) LastObservation() (status string, rev int64, lastText string, updatedAt time.Time) {
	return p.status, p.rev, p.lastText, p.updatedAt
}

// TurnContext returns the loop, goal-turn, wake and a2a-idle facts.
func (p PriorTurn) TurnContext() (nativeLoop, goalTurn, wokeByTask, a2aIdle bool) {
	return p.nativeLoop, p.goalTurn, p.wokeByTask, p.a2aIdle
}

// Recovery returns the unknown-gap and late-recovery facts.
func (p PriorTurn) Recovery() (workingBeforeUnknown, reconnectedBeforeUnknown, lateRecovery bool) {
	return p.workingBeforeUnknown, p.reconnectedBeforeUnknown, p.lateRecovery
}

// CapacityTurn returns the node capacity outcome recorded for the turn.
func (p PriorTurn) CapacityTurn() models.SessionTurnOutcome { return p.capacityTurn }

// PlanState returns the read-only mark and last non-plan mode for the session, checking the machine and its
// canonical form in that order. It is a short locked read; the card lock C is held by the caller.
func (l *SessionList) PlanState(machine, canonical, id string) (readOnly bool, previousMode string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, m := range []string{machine, canonical} {
		if m == "" {
			continue
		}
		if p, ok := l.previous[m].rows[id]; ok && (p.readOnly || p.lastNonPlanMode != "") {
			return p.readOnly, p.lastNonPlanMode
		}
	}
	return false, ""
}

// Observe builds the next machine snapshot without touching the owner state. It is consumed exactly once by
// KeepObserved. unsure rows are masked there, not here, so the card recheck still sees their observed status.
func Observe(machine string, rows []proto.Session, conn time.Time, unsure []proto.Session, before Previous, reconnected bool) Observation {
	nextRows := make(map[string]PriorTurn, len(rows))
	for i := range rows { // by index: a range value copies every (large) session it passes
		sess := &rows[i]
		id := sess.SessionID
		old := before.rows[id]
		if roundbind.IsStandaloneCompactionRow(sess.Compaction, sess.Status, sess.UpdatedAt) {
			p := old
			p.a2aIdle = false // clear so compaction completion triggers a2aRecipientIdle (#33727)
			nextRows[id] = p
			continue
		}
		lastNonPlan, ro := cardanswer.TrackSessionPlanMode(old.lastNonPlanMode, sess.PermissionMode, sess.ReadOnlyReason)
		p := PriorTurn{
			status:          sess.Status,
			nativeLoop:      sess.Loop != nil,
			goalTurn:        sess.GoalTurn(),
			wokeByTask:      sess.WokeByTask,
			rev:             sess.Rev,
			capacityTurn:    models.SessionTurnOutcomeOf(sess),
			lastText:        sess.LastText,
			updatedAt:       sess.UpdatedAt,
			launcher:        sess.Launcher,
			lastNonPlanMode: lastNonPlan,
			readOnly:        ro,
			a2aIdle:         relaypriority.A2AIdle(*sess),
			lateRecovery: models.TurnErrorTransient(*sess) ||
				models.UpstreamInvalidArgument(*sess) ||
				sess.TurnErrorKind == proto.TurnErrorUsageLimit,
		}
		if sess.Status == proto.StatusUnknown && !fleetstate.TurnEnded(sess) {
			if old.status == proto.StatusWorking || old.workingBeforeUnknown {
				p.workingBeforeUnknown = true
				p.reconnectedBeforeUnknown = reconnected || old.reconnectedBeforeUnknown
			}
		}
		nextRows[id] = p
	}
	return Observation{
		machine: machine,
		before:  before,
		next:    Previous{rows: nextRows, conn: conn},
		unsure:  unsure,
	}
}

// Machine returns the observation's machine.
func (o Observation) Machine() string { return o.machine }

// Statuses returns the previous and observed current status for a session.
func (o Observation) Statuses(id string) (previous, current string) {
	return o.before.rows[id].status, o.next.rows[id].status
}

// KeepObserved masks unsure reconnect rows and atomically swaps the machine snapshot and connection. It is called
// while the card lock C is held so no answer is queued between the card recheck and the list swap.
func (l *SessionList) KeepObserved(o Observation) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for i := range o.unsure {
		id := o.unsure[i].SessionID
		p := o.next.rows[id]
		p.status = proto.StatusUnknown
		p.workingBeforeUnknown = false
		p.reconnectedBeforeUnknown = false
		o.next.rows[id] = p
	}
	if l.previous == nil {
		l.previous = map[string]Previous{}
	}
	l.previous[o.machine] = o.next
	if BGThrottleEnabled() {
		l.gateForLocked().NoteArrival(o.machine)
	}
}

// OnTurn reports whether the session was listed working, or working before an unknown gap.
func (l *SessionList) OnTurn(machine, session string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	p := l.previous[machine].rows[session]
	return p.status == proto.StatusWorking || p.workingBeforeUnknown
}

func (l *SessionList) gateForLocked() *SessionPublishGate {
	if l.gate == nil {
		l.gate = &SessionPublishGate{}
	}
	return l.gate
}

// HeldDigest hashes the machine's held-message display rows.
func (l *SessionList) HeldDigest(machine string) uint64 {
	l.mu.Lock()
	defer l.mu.Unlock()
	return HashHeldRows(l.heldRows[machine])
}

// TryPublish snapshots the list outside the lock and asks the per-instance gate whether to publish now. When
// throttling is disabled it always reports true.
func (l *SessionList) TryPublish(machine string, archiveMark, todosGen uint64, store any, runCtx context.Context, onTrailing func()) bool {
	if !BGThrottleEnabled() {
		return true
	}
	l.mu.Lock()
	prev := l.previous[machine]
	connNano := prev.conn.UnixNano()
	held := len(l.heldRows[machine])
	gate := l.gateForLocked()
	rows := prev.rows
	l.mu.Unlock()
	digest := DigestSessionMap(rows, connNano, archiveMark, todosGen, 0, held, func(d *DigestBuilder, id string, p PriorTurn) {
		d.AddSession(id, p.status, p.launcher, p.lastNonPlanMode, p.lastText, PackBoolFlags(
			p.nativeLoop, p.goalTurn, p.a2aIdle, p.wokeByTask,
			p.workingBeforeUnknown, p.reconnectedBeforeUnknown, p.lateRecovery, p.readOnly,
		))
	})
	return gate.TrySchedule(machine, digest, true, gate.pressure.sample(store), runCtx, onTrailing)
}

// StopPublishing detaches and stops the publish gate, waiting for its in-flight callbacks. It is safe on a zero or
// already stopped list.
func (l *SessionList) StopPublishing() {
	l.mu.Lock()
	gate := l.gate
	l.gate = nil
	l.mu.Unlock()
	if gate != nil {
		gate.Stop()
	}
}

// NoteHook records a Persona hook key.
func (l *SessionList) NoteHook(machine, session string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.hooked == nil {
		l.hooked = map[[2]string]bool{}
	}
	l.hooked[[2]string{machine, session}] = true
}

// HasHooks reports a recorded hook or a row Persona started with its hooks.
func (l *SessionList) HasHooks(machine string, row proto.Session) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.hooked[[2]string{machine, row.SessionID}] || row.StartedByPersona
}

// FillStateMarks fills StateSince for rows under the list lock and clears the matching hook when a mark is pruned.
// The change log is emitted outside the lock; a nil logf disables logging.
func (l *SessionList) FillStateMarks(machine string, rows []proto.Session, now time.Time, mode fleetstate.FillMode, logf func(string, ...any)) {
	l.mu.Lock()
	counts := l.stateMarks.Fill(machine, rows, now, mode, func(key [2]string) { delete(l.hooked, key) })
	logBatch := logf != nil && l.stateMarks.AllowLog(machine, now, counts)
	l.mu.Unlock()
	if logBatch {
		counts.Log(machine, len(rows), logf)
	}
}

// Published returns the mark last published for a session.
func (l *SessionList) Published(machine, session string) (fleetstate.Mark, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.stateMarks.Get(machine, session)
}

// RungStates projects the published state for the requested non-empty rung keys. Missing keys are omitted.
func (l *SessionList) RungStates(keys map[[2]string]struct{}) map[[2]string]string {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make(map[[2]string]string, len(keys))
	for key := range keys {
		if mark, ok := l.stateMarks.Get(key[0], key[1]); ok {
			out[key] = mark.State()
		}
	}
	return out
}

// SeenForRows returns the read times of the given rows on one machine.
func (l *SessionList) SeenForRows(machine string, rows []proto.Session) map[string]time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	out := make(map[string]time.Time, len(rows))
	for _, row := range rows {
		if at, ok := l.seen[[2]string{machine, row.SessionID}]; ok {
			out[row.SessionID] = at
		}
	}
	return out
}
