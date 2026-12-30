package assistant

import (
	"cmp"
	"context"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/directionwake"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/proto"
)

// Decisions that can wait (#4930, docs/assistant/todos.md "Decisions that can wait"): a supervisor's needs_user review
// may say its decision can wait (task_review can_wait). It is kept as an acceptance.Ask with ForBriefing set, listed in the
// next briefing, and pushed by sweepWaitingDecisions when no briefing brought it in time, always before it goes back to
// its supervisor for its age (sweepDecisionAges); its default and the owner's fixed answers are unchanged. With
// briefings off it stays in Needs you and ages per the Can wait SLA.

// decisionWaits says a decision marked can_wait is held for the briefing when raised at now: why
// only the owner decides (why), its deadline (zero: none) and whether taking its recommendation at
// the deadline can be undone. Else why not, in the words task_review answers with.
func (s *Service) decisionWaits(ctx context.Context, why string, deadline time.Time, reversible bool, now time.Time) (bool, string) {
	return directionwake.Waits(deadline, reversible, acceptance.NeverDefault(why), s.briefingDue(ctx, now), now)
}

// briefingDue is when the next daily routine with facts runs after now, zero when none is on: the
// routines the questions that can wait count on (laterBriefed).
func (s *Service) briefingDue(ctx context.Context, now time.Time) time.Time {
	loc := s.location(ctx)
	sc, err := s.schedule().LockedSchedule(ctx)
	if err != nil {
		return time.Time{}
	}
	defer sc.Mu.Unlock()
	return schedule.FirstFactsDailyRun(sc.Tasks, now, loc)
}

// pushDue says why open decision a is pushed now ("": it is not): held for a briefing that did not bring it to the owner
// in time, not pushed though it should have been when it was raised, or raised again (sweepDecisionAges) and not pushed
// since, or not for a while. last is the last push of any decision that was raised again.
func pushDue(a *acceptance.Ask, briefed bool, last, now time.Time) string {
	switch {
	case a.Held():
		return directionwake.WaitOver(a.WaitFacts(), briefed, now)
	case a.Unpushed:
		return "its push did not reach the owner when it was raised"
	}
	return directionwake.RemindDue(a.RaisedAt, a.PushedAt, last, now)
}

// sweepWaitingDecisions pushes each decision whose push is due (pushDue). A hold for a briefing ends once the hub took
// the push (or none is due: a muted or health conversation's); a push the hub did not take is tried again on the next
// sweep. A held one's card is then due as when a decision is raised (retryAcceptance, counted from the push), and a
// leader's is told to the main conversation now, not when it was raised. One the owner hid has been seen: its wait ends
// without a push.
func (s *Service) sweepWaitingDecisions(now time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	held, last := s.accept.PushesDue(ctx)
	if len(held) == 0 {
		return // nothing is held: the schedule is not even read
	}
	briefed, unheard := s.laterBriefed(ctx), s.attentionMode().HoldsDecisions(ctx)
	ids := make([]string, 0, len(held))
	for id := range held {
		ids = append(ids, id)
	}
	directionwake.PushOrder(ids, func(id string) time.Time { return held[id].PushedAt })
	for _, id := range ids {
		a := held[id]
		t, ok := s.todoNow(id)
		if !ok || a.Ended(taskFacts(t), "") || a.Stale(taskFacts(t)) || !a.RecheckAt.IsZero() {
			continue // it is over, or is back with its supervisor for fresh facts
		}
		why := pushDue(&a, briefed, last, now)
		if why == "" { // it still waits
			if a.ForBriefing && !briefed { // in Needs you without a push: after a long enough hold main is told once (#33596 B)
				s.heldMainFallbackNotify(ctx, id, &a, t, now)
			}
			continue
		}
		dismissed, err := s.dismissals.Dismissed(ctx, t.ID, currentDecisionReview(t))
		if err != nil {
			continue // not known: the next sweep asks again
		}
		if dismissed {
			if a.RaisedAt.IsZero() && s.accept.EndWait(ctx, id, a.AskedAt, time.Time{}) {
				s.askChanged(ctx)
			}
			continue
		}
		if unheard || !a.RaisedAt.IsZero() && directionwake.PutOff(t.SomedayUntil, now) {
			continue // it goes out when the attention mode is over, or once the owner takes up a task they put off
		}
		if cur, ok := s.accept.Ask(id); !ok || !cur.Open(taskFacts(t)) || pushDue(&cur, briefed, last, now) == "" || !cur.AskedAt.Equal(a.AskedAt) {
			continue // answered, or a briefing brought it to the owner, while the others were pushed
		}
		receipt, err := s.pushDecisionErr(ctx, id)
		if err != nil {
			continue // logged where it failed; tried again on the next sweep
		}
		if receipt == nil && !a.RaisedAt.IsZero() || !s.accept.EndWait(ctx, id, a.AskedAt, now) {
			continue // back in Needs you of a muted conversation: nothing went out, so it is not counted as pushed
		}
		s.askChanged(ctx)
		if !a.RaisedAt.IsZero() {
			last = now
		}
		s.logf("task %s: decision push attempt ended: %s", id, why)
		s.tellMainOfHeld(ctx, t, &a)
	}
}

