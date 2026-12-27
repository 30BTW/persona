package assistant

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	"github.com/nwverse/persona/server/internal/prompts"
)

// transferPendingAsks moves supervisor-held cards and untried queued signals to the current assignment.
// Owner-held cards keep their state; in-doubt relays retain their identity and cannot be replayed to the old recipient.
// routingMu is held by the caller.
func (s *Service) transferPendingAsks(ctx context.Context, t Todo) error {
	return s.retargetPendingAsksLocked(ctx, "", t.Supervision.Supervisor, map[string]bool{t.ID: true})
}

type transferRouteSnapshot struct {
	route     askRoute
	ptr       *askRoute
	createdAt time.Time
}

func (s *Service) transferCardBelongsToTodo(tid, machine, session string) bool {
	if tid == "" || session == "" {
		return false
	}
	canon := s.canonical(machine)
	if t, ok := s.openTodoOfAgent(canon, session); ok && t.ID == tid {
		return true // precise active session->task binding
	}
	t, ok := s.todoNow(tid)
	if !ok {
		return false
	}
	for _, a := range t.Agents {
		if a.SessionID != session {
			continue
		}
		if canon != "" { // definite card machine: strict match, empty agent machine is not a wildcard
			if a.MachineID != "" && s.canonical(a.MachineID) == canon {
				return true
			}
		} else if a.MachineID == "" {
			return true
		}
	}
	return false
}
func (s *Service) retargetDirectionSignalsLocked(ctx context.Context, oldID, target string, todos map[string]bool) error {
	if err := s.retargetPendingAsksLocked(ctx, oldID, target, todos); err != nil {
		return err
	}
	if oldID == "" || target == "" || oldID == target || len(todos) == 0 {
		return nil
	}
	b := &s.accept
	b.mu.Lock()
	defer b.mu.Unlock()
	if !s.loadAcceptLocked(ctx) {
		return nil
	}
	dirty := false
	for id := range todos {
		if a := b.asks[id]; a != nil && a.AcceptedAt.IsZero() && a.RaisedBy == oldID {
			a.RaisedBy, dirty = target, true
		}
	}
	if dirty {
		if err := s.saveAcceptErrLocked(ctx); err != nil {
			s.logf("direction handoff %s -> %s: update ask RaisedBy: %v", short(oldID), short(target), err)
		}
	}
	return nil
}
func (s *Service) retargetPendingAsksLocked(ctx context.Context, oldID, target string, todos map[string]bool) error {
	b := &s.supervise
	b.dedupMu.Lock()
	defer b.dedupMu.Unlock()
	cfg := s.settings(ctx)
	matchesTodo := func(todoID, queueTo string, g superviseSignal) bool {
		if todos[todoID] {
			return true
		}
		if oldID == "" || (queueTo != oldID && g.To != oldID && g.Recipient != oldID && g.RaisedBy != oldID) {
			return false
		}
		cur, ok := s.todoNow(todoID)
		if !ok || cur.closedForGood() || cur.Cancelled() {
			return false
		}
		if supervisorOf(cur) == target {
			return true
		}
		if s.agentSupervised(cur) {
			up, _ := s.supervisorAboveTask(ctx, cur)
			return up == target
		}
		return false
	}
	normalize := func(g superviseSignal) (superviseSignal, bool) {
		if !matchesTodo(g.Todo, "", g) {
			return g, false
		}
		if g.Kind == sigAsk {
			next := s.currentSupervisorSignal(g)
			if oldID != "" && next.To == oldID {
				next.To = target
			}
			return next, next.To != g.To
		}
		if g.Kind == sigEscalated || g.Kind == sigStuckEscalated || g.Kind == sigLeaderStuck || g.Kind == sigLeaderDown {
			if oldID == "" {
				return g, false
			}
			changed := false
			if g.RaisedBy == oldID {
				g.RaisedBy, changed = target, true
			}
			if g.Recipient == oldID {
				g.Recipient, changed = target, true
			}
			return g, changed
		}
		if oldID != "" && (g.Kind == sigAgentSendReplies || g.TaskResultID != "") {
			if g.To == oldID {
				g.To = target
				g.batchTo, g.batchUntil = "", time.Time{}
				return g, true
			}
			return g, false
		}
		if s.digestTo(ctx, cfg, g) == target || (oldID != "" && (g.To == oldID || g.Recipient == oldID)) {
			retargeted := g.To != target
			g.To = target
			if g.Kind == sigReview && g.Recipient != "" && g.Recipient != target || (oldID != "" && g.Recipient == oldID) {
				g.Recipient = target
				retargeted = true
			}
			if oldID != "" && g.RaisedBy == oldID {
				g.RaisedBy = target
				retargeted = true
			}
			g.batchTo, g.batchUntil = "", time.Time{}
			return g, retargeted
		}
		return g, false
	}
	// Release reservations before routes change, while old ask entries can still be reconstructed.
	var release []superviseSignal
	if !s.superviseOutbox().Read(ctx, func(queues map[string][]relayMsg, _ map[string]superviseSignal) {
		for msg, signals := range queuedSupervision(queues) {
			if msg.Withdrawn || !msg.TriedAt.IsZero() || !msg.DoubtedAt.IsZero() || msg.to == target {
				continue
			}
			for _, g := range signals {
				if matchesTodo(g.Todo, msg.to, g) && (g.Kind == sigAsk || (oldID != "" && msg.to == oldID) || s.digestTo(ctx, cfg, g) == target || (s.digestTarget(ctx, cfg, g) != "" && s.digestTarget(ctx, cfg, g) != msg.to)) {
					release = append(release, g)
				}
			}
		}
	}) {
		return fmt.Errorf("supervisor saved; pending card queue unavailable: retry the transfer")
	}
	if err := s.forgetSupervision(ctx, release, s.webBase(ctx)); err != nil {
		return err
	}
	previous := map[string]transferRouteSnapshot{}
	var fresh []superviseSignal
	now := time.Now()
	s.fleet.mu.Lock()
	for id, p := range s.fleet.interactions {
		route := p.route
		// A claimed card is already committing an answer and stays with its claimant. A told (delivered) rung is
		// still revoked here: leaving its ladder on the old supervisor would let that reviewer answer after the
		// ownership move. The re-targeted fresh ask tells the new owner; the old relay's identity stays.
		if p.claimed || route == nil || route.at() == "" || route.at() == target {
			continue
		}
		// Bind an unassociated route to the single moved task only after proving the source session belongs to it
		// (active session link or linked agent). A terminal fallback can move a genuinely task-owned card without
		// stamping todo; an unrelated standalone Inbox card must never gain a guessed task reviewer.
		effectiveTodo := route.todo
		if effectiveTodo == "" && len(todos) == 1 {
			for tid := range todos {
				if s.transferCardBelongsToTodo(tid, p.ix.MachineID, p.ix.SessionID) {
					effectiveTodo = tid
				}
			}
		}
		if effectiveTodo == "" || !matchesTodo(effectiveTodo, route.at(), superviseSignal{Todo: effectiveTodo, To: route.at()}) {
			continue
		}
		previous[id] = transferRouteSnapshot{route: *route, ptr: route, createdAt: p.ix.CreatedAt}
		route.ladder, route.step = []string{target}, 0
		if route.todo == "" {
			route.todo = effectiveTodo
		}
		route.since, route.held = now, now
		route.delivered, route.reminded, route.parked = false, false, false
		fresh = append(fresh, superviseSignal{Todo: route.todo, Kind: sigAsk, To: target, Machine: p.ix.MachineID,
			Session: p.ix.SessionID, Key: fmt.Sprintf("%s@0", id), At: now})
	}
	s.fleet.mu.Unlock()
	// The pending outbox is authoritative over older queued stretches. One checkpoint retires the old
	// destination and admits the new one; an idle new supervisor need not wait for the old one's turn.
	b.mu.Lock()
	b.init()
	moves := supervisequeue.NewReassigned(superviseMail{}, supervisorTransfer{meant: normalize,
		leaves: func(to string, g, n superviseSignal) bool {
			dest := s.digestTarget(ctx, cfg, n)
			return matchesTodo(g.Todo, to, g) && to != target && (n.To == target || (oldID != "" && to == oldID) || (dest != "" && dest != to))
		},
		stale: func(to string, msg relayMsg) bool {
			return to != target && s.legacySupervisionAllStaleFor(ctx, cfg, to, msg.Text)
		},
	}, fresh, b.pending)
	committed, err := s.superviseOutbox().Reassign(ctx, moves)
	if err != nil {
		s.fleet.mu.Lock()
		for id, snap := range previous {
			if p := s.fleet.interactions[id]; p != nil && p.route == snap.ptr && p.ix.CreatedAt.Equal(snap.createdAt) && p.route.at() == target {
				*p.route = snap.route
			}
		}
		s.fleet.mu.Unlock()
		b.mu.Unlock()
		return fmt.Errorf("supervisor saved; pending card checkpoint failed: retry the transfer: %w", err)
	}
	b.pending = committed
	moved, requeued, retargeted := moves.Changed()
	for _, g := range slices.Concat(moved, retargeted, fresh) {
		delete(b.sent, g.id())
	}
	s.scheduleDigestLocked(now)
	b.mu.Unlock()
	reviews := map[string]bool{}
	for _, g := range slices.Concat(requeued, retargeted) {
		if g.Kind == sigReview && !reviews[g.Todo] {
			reviews[g.Todo] = true
			s.retargetTurnSignalRecipient(ctx, g.Todo, target)
		}
	}
	return nil
}

