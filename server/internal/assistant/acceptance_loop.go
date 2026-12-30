package assistant

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/lifecycle"
	"github.com/nwverse/persona/server/internal/assistant/reconcile"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/larkhost"
	"github.com/nwverse/persona/server/internal/prompts"
)

// acceptMorningHour is the fallback hour when the morning briefing routine is off or absent.
const acceptMorningHour = 9

// acceptLoop retries acceptance cards and handles due decisions and held-task deploys.
func (s *Service) acceptLoop(ctx context.Context) {
	tick := time.NewTicker(cmp.Or(s.tasks.timings.AcceptTick, 10*time.Minute))
	defer tick.Stop()
	due := time.NewTicker(decisionSweepEvery) // decisions past their deadline (decision_deadline.go)
	defer due.Stop()
	// The held tasks' deploys, every minute (cheap: the hub's health; GitHub only once the hub's commit changed).
	deploys := time.NewTicker(cmp.Or(s.tasks.timings.DeployTick, time.Minute))
	defer deploys.Stop()
	if !s.hello(ctx).Assistant.DRQuarantine {
		s.verifySupervisedAsks(ctx) // the asks its supervisor passed while this hub was older (#3240)
		s.replayPendingDecisionAnswers(ctx, 2*decisionSweepEvery)
	}
	go lifecycle.RunRootLoop(ctx, s.store(), func(ctx context.Context) bool { return s.hello(ctx).Assistant.Standby }, s.askTodoDecided, s.logf,
		lifecycle.WithReconciler(s.reconciler().Reconcile))
	for {
		select {
		case <-ctx.Done():
			return
		case <-due.C:
			if !s.hello(ctx).Assistant.DRQuarantine {
				s.goSweepDecisionDeadlines(time.Now())
				s.replayPendingDecisionAnswers(ctx, 2*decisionSweepEvery) // and tells the hub how the last ones went (#25289)
			}
		case <-deploys.C:
			if !s.hello(ctx).Assistant.DRQuarantine {
				s.sweepDeploys(time.Now()) // held tasks whose deploy landed (deploy_check.go)
			}
		case <-tick.C:
			if s.hello(ctx).Assistant.DRQuarantine {
				continue
			}
			s.retireOpenPlans(ctx, "")
			if st, ok := s.store().(interface{ ExpirePromiseReceipts(context.Context) error }); ok && st.ExpirePromiseReceipts(ctx) != nil {
				s.logf("promise check: expiry sweep unavailable")
			}
			now := time.Now()
			s.verifySupervisedAsks(ctx)
			s.retryAcceptance(now)
			s.remindAcceptance(now)
			s.reportCardLedger(ctx, now) // yesterday's pushes to the owner, told to the main conversation once (card_layers.go)
		}
	}
}

func (s *Service) reconciler() *reconcile.Reconciler {
	return reconcile.NewRoot(s.store(), s.reconcileSnapshot, func(ctx context.Context, id, reason string, work time.Time, guard db.TodoProtectionGuard) (bool, error) {
		return s.autoDoneTodoWithGuard(ctx, id, reason, work, guard)
	}, s.devs)
}

// reconcileSnapshot only copies existing state. Merge/dedup and every close/protection decision live in reconcile.
func (s *Service) reconcileSnapshot(ctx context.Context, row db.TodoRow) (reconcile.Snapshot, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return reconcile.Snapshot{}, err
	}
	t, ok := s.todoNow(row.ID)
	if !ok {
		return reconcile.Snapshot{}, db.ErrTodoNotFound
	}
	out := reconcile.Snapshot{LifecycleProtected: row.LifecycleProtected}
	if v := t.Supervision; v != nil {
		out.ReviewState = assistantwire.ReconcileReviewState(v.State)
		out.UnverifiedCriteria = len(v.Criteria) != len(v.DoneWhen) || slices.ContainsFunc(v.Criteria, func(c db.TodoCriterion) bool {
			return c.State != "met" || slices.ContainsFunc(c.Artifacts, func(a assistantwire.CriterionArtifact) bool { return a.Stale })
		})
	}
	ask, readable, ok := s.accept.Read(row.ID)
	if !readable {
		return reconcile.Snapshot{}, acceptance.ErrStore
	}
	out.WhyOwner = ask.WhyOwner
	out.PendingAccept = ok && ask.AcceptedAt.IsZero()
	out.OutsidePending = ok && ask.OutsideID != "" && ask.AcceptedAt.IsZero() && ask.WithdrawnAt.IsZero()
	s.todos.mu.RLock()
	for id := range s.todos.childrenByTodo[row.ID] {
		if child := s.todos.todos[id]; child != nil && child.DoneAt == nil {
			out.OpenChildren = true
			break
		}
	}
	s.todos.mu.RUnlock()
	statuses := slices.Clone(t.OtherPRs)
	if t.PRStatus != nil {
		statuses = append(statuses, *t.PRStatus)
	}
	for _, status := range statuses {
		out.PR = append(out.PR, reconcile.PRFact{URL: status.URL, State: assistantwire.ReconcilePRState(status.State), Merged: status.State == "merged", ObservedAt: status.CheckedAt})
	}
	for _, ref := range append(slices.Clone(t.PRs), t.PRURL) {
		fact := reconcile.PRFact{URL: ref}
		if cached, found := s.blockerReconcile.prs.lookup(normalizeTodoBlockerPRRef(ref), time.Now()); found {
			fact.State, fact.Merged, fact.ObservedAt = assistantwire.ReconcilePRState(cached.State), cached.merged(), cached.CheckedAt
		}
		out.PR = append(out.PR, fact)
	}
	return out, nil
}

