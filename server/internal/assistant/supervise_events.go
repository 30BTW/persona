package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/ai"
	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// ---- what the task's events say ----

// taskNotice is what happened to task t (state: done, needs, interrupted): a supervised task's supervisor gets a
// signal, any other quiet task's conversation its notice.
func (s *Service) taskNotice(ctx context.Context, t Todo, machine, state, ask, text string) {
	s.taskNoticeOfStart(ctx, t, machine, state, ask, text, taskNoticeOptions{})
}

// A stop with launcher recovery guidance goes straight to supervision.
func (s *Service) taskInterruptedNotice(ctx context.Context, t Todo, where [2]string, body receiptBody, launcherRecovery bool) {
	state, text := "interrupted", body.Error
	if launcherRecovery {
		text = strings.TrimSpace(body.Summary + " " + body.Error)
	} else if body.Cause == causeUserStopped {
		state, text = "user_stopped", ""
	}
	s.taskNoticeOfStart(ctx, t, body.Machine, state, "", text, taskNoticeOptions{where: where, launcherRecovery: launcherRecovery})
}

// taskStartFailed is taskNotice for task t's start that failed (reason) after start's retries (nil: none). Each
// attempt's failure is news of its own, even with the error the one before had: task_retry promised the supervisor
// how it ends (#6027).
func (s *Service) taskStartFailed(ctx context.Context, t Todo, machine string, start *StartRemedy, reason string) {
	s.taskNoticeOfStart(ctx, t, machine, "failed", "", reason, taskNoticeOptions{start: start})
}

// failedStartLauncher snapshots what actually failed, including a launcher selected by a tier or policy and recorded
// in the plan's refusal arguments. A task without those facts is not eligible for cross-task grouping.
func (s *Service) failedStartLauncher(ctx context.Context, t Todo) string {
	if _, p, i, err := s.remedyOf(ctx, t.ID); err == nil {
		if launcher := s.ranLauncher(ctx, p.Tasks[i]); launcher != "" {
			return launcher
		}
	}
	for i := len(t.Agents) - 1; i >= 0; i-- {
		if t.Agents[i].StartError != "" && t.Agents[i].Agent != "" {
			return t.Agents[i].Agent
		}
	}
	return ""
}

type taskNoticeOptions struct {
	start            *StartRemedy
	files            []taskFile
	cardID           string
	where            [2]string // machine and session IDs of the interrupted run, independent of the display name
	launcherRecovery bool
}

func (s *Service) taskNoticeOfStart(ctx context.Context, t Todo, machine, state, ask, text string, opt taskNoticeOptions) {
	key := text
	if opt.start != nil && opt.start.Attempt > 0 {
		key = fmt.Sprintf("retry %d: %s", opt.start.Attempt, text)
	}
	// A reporting conversation keeps its own quiet notice even though main now supervises the task (#5732). Main's own
	// quiet tasks use only the supervision digest, so they are not told twice.
	if t.Quiet && t.Origin != "" {
		if _, reporting := s.reporterOf(ctx, t.Origin); reporting {
			if s.reporterStopped(ctx, t.Origin) {
				return
			}
			s.quietNotify(ctx, t, machine, state, ask, text, opt.files)
		}
	}
	if t.Supervision == nil {
		if t.Quiet {
			s.quietNotify(ctx, t, machine, state, ask, text, opt.files)
		} else if state == "failed" && t.Origin != "" {
			s.notifyTaskFailed(ctx, t, machine, text)
			if s.settings(ctx).Main == "" {
				// Without main, the dispatching conversation hears the failed start via the digest (#5732, #10126).
				s.signal(superviseSignal{Todo: t.ID, Kind: sigFailed, Key: key, Detail: text, At: time.Now()})
			}
		}
		return
	}
	// A supervised task's failed start is its supervisor's business: the failed signal below carries it there, with
	// its start remedies, and only the supervisor's needs_user brings it to the owner. No push to the phone.
	g := superviseSignal{Todo: t.ID, Machine: cmp.Or(opt.where[0], machine), Session: opt.where[1], Detail: text, At: time.Now()}
	switch state {
	case "failed":
		if t.FailedStart() && !s.noteFailedStartWake(ctx, t, g.At) {
			return // the watch already told this failure
		}
		g.Kind, g.Key = sigFailed, key
		g.Generation = g.At.UTC()
		g.Launcher = s.failedStartLauncher(ctx, t)
		g.Remedying = opt.start != nil && opt.start.State == remedying && t.StartError == ""
	case "user_stopped", "interrupted":
		g.Kind, g.Key, g.UserStopped = sigInterrupted, g.At.UTC().Format(time.RFC3339), state == "user_stopped"
		if !g.UserStopped && !opt.launcherRecovery {
			s.signalOutageAware(ctx, t, g, nil, s.isOutageCausedInterrupted(ctx, t, g))
			return
		}
	case "needs":
		if !t.Quiet {
			b := &s.supervise
			b.mu.Lock()
			b.init()
			b.asks[t.ID] = ask
			b.mu.Unlock()
			return // the user was pushed: the supervisor hears of it if it waits (watchSignals)
		}
		g.Kind, g.Key = sigNeedsYou, "ask@"+opt.cardID
	default:
		return // done: the judge's verdict says what follows (superviseJudged)
	}
	s.signal(g)
}