// supervisorTransfer says whom the moved tasks' signals are meant for now (supervisequeue.Assignment).
type supervisorTransfer struct {
	meant  func(superviseSignal) (superviseSignal, bool)
	leaves func(to string, g, now superviseSignal) bool
	stale  func(to string, msg relayMsg) bool
}

func (t supervisorTransfer) ID(g superviseSignal) string                     { return g.id() }
func (t supervisorTransfer) Meant(g superviseSignal) (superviseSignal, bool) { return t.meant(g) }
func (t supervisorTransfer) Leaves(to string, g, now superviseSignal) bool {
	return t.leaves(to, g, now)
}
func (t supervisorTransfer) Stale(to string, msg relayMsg) bool { return t.stale(to, msg) }
func (t supervisorTransfer) Merge(older, newer []superviseSignal) []superviseSignal {
	return mergeSignals(older, newer)
}

// currentSupervisorSignal uses the same persisted ordinary recipient at admission, dispatch and queue recheck.
// Ask rungs and owner escalations retain their distinct state. It also repairs a supervisor-write/queue-checkpoint crash.
func (s *Service) currentSupervisorSignal(g superviseSignal) superviseSignal {
	if g.matterWake() || g.Kind == sigAgentSendReplies || g.TaskResultID != "" || g.Kind == sigLeaderStuck || g.Kind == sigLeaderDown || (g.Kind == sigDecide && g.Unreachable && g.Recipient != "") {
		return g // a send already bound to a conversation keeps its destination
	}
	if g.Kind != sigAsk {
		if t, ok := s.todoNow(g.Todo); ok && t.Supervision.assigned() && g.Kind != sigEscalated && g.Kind != sigStuckEscalated {
			to := t.Supervision.Supervisor
			if g.todoV2Wake() && s.agentSupervised(t) {
				to = "" // the worker signal goes through leaderRoute to the assigned Agent session
			}
			if g.To != to {
				g.batchTo, g.batchUntil = "", time.Time{}
			}
			g.To = to
		}
		return g
	}
	id, step, _ := strings.Cut(g.Key, "@")
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	if p := s.fleet.interactions[id]; p != nil && !p.claimed && !p.told && p.route != nil &&
		p.route.todo == g.Todo && p.route.step == 0 && !p.route.delivered {
		g.To = p.route.at()
		g.batchTo, g.batchUntil = "", time.Time{}
	} else if s.fleet.interactions[id] == nil && step == "0" {
		if t, ok := s.todoNow(g.Todo); ok && t.Supervision != nil && t.Supervision.assigned() {
			g.To = t.Supervision.Supervisor
		}
	}
	return g
}
func (s *Service) askRelayDelivered(to string, msg relayMsg) {
	signals, _ := decodeDigestSignals(msg.Signals)
	s.fleet.mu.Lock()
	defer s.fleet.mu.Unlock()
	for _, g := range signals {
		if g.Kind != sigAsk {
			continue
		}
		for _, p := range s.fleet.interactions {
			if r := p.route; r != nil && r.todo == g.Todo && r.at() == to && (len(g.Cards) == 0 || slices.ContainsFunc(g.Cards, func(card prompts.SuperviseAsk) bool { return card.ID == p.ix.ID })) {
				r.delivered = true
			}
		}
	}
}

// A restored card already represented by a durable queued ask must not create a second notification while that
// queue is being retargeted. The structured ask is rendered from the current held cards at the last boundary.
func (s *Service) askAlreadyQueued(todo, to string) (queued bool) {
	s.superviseOutbox().Read(context.Background(), func(queues map[string][]relayMsg, _ map[string]superviseSignal) {
		for msg, list := range queuedSupervision(queues) {
			queued = queued || msg.TriedAt.IsZero() && !msg.Withdrawn && slices.ContainsFunc(list, func(g superviseSignal) bool {
				return g.Todo == todo && g.Kind == sigAsk && s.currentSupervisorSignal(g).To == to
			})
		}
	})
	return queued
}
