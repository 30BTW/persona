package assistant

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"time"

	taskprojection "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/proto"
)

// The stuck watch is the hub's backstop for a supervised task nobody moves: one whose Agent did not start (after the
// automatic retries, start_auto_retry.go, or at once for a definite failure), that was handed out and never got an
// Agent, whose Agents all stopped, or whose Agent is open but showed no progress for stuckAfter. The watch wakes the
// task's own supervisor with a stuck signal; when that supervisor does nothing with the task within
// stuckEscalateAfter (no review, retry, cancel, park, move or message to its Agent), the main conversation is woken
// with stuck_escalated. Before, a failed start was told once and then only listed in the main conversation's snapshot
// ("only you can retry"), so a missed message left the task waiting for hours.
//
// Each stretch is told once (its key: what it is and since when), the escalation once per stretch, and both are kept
// in a durable ledger (stuckWatchKey) so a restart neither repeats nor forgets them. Waits that are someone's on
// purpose are left to their own mechanisms: a park whose time has not come, a decision with the owner (needs_user), the
// owner's check (user_check), a finished stretch waiting for review, an Agent waiting for an answer, a start that is
// queued or on its way.

const stuckWatchKey = "assistant.stuck_watch"

var (
	// stuckAfter is how long an open task may go with no Agent progress before its supervisor is woken.
	stuckAfter = 60 * time.Minute
	// stuckEscalateAfter is how long the woken supervisor has to act before the main conversation is woken.
	stuckEscalateAfter = 30 * time.Minute
	// stuckFailedLookback: a failed start older than this is left to the to-do list (no wake after a long outage of
	// the watch itself, or on its first run, for starts nobody wanted any more).
	stuckFailedLookback = 24 * time.Hour
	// stuckWakesPerPass bounds new wakes in one pass, so a first run over many old tasks does not flood anyone.
	stuckWakesPerPass = 5
)

// The causes a stuck stretch has.
const (
	stuckFailed     = "failed"      // its Agent did not start
	stuckNotStarted = "not_started" // handed out, and no Agent ever came
	stuckStopped    = "stopped"     // its Agents stopped (or were closed), with nothing to wake them
	stuckNoProgress = "no_progress" // its Agent is open but nothing moved
	stuckOverdue    = "overdue"     // open past its deadline (plan_due.go)
)

// stuckIncident is one stuck stretch of one to-do: what was told, to whom and when.
type stuckIncident struct {
	Key         string    `json:"key"`
	Cause       string    `json:"cause"`
	Supervisor  string    `json:"supervisor,omitempty"`
	Detail      string    `json:"detail,omitempty"`
	WokeAt      time.Time `json:"woke_at"`
	EscalatedAt time.Time `json:"escalated_at,omitzero"`
	HandledAt   time.Time `json:"handled_at,omitzero"`
}

// stuckLedger is the durable document of the stuck watch: incidents and automatic start retries, by to-do.
type stuckLedger struct {
	Incidents map[string]*stuckIncident    `json:"incidents,omitempty"`
	Retries   map[string]*startAutoRetries `json:"retries,omitempty"`
}

type stuckBook struct {
	mu     sync.Mutex
	loaded bool
	doc    stuckLedger
}

// loadStuckLocked reads the ledger once (b.mu held). A failed read is tried again on the next use.
func (s *Service) loadStuckLocked(ctx context.Context) bool {
	b := &s.stuck
	if b.loaded {
		return true
	}
	if st := s.store(); st != nil {
		var doc stuckLedger
		if _, err := st.Setting(ctx, stuckWatchKey, &doc); err != nil {
			s.logf("stuck watch: read ledger: %v", err)
			return false
		}
		b.doc = doc
	}
	b.loaded = true
	return true
}

// updateStuckLedger changes the ledger under its lock and saves it when change says it changed.
func (s *Service) updateStuckLedger(ctx context.Context, change func(*stuckLedger) bool) {
	b := &s.stuck
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.loadStuckLocked(ctx) || !change(&b.doc) {
		return
	}
	if st := s.store(); st != nil {
		if err := st.PutSetting(ctx, stuckWatchKey, b.doc); err != nil {
			s.logf("stuck watch: save ledger: %v", err)
		}
	}
}