// superviseJudged: supervised task t's agents all stopped after work since work, and the judge said c (err: it could
// not). Finished: the task waits for review. Not finished: the supervisor hears it stopped short. followed false: that
// could not be read or saved, and is still owed (followJudgment). A second time a task that waits for review stays so,
// and a message the turn has on the ledger already is not told again (turns.Ledger.RegisterSignal).
func (s *Service) superviseJudged(ctx context.Context, t Todo, work time.Time, c turns.TaskDoneCheck, err error) (followed bool) {
	releaseExecuteWakeTodo(s, t.ID)
	followed = true
	if current, ok := s.todoNow(t.ID); ok {
		if p := current.Supervision.Parking(); p != nil && p.Evidence != nil && p.Evidence.Kind == "watch" {
			// A reply is not a watch observation and must not move the park; still reconcile a stale resumed_at
			// left by a maintenance compaction edge so it cannot block acceptance forever (#33827).
			clearSupervisionResumed(ctx, s, t.ID, work, c.Run)
			return
		}
		t = current
	}
	if s.closedSince(t.ID, work) {
		s.logf("task %s: closed since the work judged began: judged %s, dropped", t.ID, cmp.Or(c.Verdict, "with an error"))
		return
	}
	st := t.Supervision.StateOf(t)
	if st == todobook.ReviewUserCheck {
		// Fresh work still belongs to the supervisor; keep the owner's previous verification open.
		reviewedAt := t.Supervision.UpdatedAt
		for _, r := range t.Supervision.Reviews {
			if r.UserCheck {
				reviewedAt = r.At
			}
		}
		if reviewedAt.IsZero() || !work.After(reviewedAt) {
			return
		}
		s.signal(superviseSignal{Todo: t.ID, Kind: sigIdle, Key: "supervisor-follow-up:" + work.UTC().Format(time.RFC3339Nano), Detail: c.Reason})
		return
	}
	key := work.UTC().Format(time.RFC3339Nano)
	if err == nil && c.Verdict == verdictDone {
		if blocked, detail := s.rolePipelineBlocksReview(ctx, t); blocked {
			s.logf("task %s: %s", t.ID, detail)
			s.noteProgress(ctx, t.ID, TaskProgress{Kind: upReportProgress, Text: detail, At: time.Now().UTC()})
			return detail != rolepipeline.ReviewHeldUnread
		}
	}
	// #18675: a deterministic whole-reply "No response requested." sentinel owns its own bounded recovery episode.
	// Intercept before any generic stop signal (supervisequeue.SigUnjudged/sigIdle); the watch planner sends the resume nudges and
	// the one-time interrupted escalation. The persisted check already records not_done/interrupted.
	if err == nil && c.SentinelTurn && s.noteSentinelTurn(ctx, t, work) {
		return
	}
	if err == nil && c.Verdict == verdictDone && st != todobook.ReviewNeedsUser {
		detail, guard, unavailReason := c.Reason, db.TodoSupervisionGuard{Run: c.Run}, ""
		if t.Supervision != nil {
			if shouldRun, unavailable, reason := codereview.EvaluatePolicy(s.todoDirectionPolicy(ctx, t), s.autoReviewConfigTarget(ctx).Configured); shouldRun {
				skip := whyReviewParked
				if st != todobook.ReviewParked {
					var started bool
					if started, skip = s.autoReviewBegin(ctx, t, work, c.Reason, guard); started {
						return skip == "" // the independent review owns this judgment until it ends; with why not: not known yet
					}
				}
				if skip != "" {
					detail = strings.TrimSpace(detail + "\n" + whyReviewSkip + skip)
				}
			} else if unavailable {
				unavailReason, detail = reason, strings.TrimSpace(detail+"\n"+reason)
			}
		}
		var closed, reviewHeld bool
		v, _, uerr := s.updateSupervisionGuarded(ctx, t.ID, nil, func(v *Supervision) bool {
			if p := v.Parking(); p != nil && p.Evidence != nil && p.Evidence.Kind == "watch" {
				reviewHeld = true
				return false
			}
			if closed = s.closedSince(t.ID, work) || reviewClosedSince(v, work); closed {
				return false // accepted or cancelled meanwhile: with the ledger's lock, so no review is undone
			}
			if taskapp.OwnerDecisionHeld(v.State) || v.Waits != nil &&
				(v.Waits.InteractionID != "" || taskapp.PendingOwnerQuestion(t.ID, s.pendingQuestions())) {
				reviewHeld = true
				return false // An owner check may have started while evaluating review eligibility.
			}
			if a := v.AutoReview; unavailReason != "" && !(v.StateOf(t) == todobook.ReviewPending && a != nil && a.Work == key && a.Error == unavailReason) {
				now := time.Now().UTC()
				v.AutoReview = &AutoReview{ID: "rv_" + randomHex(6), State: autoFailed, Work: key, Round: v.Round, Judged: clip(oneLine(c.Reason), 300), StartedAt: now, EndedAt: &now, Outcome: assistantwire.AutoReviewOutcomeUnavailable, Error: unavailReason}
			} else if v.StateOf(t) == todobook.ReviewPending && v.Waits == nil && v.ResumedAt == nil {
				return false
			}
			v.State, v.Waits, v.ResumedAt = todobook.ReviewPending, nil, nil
			return true
		}, guard)
		switch {
		case uerr != nil:
			s.logf("task %s: pending review: %v", t.ID, uerr)
			return false
		case reviewHeld:
			return
		case closed:
			s.logf("task %s: closed while judged done: no review asked", t.ID)
			return
		}
		bindDeliveryEvidence(ctx, s, t.ID, c.DeliveryVerification, reviewKey(&v))
		s.logf("task %s: waits for review: %s", t.ID, detail)
		s.signal(superviseSignal{Todo: t.ID, Kind: supervisequeue.SigReview, Key: reviewKey(&v), Detail: detail})
		return
	}
	if st == todobook.ReviewNeedsUser && c.Verdict != turns.VerdictNeedsUser {
		clearSupervisionResumed(ctx, s, t.ID, work, c.Run)
		return s.needsUserAgentTurn(ctx, t, c, err)
	}
	if st == todobook.ReviewNeedsUser || st == todobook.ReviewParked {
		clearSupervisionResumed(ctx, s, t.ID, work, c.Run)
		return // the supervisor knows it waits: for the user, or parked until its time (parked.go)
	}
	outageUnjudged := (err != nil || c.Verdict == verdictUnsure) && s.isOutageCausedUnjudged(ctx, t, c, err)
	if c.Verdict != turns.VerdictNeedsUser && !outageUnjudged && s.settleSupervisedExecution(ctx, t.ID, c.Run) {
		return // this stop belongs to work that is no longer current
	}
	if v := t.Supervision; t.DoneAt == nil && (v.State == todobook.ReviewAccepted || v.State == todobook.ReviewCancelled) && c.Verdict != turns.VerdictNeedsUser {
		// Closed by its review, open again only because its agent was sent more (taskWorking, #5892): what it did then
		// is no task stopped short. Done, it waits for review again (above); an explicit owner action still waits for
		// the owner (below); every other outcome leaves the supervisor out of it (#3111, #5732).
		clearSupervisionResumed(ctx, s, t.ID, work, c.Run)
		s.logf("task %s: %s before, more work since judged %s: not told", t.ID, v.State, cmp.Or(c.Verdict, "with an error"))
		return
	}
	if c.Verdict == turns.VerdictNeedsUser {
		// An explicit owner action is deterministic evidence, even when the model call carrying the rest of the
		// judgment failed (#5732). It is not an unjudged stop and must still reach the owner.
		s.logf("task %s: judged %s (%s)", t.ID, cmp.Or(c.Verdict, "unknown"), clip(oneLine(c.Reason), 200))
		return s.noteOwnerWait(ctx, t, work, c.Reason, c.Run)
	}
	clearSupervisionResumed(ctx, s, t.ID, work, c.Run)
	if err != nil {
		s.logf("task %s: judged %s (%s)", t.ID, "error", clip(oneLine(err.Error()), 200))
		detail := taskapp.FormatJudgeErrorDetail(ai.IsNotConfigured(err), errors.Is(err, turns.ErrTaskDoneJudgeExhausted), turns.TaskDoneDeferredRetries)
		g := superviseSignal{Todo: t.ID, Kind: supervisequeue.SigUnjudged, Key: key, Detail: detail, JudgeDown: true}
		g.Machine, g.Session, _ = s.noticeTurnSource(ctx, g)
		s.signalOutageAware(ctx, t, g, err, outageUnjudged)
		return
	}
	s.logf("task %s: judged %s (%s)", t.ID, cmp.Or(c.Verdict, "unknown"), clip(oneLine(c.Reason), 200))
	if c.Verdict == verdictUnsure { // no word on it either way: not "stopped short" (#3111)
		detail := taskapp.FormatJudgeStopDetail(verdictWords[c.Verdict], c.Reason, c.ReasonKey == checkReasonNoReply || len(c.Unlinked) != 0, false, "", "")
		g := superviseSignal{Todo: t.ID, Kind: supervisequeue.SigUnjudged, Key: key, Detail: detail, Unlinked: c.Unlinked}
		g.Machine, g.Session, _ = s.noticeTurnSource(ctx, g)
		s.signalOutageAware(ctx, t, g, nil, outageUnjudged)
		return
	}
	held := c.Verdict == verdictUndelivered && c.Delivery.Held()
	var label, gate string
	if held {
		label, gate = deliveryLabels[c.Delivery.State], c.Delivery.Gate
	}
	detail := taskapp.FormatJudgeStopDetail(verdictWords[c.Verdict], c.Reason, false, held, label, gate)
	g := superviseSignal{Todo: t.ID, Kind: sigIdle, Key: key, Detail: detail, Unfinished: c.Verdict == verdictNotDone && c.ReasonKey == ""}
	g.Machine, g.Session, _ = s.noticeTurnSource(ctx, g)
	s.signal(g)
	return
}