// ReconcileExternalAttestation is the generic internal adapter seam; the server reads the policy, not the caller.
func (s *Service) ReconcileExternalAttestation(ctx context.Context, in reconcile.ExternalAttestation) (*reconcile.Proposal, error) {
	mode, auto, err := lifecycle.ReadReconcilePolicy(ctx, s.store())
	if err != nil {
		return nil, err
	}
	return s.reconciler().ExternalAttestation(ctx, mode, auto, in)
}

func (s *Service) reportTodoRecipientInvalid(ctx context.Context, todoID string, code int) {
	mode, _, err := lifecycle.ReadReconcilePolicy(ctx, s.store())
	if err == nil {
		err = s.reconciler().RecipientInvalid(ctx, todoID, mode, code)
	}
	if err != nil {
		s.logf("todo %s: recipient_invalid report: %v", todoID, err)
	}
}

// retryAcceptance posts unanswered ask cards and daily reminders. Save failures wait for the next tick; stale, ended, offline, quiet-held or expired rounds gain no card, and the existing round keys prevent duplicate sends.
func (s *Service) retryAcceptance(now time.Time) {
	s.tasks.turns.judging.RunTimeout(context.Background(), "", time.Minute, func(ctx context.Context) {
		due := s.accept.CardsDue(ctx)
		if len(due) == 0 {
			return // nothing waits: the bot's status is not even asked for
		}
		st, stErr := s.chat().Status(ctx)
		quiet, policy := s.quietModeOn(ctx), s.settings(ctx).Permissions.SavedPolicy()
		for _, id := range slices.Sorted(maps.Keys(due)) {
			t, _, readErr := s.todo(ctx, id)
			if readErr != nil {
				continue
			}
			if f := s.acceptSweepHook; f != nil {
				f(id)
			}
			originCh, _ := s.taskOriginChannel(t)
			cp, send, over := s.accept.Card(ctx, id, due[id], taskFacts(t), policy, stErr == nil, st.Ready && st.Features.Reports, quiet && originCh != channel.Feishu, now)
			if over {
				s.boardChanged()
			}
			if !send {
				continue
			}
			turn := s.accept.BeginTurn(id)
			visualUpdated, prepErr := s.prepareAskCard(ctx, t, &cp)
			if prepErr != nil {
				turn.End()
				s.logf("task %s: acceptance story preparation: %v", id, prepErr)
				continue
			}
			mid, err := s.postAskCard(ctx, t, cp, false, acceptance.CardKey(id, cp.AskedAt))
			if err != nil {
				s.accept.CardPrepared(ctx, id, &cp, visualUpdated)
				turn.End()
				s.logf("task %s: acceptance: %v (tried again on the next tick)", id, err)
				continue
			}
			done := s.accept.CardPosted(ctx, id, &cp, mid, visualUpdated)
			turn.End()
			if done != nil {
				if err := s.chat().UpdateCard(ctx, mid, s.acceptCard(ctx, t, *done, false)); err != nil {
					s.tasks.turns.judging.LogErr(err, s.logf, "task %s: acceptance card: %v", id)
				}
			}
		}
	})
}