// readStuckLedger reads the ledger under its lock.
func (s *Service) readStuckLedger(ctx context.Context, read func(*stuckLedger)) {
	b := &s.stuck
	b.mu.Lock()
	defer b.mu.Unlock()
	if s.loadStuckLocked(ctx) {
		read(&b.doc)
	}
}

// stuckCase is what the watch found stuck about one to-do now.
type stuckCase struct {
	cause   string
	since   time.Time
	key     string
	minutes int
}

// stuckHandledAt is the latest time its supervisor did something with the task: a review of any verdict (rework,
// park, cancel, accept, needs_user…) or a message to its Agent.
func stuckHandledAt(v *Supervision) time.Time {
	var at time.Time
	if v == nil {
		return at
	}
	if r := triageLatestReview(v); r != nil && r.At.After(at) {
		at = r.At
	}
	if v.FollowedUpAt != nil && v.FollowedUpAt.After(at) {
		at = *v.FollowedUpAt
	}
	return at
}

func stuckLater(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}
	return a
}

// stuckOf says whether supervised to-do t is stuck now, and how. agents are its listed sessions (taskAgentsIn),
// starting means a start of its Agent is queued or on its way. progressAt is the latest dispatch or real Agent
// progress. The watch calls this for open to-dos with a dispatch or an Agent, and for failed starts.
func stuckOf(t Todo, agents []proto.Session, starting bool, progressAt, now time.Time) (stuckCase, bool) {
	v := t.Supervision
	if v == nil || t.Cancelled() {
		return stuckCase{}, false
	}
	handled := stuckHandledAt(v)
	if t.failedStart() {
		failed := *t.DoneAt
		if now.Sub(failed) > stuckFailedLookback {
			return stuckCase{}, false
		}
		if st := v.state(t); st == reviewAccepted || st == reviewCancelled {
			return stuckCase{}, false
		}
		// A handled failure is history. A later failed attempt has its own failure time.
		if handled.After(failed) {
			return stuckCase{}, false
		}
		since := failed
		return stuckCase{cause: stuckFailed, since: since, minutes: int(now.Sub(failed).Minutes()),
			key: stuckFailed + "@" + failed.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano) + "@" +
				since.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)}, true
	}
	if t.DoneAt != nil {
		return stuckCase{}, false
	}
	clock := stuckLater(stuckLater(t.CreatedAt, handled), progressAt)
	if t.ReopenedAt != nil {
		clock = stuckLater(clock, *t.ReopenedAt)
	}
	switch v.state(t) {
	case "", reviewRework:
	case reviewParked:
		p := v.parked()
		if p == nil || p.Until.IsZero() || p.Until.After(now) {
			return stuckCase{}, false // waits on purpose until its time (a legacy park with no time: parked_due's)
		}
		// Its time came: parked_due wakes its supervisor then, and the watch is the backstop an hour after.
		clock = stuckLater(clock, p.Until.Add(stuckAfter))
	default:
		return stuckCase{}, false // with the owner, the owner's check, waiting for review, or closing: their own rules
	}
	if v.Waits != nil || starting {
		return stuckCase{}, false
	}
	if v.Progress != nil {
		clock = stuckLater(clock, v.Progress.At)
	}
	active := activeTodoAgents(t)
	for _, a := range active {
		clock = stuckLater(clock, a.LinkedAt)
	}
	working := false
	for _, c := range agents {
		if c.State == proto.StateNeedsYou || c.PendingInteractions > 0 || taskprojection.AliveBackgroundWork(c, now) {
			return stuckCase{}, false // waits for an answer (needs_you), or has live background work
		}
		clock = stuckLater(clock, taskprojection.LastSessionProgress(c))
		working = working || c.State == proto.StateWorking
	}
	if now.Sub(clock) < stuckAfter {
		return stuckCase{}, false
	}
	cause := stuckNoProgress
	switch {
	case len(t.Agents) == 0:
		cause = stuckNotStarted
	case !working:
		cause = stuckStopped
	}
	return stuckCase{cause: cause, since: clock, minutes: int(now.Sub(clock).Minutes()),
		key: cause + "@" + clock.UTC().Truncate(time.Microsecond).Format(time.RFC3339Nano)}, true
}