// settleSupervisedExecution moves an open todo's canonical execution back to idle once all linked agents stop.
// It returns true when the stop already belongs to superseded or missing work.
func (s *Service) settleSupervisedExecution(ctx context.Context, id string, run *db.TodoRun) bool {
	st, ok := s.store().(interface {
		SettleTodoWork(context.Context, string, *db.TodoRun) (bool, error)
	})
	if !ok {
		return false
	}
	changed, err := st.SettleTodoWork(ctx, id, run)
	if err != nil {
		if errors.Is(err, db.ErrTodoRunChanged) || errors.Is(err, db.ErrTodoNotFound) {
			return true
		}
		s.logf("task %s: settle execution after judgment: %v", id, err)
		return false
	}
	if changed {
		s.todosChanged(ctx)
	}
	return false
}

// closedSince: task id is closed now (accepted, cancelled, closed by hand), or a review accepted or cancelled it after
// the stretch of work begun at work (terminal task reviews commit the ledger and closure together). A judgment of that
// stretch is moot: it neither changes the ledger nor tells the supervisor (#7539). A task opened again is judged
// again by the work after its reopening, which began after that review.
func (s *Service) closedSince(id string, work time.Time) bool {
	t, ok := s.todoNow(id)
	return !ok || t.DoneAt != nil || reviewClosedSince(t.Supervision, work)
}