// tellMainOfHeld tells the main conversation of task t's decision a, as it was before its wait ended with a push: held
// back when it was raised (supervise_review.go), and not told since.
func (s *Service) tellMainOfHeld(ctx context.Context, t Todo, a *acceptance.Ask) {
	if a.ForBriefing && s.heldEscalates(ctx, t, a) && a.MainToldAt.IsZero() {
		s.escalateToMain(ctx, cmp.Or(a.RaisedBy, t.Supervision.Supervisor), t, t.Supervision.Round, a.AskedAt, a.Reason, a.Recommend, false, false)
	}
}

// heldEscalates: the main conversation is told of task t's held decision a now that it is pushed: a leader conversation
// or the background supervisor raised it (RaisedBy; the background supervisor's tasks name the main conversation in
// their ledgers, so the ledger alone does not say). One kept by a manager from before RaisedBy is told when its task
// is a leader's, as it was then.
func (s *Service) heldEscalates(ctx context.Context, t Todo, a *acceptance.Ask) bool {
	if t.Supervision == nil {
		return false
	}
	role := s.supervisionRoleOf(ctx, cmp.Or(a.RaisedBy, t.Supervision.Supervisor))
	return role.IsLeader() || role.IsBackground()
}

// briefListed: a briefing reached the owner and listed every row of f; its held decisions were put to the owner,
// so they are not pushed later (sweepWaitingDecisions) nor sent back at once (WithOwner). Only the round the row was
// made for counts.
func (s *Service) briefListed(f *briefFacts) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	listed := map[string]time.Time{}
	for _, r := range f.Accept {
		listed[r.ID] = r.Asked
	}
	s.accept.Briefed(ctx, listed, false)
	s.askChanged(ctx)
}

// directionWakeCheck reads, without writing, what would wake leader's direction now: running or
// queued tasks, follow-up schedules sourced from the leader conversation, watches, future parks and
// open decisions. excludeTodoID removes the decision under review from the scheduled counters (the
// "remove this task, what remains" check). ok is false when the schedule, the todo ledger, the
// acceptance ledger or the supervisor registry cannot be read; callers then fail closed and do not
// notify (#33595/#33596). A linked agent counts as running only while its session is working a turn;
// a stopped sibling awaiting review is not running, and a session whose state cannot be checked
// fails closed as running.
func (s *Service) directionWakeCheck(ctx context.Context, leader, excludeTodoID string, now time.Time) (directionwake.State, bool) {
	tasks, runs, _, err := s.schedule().PeekSchedule(ctx)
	if err != nil {
		return directionwake.State{}, false
	}
	// FreshEachRun tasks start a new conversation per run; the run record keeps the originating
	// session, so follow-ups are matched by source rather than the current SessionID (#33595).
	origins := schedule.OriginSessions(runs)
	loc := s.location(ctx)
	followups := 0
	for _, t := range tasks {
		if directionwake.FollowupFromLeader(t.SessionID, origins[t.ID], leader) && t.NextRunActive(now, loc, false) {
			followups++
		}
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return directionwake.State{}, false
	}
	asks, acceptOK := s.accept.Waiting(ctx, nil, false)
	leaders, ok := s.directionLeadIDs(ctx)
	if !ok {
		return directionwake.State{}, false
	}
	var candidates []Todo
	s.todos.mu.RLock()
	for _, t := range s.todos.todos {
		if t == nil || t.DoneAt != nil || t.Cancelled() || !todoMatchesSupervisorDirection(*t, leader, leader, leaders) {
			continue
		}
		candidates = append(candidates, copyTodoLocked(t))
	}
	s.todos.mu.RUnlock()
	items := make([]directionwake.Todo, 0, len(candidates))
	for _, t := range candidates {
		active := t.PlanPending || !directionIdle(&t) && s.directionAgentWorking(ctx, t)
		watch := false
		var parkedUntil time.Time
		if v := t.Supervision; v != nil {
			if p := v.Parking(); p != nil && !p.WatchStopped {
				parkedUntil = p.Until
				if p.Evidence != nil && (p.Evidence.Watch != nil || p.Evidence.Kind == "watch") || p.AgentWait != nil {
					watch = true
				}
			}
		}
		if pendingAgentWaitReview(t, now) != nil || undispatchedExternalWait(t) {
			watch = true
		}
		heldAsk, ownerAsk := false, false
		if a, ok := asks[t.ID]; ok {
			switch {
			case a.Held():
				heldAsk = true
			case a.IsDecision() && a.AgentReply == nil:
				ownerAsk = true
			}
		}
		items = append(items, directionwake.NewTodoFacts(t.ID, active, watch, parkedUntil, heldAsk, ownerAsk))
	}
	if !acceptOK {
		return directionwake.State{}, false
	}
	w := directionwake.Count(directionwake.NewInputs(now, followups, excludeTodoID, items...))
	s.admission.mu.Lock()
	w = w.WithActive(s.admission.directionClaims[leader])
	s.admission.mu.Unlock()
	return w, true
}