// stuckDetail is the wake's words for c on t (a supervisor prompt's data, in English as the hub's facts are).
func stuckDetail(t Todo, c stuckCase, retries *startAutoRetries) string {
	switch c.cause {
	case stuckFailed:
		d := "its Agent did not start: " + clip(oneLine(t.StartError), proto.CodedStartErrorMax)
		if sum := autoRetrySummary(retries); sum != "" {
			d += "; " + sum
		} else {
			d += "; not a passing failure, so the hub did not retry it"
		}
		return d + "; retry it (task_retry), move it, re-plan or cancel it"
	case stuckNotStarted:
		return fmt.Sprintf("handed out %d minutes ago and no Agent has started on it", c.minutes)
	case stuckStopped:
		return fmt.Sprintf("its Agents stopped %d minutes ago with nothing scheduled to wake them", c.minutes)
	case stuckOverdue:
		return fmt.Sprintf("it is %d minutes past its due time and still open; finish or close it, or move its due "+
			"with todo_update if more time is right", c.minutes)
	}
	return fmt.Sprintf("its Agent is open but showed no progress (no reply, tool call or report) for %d minutes", c.minutes)
}

// realProgressAt is the latest real progress the hub saw of t's listed Agents (supervise_progress.go).
func (s *Service) realProgressAt(agents []proto.Session) time.Time {
	var at time.Time
	b := &s.progress
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range agents {
		if w := b.m[[2]string{c.MachineID, c.SessionID}]; w != nil {
			at = stuckLater(at, w.progressAt)
		}
	}
	return at
}

// stuckStartQueued reports a start that is waiting or on its way. Its queue reports wait details independently.
func (s *Service) stuckStartQueued(ctx context.Context, t Todo) bool {
	if len(t.Agents) > 0 {
		return s.taskStartOnWay(t.ID)
	}
	_, waiting := s.stuckStart(ctx, t, nil)
	return waiting
}

// stuckStart checks a no-Agent to-do against the current execution binding. A reused to-do keeps its original
// PlanID (possibly empty), and an open plan card has no execution binding.
func (s *Service) stuckStart(ctx context.Context, t Todo, history func(context.Context) ([]*TaskPlan, error)) (dispatchedAt time.Time, waiting bool) {
	if s.taskStartOnWay(t.ID) {
		return time.Time{}, true
	}
	p, i, err := s.currentPlanAssignmentIn(ctx, t, history)
	if err != nil && (!errors.Is(err, errTaskNotInPlan) || t.PlanID != "") {
		return time.Time{}, true // no reliable current assignment to diagnose
	}
	var task PlanTask
	if p != nil && p.State == planStarted && !p.Tasks[i].Skipped {
		task = p.Tasks[i]
		dispatchedAt = p.UpdatedAt
		if brief, ok := s.briefOfTodo(t.ID); ok {
			for _, event := range slices.Backward(brief.Log) {
				if event.Kind == briefEventDispatch && event.Todo == t.ID && event.PlanID == p.ID {
					dispatchedAt = event.At
					break
				}
			}
		}
	}
	if task.Queue != nil {
		return dispatchedAt, true
	}
	if len(t.After) > 0 || len(task.After) > 0 || task.RequestGate != "" {
		readiness, err := s.readTodoReadiness(ctx, t, task, false)
		if err != nil || !readiness.ready() {
			return dispatchedAt, true
		}
	}
	return dispatchedAt, false
}

// A grouping to-do's deadline waits on its unfinished children unless the parent has work of its own.
func (s *Service) stuckParentWaiting(t Todo, dispatchedAt time.Time) bool {
	return len(t.Agents) == 0 && dispatchedAt.IsZero() &&
		slices.ContainsFunc(s.realPartOfChildren(t), func(child Todo) bool {
			return !child.Cancelled() && !child.closedForGood()
		})
}

type stuckWatchReads struct {
	lists   machineSessions
	history func(context.Context) ([]*TaskPlan, error)
}