// reviewClosedSince: v's latest review accepted or cancelled its task after work.
func reviewClosedSince(v *Supervision, work time.Time) bool {
	if v == nil || len(v.Reviews) == 0 {
		return false
	}
	r := v.Reviews[len(v.Reviews)-1]
	return (r.Verdict == todobook.ReviewAccepted || r.Verdict == todobook.ReviewCancelled) && r.At.After(work)
}

var verdictWords = map[string]string{verdictNotDone: "没做完", verdictWaiting: "在等别人或别的事", turns.VerdictNeedsUser: "要用户决定",
	verdictUnsure: "看不出做没做完", verdictUndelivered: "做完了但还没上线"}

// noteOwnerWait records that the judge found a supervised task's stretch of work stopped on a decision its agent says
// is the owner's, and hands it to the task's supervisor at once. The owner is never pushed from here: an agent asking
// for the user is the supervisor's to weigh (decision rights: only goals, what only the user knows, speaking as them,
// spending, an irreversible step not already agreed, or an action only they can do are the user's). The supervisor
// uses task_review needs_user to create a card and push. Until then the wait blocks acceptance without a badge.
// Resumed work or a subsequent done report after supervisor follow-up can retire the judge's wait.
func (s *Service) noteOwnerWait(ctx context.Context, t Todo, work time.Time, reason string, runs ...*db.TodoRun) bool {
	var run *db.TodoRun
	if len(runs) > 0 {
		run = runs[0]
	}
	g := superviseSignal{Todo: t.ID, Kind: sigIdle, Key: work.UTC().Format(time.RFC3339Nano), Detail: ownerWaitDetail(reason)}
	g.Machine, g.Session, _ = s.noticeTurnSource(ctx, g)
	if directiveAt := s.tasks.turns.DirectiveAt(ctx, turnSaid(g)); !directiveAt.IsZero() && !work.After(directiveAt) {
		return true
	}
	e, ok, _ := s.tasks.turns.Lookup(ctx, t.ID)
	closed, keepAutoHold, untold := false, false, false
	_, changed, err := s.updateSupervisionGuarded(ctx, t.ID, func(current Todo) bool {
		// task_review writes its terminal ledger before closing the todo. Check both at this single write boundary:
		// otherwise a late judgment can recreate Waits after acceptance and then be closed with that wait still live.
		closed = current.DoneAt != nil || reviewClosedSince(current.Supervision, work)
		keepAutoHold = ok && e.State == turns.Done && e.Work.Equal(work) && current.AutomaticReviewFollowsTurn(e.RecoveredEndAt, work)
		return !closed && (current.Supervision.StateOf(current) != todobook.ReviewNeedsUser || !s.accept.DecisionPending(current.ID, taskFacts(current)))
	}, func(v *Supervision) bool {
		if v.State == todobook.ReviewUserCheck || v.Waits != nil && v.Waits.Work.Equal(work) && v.ResumedAt == nil {
			untold = v.State != todobook.ReviewUserCheck && ok && e.State == turns.Done && e.Work.Equal(work) && !(e.Signal != nil && taskapp.TurnSignalMatches(e.Signal.Kind, e.Signal.Key, e.Signal.Recipient, g.Kind, g.Key, g.Recipient, g.To)) // a manager stopped right after saving it
			return false
		}
		v.Waits = &OwnerWait{Work: work.UTC(), At: time.Now().UTC(), Reason: clip(oneLine(reason), 200)}
		v.ResumedAt = nil
		if v.State != todobook.ReviewNeedsUser && !keepAutoHold {
			v.State = ""
			if v.Round > 0 {
				v.State = todobook.ReviewRework
			}
		}
		return true
	}, db.TodoSupervisionGuard{Run: run})
	if err != nil {
		s.logf("task %s: owner wait: %v", t.ID, err)
		return false
	}
	if closed {
		s.logf("task %s: owner wait dropped: its work was reviewed or closed", t.ID)
		return false
	}
	if changed || untold {
		if current, ok := s.todoNow(t.ID); ok && !s.ownerCardSuppressesIdle(current, g) {
			s.signal(g)
		}
	}
	return true
}