func (s *Service) remindAcceptance(now time.Time) {
	s.tasks.turns.judging.RunTimeout(context.Background(), "", time.Minute, func(ctx context.Context) {
		loc := s.location(ctx)
		local := now.In(loc)
		hh, mm := s.briefingClock(ctx)
		if local.Hour()*60+local.Minute() < hh*60+mm+s.briefingGrace(ctx, local, hh*60+mm) {
			return
		}
		today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, loc)
		due := s.accept.RemindersDue(ctx, today)
		if len(due) == 0 {
			return
		}
		if f, ready := s.chat().Features(ctx); !ready || !f.Reports {
			return
		}
		if s.quietModeOn(ctx) {
			// low-distraction mode: no morning card again; the briefing lists what still waits to be verified (snapshotUnaccepted).
			s.logf("acceptance reminders: low-distraction mode, %d left to the briefing without a card", len(due))
			return
		}
		policy := s.settings(ctx).Permissions.SavedPolicy()
		for _, id := range slices.Sorted(maps.Keys(due)) {
			t, _, readErr := s.todo(ctx, id)
			if readErr != nil {
				continue
			}
			if f := s.acceptSweepHook; f != nil {
				f(id)
			}
			cp, send, over := s.accept.Reminder(ctx, id, due[id], taskFacts(t), policy, today)
			if over {
				s.boardChanged()
			}
			if !send {
				continue
			}
			mid, err := s.chat().Post(ctx, larkhost.Target{}, "", s.acceptCard(ctx, t, cp, true), cp.Changed, "")
			if err != nil {
				s.logf("task %s: acceptance reminder: %v", id, err)
				return
			}
			done := s.accept.ReminderPosted(ctx, id, &cp, mid, now)
			if done != nil {
				if err := s.chat().UpdateCard(ctx, mid, s.acceptCard(ctx, t, *done, false)); err != nil {
					s.tasks.turns.judging.LogErr(err, s.logf, "task %s: acceptance card: %v", id)
				}
			}
		}
	})
}

// briefingClock is when the morning briefing goes out (the enabled "Morning briefing" routine's time), else acceptMorningHour: the reminders come with it, and the briefing lists what waits (snapshotUnaccepted).
func (s *Service) briefingClock(ctx context.Context) (int, int) {
	sc, err := s.schedule().LockedSchedule(ctx)
	if err != nil {
		return acceptMorningHour, 0
	}
	defer sc.Mu.Unlock()
	for _, t := range sc.Tasks {
		if t.ID != "morning" || !t.Enabled || t.Repeat != schedule.RepeatDaily {
			continue
		}
		if m := schedule.Hhmm.FindStringSubmatch(t.Time); m != nil {
			hh, _ := strconv.Atoi(m[1])
			mm, _ := strconv.Atoi(m[2])
			return hh, mm
		}
	}
	return acceptMorningHour, 0
}

// snapshotUnaccepted are the deployed tasks still waiting for the user to check them, oldest first, and how many there are (the snapshot's "waiting for the user to verify", which the morning briefing brings up; scopeSnapshot shows a conversation the oldest snapshotAcceptLimit of its own).
func (s *Service) snapshotUnaccepted(ctx context.Context, loc *time.Location) ([]prompts.SnapshotAccept, int) {
	waiting, _ := s.accept.Waiting(ctx, nil, false)
	list := slices.SortedFunc(maps.Keys(waiting), func(a, b string) int { return waiting[a].AskedAt.Compare(waiting[b].AskedAt) })
	policy := s.settings(ctx).Permissions.SavedPolicy()
	var out []prompts.SnapshotAccept
	ended := map[string]time.Time{}
	total := 0
	for _, id := range list {
		a := waiting[id]
		t, ok := s.todoNow(id)
		if f := s.acceptSweepHook; f != nil {
			f(id)
		}
		if !ok {
			continue
		}
		if !a.RecheckAt.IsZero() || ownerDecisionReturned(t.Supervision) {
			continue // back with the supervisor: keep the stored facts, but do not present them to the owner again
		}
		if a.Ended(taskFacts(t), policy) || a.Stale(taskFacts(t)) {
			ended[id] = a.AskedAt // closed by the owner or a review, or asked before the todo's latest reopen
			continue
		}
		total++
		out = append(out, prompts.SnapshotAccept{Title: clip(oneLine(t.Title), 40), Verdict: clip(oneLine(verdictText(s.botLang(ctx), &a, currentDelivery(t))), 120),
			Changed: a.Changed, Link: a.Link, Since: a.AskedAt.In(loc), Owner: todoOwner(t)})
	}
	if len(ended) > 0 {
		s.accept.DropEnded(ctx, ended)
	}
	return out, total
}