// stuckWatch is one pass of the stuck watch (see above) at now, with the reads shared by the supervision tick. It
// returns the signals it raised.
func (s *Service) stuckWatch(ctx context.Context, now time.Time, reads *stuckWatchReads) []superviseSignal {
	if reads == nil {
		reads = &stuckWatchReads{lists: machineSessions{}, history: s.planHistoryOnce()}
	}
	lists := reads.lists
	cfg, loc := s.settings(ctx), s.location(ctx)
	tasks := s.todosWhere(ctx, "*", func(t *Todo) bool {
		return t.Supervision != nil && (t.DoneAt == nil || t.failedStart())
	})
	type found struct {
		t   Todo
		c   stuckCase
		sup string
	}
	var cases []found
	open := map[string]bool{}
	unread := map[string]bool{} // its machines could not be asked: its stretch, if any, is kept as it is
	for _, t := range tasks {
		open[t.ID] = true
		var agents []proto.Session
		var dispatchedAt time.Time
		starting := false
		if t.DoneAt == nil {
			unknown := false
			for _, a := range activeTodoAgents(t) {
				l, ok := lists[a.MachineID]
				if !ok {
					l.list, l.err = s.sessions(ctx, a.MachineID)
					lists[a.MachineID] = l
				}
				unknown = unknown || l.err != nil
			}
			if unknown {
				unread[t.ID] = true
				continue // a machine that did not answer is not evidence of a stop
			}
			agents = s.taskAgentsIn(ctx, t, lists)
			if len(t.Agents) == 0 {
				dispatchedAt, starting = s.stuckStart(ctx, t, reads.history)
			} else {
				starting = s.stuckStartQueued(ctx, t)
			}
		}
		var c stuckCase
		var ok bool
		if t.failedStart() || len(t.Agents) > 0 || !dispatchedAt.IsZero() {
			c, ok = stuckOf(t, agents, starting, stuckLater(dispatchedAt, s.realProgressAt(agents)), now)
		}
		if due, has := t.dueBy(loc); !ok && has && !now.Before(due) && !starting && !s.stuckParentWaiting(t, dispatchedAt) {
			c, ok = overdueStuckOf(t, due, starting, now) // past its deadline and still open (plan_due.go)
		}
		if ok {
			cases = append(cases, found{t: t, c: c, sup: s.effectiveSupervisor(ctx, cfg, t)})
		}
	}
	retries := map[string]*startAutoRetries{}
	for _, f := range cases {
		if f.c.cause == stuckFailed {
			retries[f.t.ID] = s.startAutoRetriesOf(ctx, f.t.ID)
		}
	}
	var out []superviseSignal
	s.updateStuckLedger(ctx, func(doc *stuckLedger) bool {
		changed := false
		stuck := map[string]bool{}
		woke := 0
		for _, f := range cases {
			t, c := f.t, f.c
			stuck[t.ID] = true
			inc := doc.Incidents[t.ID]
			if inc == nil || inc.Key != c.key {
				if woke >= stuckWakesPerPass {
					continue // the next pass takes it
				}
				woke++
				inc = &stuckIncident{Key: c.key, Cause: c.cause, Supervisor: f.sup, WokeAt: now.UTC(),
					Detail: stuckDetail(t, c, retries[t.ID])}
				if doc.Incidents == nil {
					doc.Incidents = map[string]*stuckIncident{}
				}
				doc.Incidents[t.ID], changed = inc, true
				out = append(out, superviseSignal{Todo: t.ID, Kind: sigStuck, Key: c.key, Detail: inc.Detail,
					Minutes: c.minutes, At: now})
				continue
			}
			if !inc.HandledAt.IsZero() || !inc.EscalatedAt.IsZero() {
				continue
			}
			if stuckHandledAt(t.Supervision).After(inc.WokeAt) || f.sup != inc.Supervisor {
				inc.HandledAt, changed = now.UTC(), true // its supervisor took it up, or it went to another one
				continue
			}
			if now.Sub(inc.WokeAt) < stuckEscalateAfter || cfg.Main == "" {
				continue
			}
			inc.EscalatedAt, changed = now.UTC(), true
			out = append(out, superviseSignal{Todo: t.ID, Kind: sigStuckEscalated, To: cfg.Main, Recipient: inc.Supervisor,
				Key: "escalated@" + inc.Key, Minutes: int(now.Sub(inc.WokeAt).Minutes()), At: now,
				Detail: fmt.Sprintf("its supervisor %s was woken at %s and did not act on it within %s; %s",
					short(inc.Supervisor), inc.WokeAt.Format(time.RFC3339), stuckEscalateAfter, inc.Detail)})
		}
		for id := range doc.Incidents {
			if !stuck[id] && !unread[id] {
				delete(doc.Incidents, id) // moving again, closed, or waiting on purpose: the stretch is over
				changed = true
			}
		}
		for id := range doc.Retries {
			if !open[id] {
				delete(doc.Retries, id) // closed for good: its retries are history
				changed = true
			}
		}
		return changed
	})
	for _, g := range out {
		s.signal(g)
	}
	return out
}