// ownerWaitDetail is the supervisor's message for an agent that stopped to ask for the user: the user has not been
// told, and the supervisor decides whether they should be.
func ownerWaitDetail(reason string) string {
	return "要用户决定：" + reason + "；用户还没收到。先查用户说过的话：只有方向目标、只有用户知道的事、以用户名义对外、花钱、" + // i18n-ignore: the supervision message is the assistant's prompt
		"没说过的不可逆操作、只有用户本人能做的事才交用户（task_review needs_user，写明 why_owner）；其余你来定，用 agent_send 告诉它" // i18n-ignore: the supervision message is the assistant's prompt
}

func clearSupervisionResumedWhen(ctx context.Context, s *Service, id string, guard func(Todo) bool, run *db.TodoRun) {
	if _, _, err := s.updateSupervisionGuarded(ctx, id, guard, func(v *Supervision) bool {
		changed := v.ResumedAt != nil
		v.ResumedAt = nil
		return changed
	}, db.TodoSupervisionGuard{Run: run}); err != nil {
		s.logf("task %s: clear resumed mark: %v", id, err)
	}
}

func clearSupervisionResumed(ctx context.Context, s *Service, id string, work time.Time, run *db.TodoRun) {
	clearSupervisionResumedWhen(ctx, s, id, func(cur Todo) bool {
		return cur.DoneAt == nil && cur.Supervision != nil && cur.Supervision.ResumedAt != nil && !reviewClosedSince(cur.Supervision, work) && s.taskWorkCurrent(id, work)
	}, run)
}