// directionIdleReceiptHint appends the #33595 A sentence to a closing tool receipt when the call
// succeeded, the tool is one of the closing triggers, the caller is a direction lead, and the
// post-call wake state is fully empty (no task, follow-up, watch, park or open decision). It runs
// in runTool's defer after the call committed, so the just-finished task/follow-up is already
// gone from the check. Any unreadable state stays silent (fail closed).
func (s *Service) directionIdleReceiptHint(ctx context.Context, self, name string, args []byte, receipt string, callErr error) string {
	if callErr != nil || receipt == "" {
		return receipt
	}
	if !directionwake.ReceiptAppliesArgs(name, args) { // pure condition first
		return receipt
	}
	if strings.TrimSpace(self) == "" || !s.supervisionRoleOf(ctx, self).IsLeader() {
		return receipt
	}
	wake, ok := s.directionWakeCheck(ctx, self, "", time.Now())
	if !ok || !wake.FullyEmpty() {
		return receipt
	}
	return directionwake.AppendReceiptHint(receipt, directionwake.ReceiptHint)
}

// directionLeadIDs are the direction seats in the supervisor registry; false when it cannot be read.
func (s *Service) directionLeadIDs(ctx context.Context) ([]string, bool) {
	seats, err := s.supervisors(ctx).ActiveSupervisors(ctx)
	if err != nil {
		return nil, false
	}
	var ids []string
	for _, seat := range seats {
		if seat.IsDirection() {
			ids = append(ids, seat.ID)
		}
	}
	return ids, true
}

// directionAgentWorking reports whether t has a linked agent working a turn now: a working session, or
// one whose state cannot be checked (fail closed: the direction may still be pushing it).
func (s *Service) directionAgentWorking(ctx context.Context, t Todo) bool {
	if v := t.Supervision; v != nil && v.State == todobook.ReviewPending {
		return false // stopped for its supervisor's review: not work the direction is pushing (#33596)
	}
	for _, a := range t.Agents {
		if !a.Active() || a.StartError != "" {
			continue
		}
		_, c, err := s.findAgent(ctx, a.MachineID, a.SessionID)
		if err != nil {
			return true // unknown state: fail closed, the agent may be working
		}
		if c.Status == proto.StatusWorking || c.State == proto.StateWorking || c.State == proto.StateNeedsYou {
			return true
		}
	}
	return false
}

// heldMainFallbackNotify is the no-briefing fallback (#33596 B): a held leader/background decision
// that no briefing will bring to the owner is told to main once after directionwake.FallbackAfter, still
// without a phone push. The held semantics and the owner's Needs-you answer are unchanged.
func (s *Service) heldMainFallbackNotify(ctx context.Context, id string, a *acceptance.Ask, t Todo, now time.Time) {
	if !s.heldEscalates(ctx, t, a) || !directionwake.HeldFallbackDue(a.AskedAt, a.MainToldAt, now, directionwake.FallbackAfter) {
		return
	}
	cur, ok := s.accept.Ask(id)
	if !ok || !cur.Held() || !cur.AskedAt.Equal(a.AskedAt) || !cur.MainToldAt.IsZero() {
		return
	}
	dismissed, err := s.dismissals.Dismissed(ctx, t.ID, currentDecisionReview(t))
	if err != nil {
		return // not known: the next sweep asks again
	}
	if dismissed && s.accept.EndWait(ctx, id, cur.AskedAt, time.Time{}) {
		s.askChanged(ctx)
	}
	if dismissed || !s.accept.MainTold(ctx, id, cur.AskedAt) {
		return
	}
	s.escalateToMain(ctx, cmp.Or(cur.RaisedBy, t.Supervision.Supervisor), t, t.Supervision.Round, cur.AskedAt, cur.Reason, cur.Recommend, true, true)
}