// noteFailedStartWake shares the immediate failed event with the watch's escalation backstop.
func (s *Service) noteFailedStartWake(ctx context.Context, t Todo, now time.Time) bool {
	c, ok := stuckOf(t, nil, false, time.Time{}, now)
	if !ok || c.cause != stuckFailed {
		return true
	}
	sup := s.effectiveSupervisor(ctx, s.settings(ctx), t)
	detail := stuckDetail(t, c, s.startAutoRetriesOf(ctx, t.ID))
	fresh := true
	s.updateStuckLedger(ctx, func(doc *stuckLedger) bool {
		if inc := doc.Incidents[t.ID]; inc != nil && inc.Key == c.key {
			fresh = false
			return false
		}
		if doc.Incidents == nil {
			doc.Incidents = map[string]*stuckIncident{}
		}
		doc.Incidents[t.ID] = &stuckIncident{Key: c.key, Cause: c.cause, Supervisor: sup, Detail: detail, WokeAt: now.UTC()}
		return true
	})
	return fresh
}

// stuckSignalHolds: stuck signal g still names the to-do's current stretch, and for an escalation, one its supervisor
// has not taken up since.
func (s *Service) stuckSignalHolds(ctx context.Context, g superviseSignal) bool {
	t, ok := s.todoNow(g.Todo)
	if !ok || t.Supervision == nil || t.Cancelled() {
		return false
	}
	if t.DoneAt != nil && !t.failedStart() || t.Supervision.Waits != nil || s.stuckStartQueued(ctx, t) {
		return false
	}
	holds := false
	var cause string
	var wokeAt time.Time
	s.readStuckLedger(ctx, func(doc *stuckLedger) {
		inc := doc.Incidents[g.Todo]
		if inc == nil || !inc.HandledAt.IsZero() || stuckHandledAt(t.Supervision).After(inc.WokeAt) ||
			t.ReopenedAt != nil && t.ReopenedAt.After(inc.WokeAt) {
			return
		}
		for _, a := range activeTodoAgents(t) {
			if a.LinkedAt.After(inc.WokeAt) {
				return
			}
		}
		if inc.Cause == stuckFailed && (!t.failedStart() || t.DoneAt.After(inc.WokeAt)) {
			return
		}
		switch g.Kind {
		case sigStuck:
			holds = inc.Key == g.Key
		case sigStuckEscalated:
			holds = "escalated@"+inc.Key == g.Key && inc.HandledAt.IsZero()
		}
		cause, wokeAt = inc.Cause, inc.WokeAt
	})
	if !holds || cause != stuckNotStarted && cause != stuckOverdue {
		return holds
	}
	// A signal restored from the outbox can reach delivery before the first watch pass prunes the old incident.
	t, ok = s.todoNow(g.Todo)
	if !ok || t.DoneAt != nil || t.Cancelled() {
		return false
	}
	if len(t.Agents) != 0 {
		return cause == stuckOverdue && !s.stuckStartQueued(ctx, t)
	}
	at, waiting := s.stuckStart(ctx, t, nil)
	if cause == stuckOverdue {
		return !waiting && !s.stuckParentWaiting(t, at)
	}
	return !at.IsZero() && !waiting && !at.After(wokeAt)
}