func taskWorkingSince(s *Service, id string) time.Time {
	return cmp.Or(taskWorkAt(s, id), time.Now())
}

// checkStaleAccept runs stopped-round reconciliation first, then falls back to resumedReview.
func checkStaleAccept(ctx context.Context, s *Service, tp *Todo, verdict string, allowReconcile bool) (func() bool, error) {
	if verdict != todobook.ReviewAccepted || tp.Supervision == nil || tp.DoneAt != nil {
		return nil, nil
	}
	ctx = roundbind.WithAcceptJudge(ctx)
	uKey, suppressed := s.tasks.turns.Unconfirmed(ctx, tp.ID)
	active, activeDetail := false, ""
	detailErr := func() error {
		if suppressed && tp.Supervision.ResumedAt == nil {
			return taskapp.ResumedWorkErrorWithDetail(tp.ID, cmp.Or(activeDetail, roundbind.UnconfirmedAcceptWaitDetail(nil)))
		}
		return s.resumedAcceptError(ctx, *tp)
	}
	ledgerRefusal := func() error {
		if cur := *tp; cur.Supervision != nil && cur.DoneAt == nil && cur.Supervision.ResumedAt != nil && s.staleAcceptRefusalAtWork(cur.ID, todobook.ReviewAccepted, true, true, cur.Supervision.ResumedAt) != nil {
			return detailErr()
		}
		return nil
	}
	return roundbind.CheckStaleAcceptWithFallback(tp.Supervision.ResumedAt != nil, suppressed, allowReconcile,
		func() bool {
			if !slices.ContainsFunc(tp.Agents, func(a TodoAgent) bool { return a.Active() }) {
				return false
			}
			raw := s.withPersonWait(s.taskAgents(ctx, *tp))
			active, activeDetail = roundbind.HasActiveWorkingAndDetail(s.proveStoppedAgents(ctx, *tp, todobook.CurrentTaskAgents(raw, todobook.SupersededAgents(*tp, raw))))
			return active
		}, func() bool { return confirmUnconfirmedIdle(ctx, s, tp, uKey, allowReconcile) }, func() bool { return tp.Supervision.ResumedAt == nil }, detailErr, ledgerRefusal,
		func() func() bool { c, _ := resumedNoNewWork(ctx, s, *tp); return c },
		func() { *tp = reconcileStoppedResumedForAccept(ctx, s, *tp, false) }, func() { *tp = reconcileStoppedResumedForAccept(ctx, s, *tp, true) },
		func() (func() bool, bool) { return s.resumedReview(ctx, *tp) })
}

func (s *Service) acceptWriteRefusal(t Todo, open bool, at *time.Time, stillStopped func() bool) error {
	_, pending := s.tasks.turns.Unconfirmed(context.Background(), t.ID)
	return roundbind.AcceptWriteRefusal(t.ID, t.DoneAt == nil || open, pending, at, stillStopped, func() error {
		return s.staleAcceptRefusalAtWork(t.ID, todobook.ReviewAccepted, t.DoneAt == nil, open, at)
	})
}

// Revalidate the ledger and working edge at precheck and again under completionMu (#33827).
func (s *Service) staleAcceptRefusalAtWork(id, verdict string, snap, now bool, at *time.Time) error {
	e, ok, _ := s.tasks.turns.Lookup(context.Background(), id)
	closed := ok && (e.State == turns.Done || e.State == turns.Interrupted)
	return taskapp.StaleAcceptRefusalWithRound(id, verdict, snap, now, at, e.Work, closed, e.Judged != nil, s.taskWorkCurrent(id, e.Work))
}

// supervisedWorking: one of supervised task t's agents started a turn: a review waiting is moot (the work goes on),
// and a parked task is parked no longer (someone sent its agent something: it is supervised as before, parked.go).
func (s *Service) supervisedWorking(ctx context.Context, t Todo) {
	s.resetBackgroundBreakerForTodo(t.ID)
	if t.Supervision != nil && t.Supervision.Supervisor != "" {
		s.clearBacklogHintForTask(t.Supervision.Supervisor, t.ID)
	}
	s.autoReviewWorking(ctx, t)
	// Retire the previous stop before any early return or outbox deletion. Exact-key retraction owns every idle form;
	// a later signal-id sweep could erase a newer idle admitted while the old one's final write was in flight.
	if !s.retractSupervisedIdle(ctx, t) {
		s.logf("task %s: could not retire the previous stretch's idle; its durable forms stay for retry", t.ID)
	}
	b := &s.supervise
	b.mu.Lock()
	keys := []string{t.ID + "|" + supervisequeue.SigReview, t.ID + "|" + sigReviewNudge, t.ID + "|" + sigTimedOut, t.ID + "|" + sigEstimateDue, t.ID + "|" + sigOutageRecovery}
	if p := t.Supervision.Parking(); p == nil || p.AgentWait == nil || p.AgentWait.Outcome != agentWaitOutcomeTimeout || !p.DueAt.IsZero() || !p.DueDeliveredAt.IsZero() {
		keys = append(keys, t.ID+"|"+sigParkedDue)
	}
	forgetPendingLocked(s, keys...)
	b.mu.Unlock()
	if t.Supervision != nil && t.Supervision.Investigation != nil {
		if _, _, err := s.updateSupervisionGuarded(ctx, t.ID, func(cur Todo) bool { return cur.DoneAt == nil }, func(v *Supervision) bool {
			if v.Investigation == nil || v.Investigation.Stale || v.Investigation.Version == 0 ||
				v.State == todobook.ReviewUserCheck && v.Investigation.Confirmed == v.Investigation.Version {
				return false
			}
			v.Investigation.Stale = true
			return true
		}); err != nil {
			s.logf("task %s: invalidate investigation review: %v", t.ID, err)
		}
	}
	if t.Supervision == nil || !taskapp.ShouldMarkSupervisionResumed(t.Supervision.State, len(t.Supervision.Reviews), t.Supervision.Waits != nil) {
		s.tasks.turns.MarkRoundStarted(ctx, t.ID, t.Supervision != nil) // a first round gets no resumed mark: the turn ledger keeps its start instead
		return
	}
	ownerWaitEnded, endedPendingReview := false, false
	var endedOwnerWaitKey string
	if _, _, err := s.updateSupervision(ctx, t.ID, func(v *Supervision) bool {
		if p := v.Parking(); p != nil {
			if w := p.AgentWait; w != nil && (w.Outcome != "" && w.WakeSentAt.IsZero() ||
				w.Outcome == agentWaitOutcomeTimeout && p.DueAt.IsZero() && p.DueDeliveredAt.IsZero()) {
				return false
			}
			if p.Evidence != nil && p.Evidence.Kind == "watch" && (p.AgentWait == nil || p.AgentWait.Outcome != agentWaitOutcomeCancelled) {
				return false
			}
		}
		changed, clearWait, endedPending := taskapp.ApplySupervisedWorking(&v.State, v.Round, len(v.Reviews), v.Waits != nil, taskWorkingSince(s, t.ID), &v.ResumedAt)
		if !changed {
			return false
		}
		if clearWait {
			ownerWaitEnded, endedOwnerWaitKey, v.Waits = true, ownerWaitCardlessKey(v.Waits), nil
		}
		// A resumed working round drops the prior quiet declaration.
		v.QuietUntil, v.QuietSince = nil, nil
		endedPendingReview = endedPending
		return true
	}); err != nil {
		s.logf("task %s: supervision: %v", t.ID, err)
	} else {
		// Retire queued cardless claims only after the wait/pending state write succeeds; otherwise a retry stays
		// needed if the old Waits.CardlessToldAt stamp could not be cleared (#12648).
		cardlessID := t.ID + "|" + sigCardlessWait
		b.mu.Lock()
		if p, ok := b.pending[cardlessID]; ok {
			matchesEnded := (endedOwnerWaitKey != "" && p.Key == endedOwnerWaitKey) ||
				(endedPendingReview && !ownerWaitCardlessClaim(p))
			if matchesEnded {
				delete(b.pending, cardlessID)
				s.forgetSupervisePending(cardlessID)
			}
		} else if endedOwnerWaitKey != "" || endedPendingReview {
			s.forgetSupervisePending(cardlessID)
		}
		b.mu.Unlock()
		if ownerWaitEnded {
			s.todoPushOver(t.ID) // the owner wait is over: the next one may ring
		}
	}
}

// notifyTaskFailed pushes a failure notification to the user's phone when a task started from a side conversation
// (neither supervised nor quiet) could not start, so the user is informed with next steps (#5081).
// Muted conversations send nothing; health conversations omit the task title.
func (s *Service) notifyTaskFailed(ctx context.Context, t Todo, machine, reason string) {
	here := s.directionMachine(ctx, s.settings(ctx), t.Origin)
	if here == "" {
		here = machine
	}
	if t.Origin == "" || s.muted(here, t.Origin) {
		return
	}
	l := s.lang(ctx)
	title := i18n.T(l, "assistant-tasks.task_failed_title", i18n.Args{"name": t.Title})
	// the lock screen does not name a task whose push says something sensitive (usage.go, scene 4)
	if space, _ := s.selfSpace(ctx, t.Origin); s.exitPolicy(ctx, t.Title+"\n"+reason, t.Origin, space).Redacts() {
		title = i18n.T(l, "assistant-tasks.task_failed_title_health")
	}
	r := strings.TrimRight(strings.TrimSpace(reason), ".。") // i18n-ignore: trailing full stops trimmed, not text
	body := i18n.T(l, "assistant-tasks.task_failed_body_no_reason")
	if r != "" {
		body = i18n.T(l, "assistant-tasks.task_failed_body", i18n.Args{"reason": r})
	}
	sub := s.machineName(machine)
	if sub == "" {
		sub = "Persona"
	}
	s.push(withCard(ctx, cardTaskFailed), Notification{
		CardID:    taskFailedCardID(t.ID), // started again (reopenFailedTodo): the push leaves the phone
		Subtitle:  sub,
		DeviceID:  here,
		SessionID: t.Origin,
		Title:     title,
		Body:      body,
	})
}
