package assistant

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/supervisequeue"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/task/turns"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

// The deadline follows the most recent input on a current Agent. Read receipts
// and live views belong to the unread and retirement paths.
func (s *Service) taskInputDeadline(ctx context.Context, t Todo) time.Time {
	_ = s.loadTaskActivity(ctx)
	return taskapp.ResultDeadline(t.Agents, taskUserIdle, func(a TodoAgent) (string, string, bool) {
		return a.MachineID, a.SessionID, a.ReleasedAt == nil && a.DismissedAt == nil
	}, s.taskUserActivityAt)
}

func (s *Service) taskResultStillCurrent(t Todo, e turns.TaskTurn) bool {
	d := e.DeferredAction()
	if d == nil || autoDoneSkip(t, e.Work, true, e) != "" || !s.taskWorkCurrent(t.ID, e.Work) {
		return false
	}
	if d.Close {
		return t.Supervision == nil
	}
	v := t.Supervision
	if !resultReviewCurrent(e, v) || v.StateOf(t) == todobook.ReviewUserCheck || v.StateOf(t) == reviewClosing {
		return false
	}
	for _, agent := range t.Agents {
		if agent.MachineID == e.Machine && agent.SessionID == e.Session && agent.ReleasedAt == nil && agent.DismissedAt == nil {
			return true
		}
	}
	return false
}

func resultReviewCurrent(e turns.TaskTurn, v *Supervision) bool {
	if v == nil || !taskapp.ResultReviewMatches(e.DeferredAction(), v.Supervisor, v.Round, v.State == todobook.ReviewPending, v.PendingSince) {
		return false
	}
	review := triageLatestReview(v)
	return review == nil || !review.At.After(e.Judged.At)
}

func (s *Service) taskResultRunCurrent(ctx context.Context, id string, e turns.TaskTurn) (bool, error) {
	if e.Judged.Run == nil {
		return true, nil
	}
	run, err := s.readTodoRun(ctx, id)
	return err == nil && run != nil && *run == *e.Judged.Run, err
}

func (s *Service) taskResultReport(ctx context.Context, t Todo) *assistantwire.TaskResultReport {
	if t.DoneAt != nil || t.Supervision == nil || t.Origin == "" {
		return nil
	}
	e, loaded := s.tasks.turns.ResultTurn(ctx, t.ID)
	if !loaded {
		rejectTodoListCache(ctx)
	}
	if !loaded || !s.taskResultStillCurrent(t, e) || !s.supervisionAllowed(ctx, superviseSignal{Kind: supervisequeue.SigReview}) ||
		s.reporterStopped(ctx, t.Origin) {
		return nil
	}
	if current, err := s.taskResultRunCurrent(ctx, t.ID, e); !current {
		if err != nil {
			rejectTodoListCache(ctx)
		}
		return nil
	}
	return taskapp.DescribeResult(s.lang(ctx), e.DeferredAction())
}

// Recovery has already matched the current end of the turn. Manual releases also
// come here, after checking that the Agent is stopped. Both use the same ledger
// receipt and normal supervisor routing, under the lock used for new work.
func (s *Service) resumeDeferredTaskAction(ctx context.Context, t Todo, expected turns.TaskTurn) bool {
	var closed time.Time // the close stored as the review is released (roundClosed): its round is marked past the lock
	defer markClosed(ctx, s, t.ID, &closed)
	s.tasks.completionMu.Lock()
	defer s.tasks.completionMu.Unlock()
	e, ok, _ := s.tasks.turns.Lookup(ctx, t.ID)
	if !ok || e.DeferredAction() == nil || !e.Work.Equal(expected.Work) || e.DeferredAction().ResultID != expected.DeferredAction().ResultID ||
		e.DeferredAction().Attempt != expected.DeferredAction().Attempt {
		return true
	}
	t, ok = s.todoNow(t.ID)
	if !ok || !s.taskResultStillCurrent(t, e) {
		return true
	}
	if current, err := s.taskResultRunCurrent(ctx, t.ID, e); err != nil || !current {
		return err == nil
	} else if s.tasks.judging.Stopped() {
		return false // stopped for good while the run was read: the next service releases it (stopTasks)
	}
	d := *e.DeferredAction()
	if e.Signal != nil || d.Outcome != assistantwire.TaskResultPending {
		return true // the durable review signal or its final outcome owns delivery
	}
	if !d.Released {
		if until := s.taskInputDeadline(ctx, t); until.After(d.DeferUntil) {
			d.DeferUntil = until
		}
		d.Released = !s.taskActivityNow().Before(d.DeferUntil)
		if d != *e.DeferredAction() {
			var err error
			e, err = s.tasks.turns.ReplaceDeferred(ctx, t.ID, e, d, false)
			if err != nil {
				return false
			}
		}
		if !d.Released {
			return false
		}
	}
	j := e.Judged
	c := j.Check
	c.Run, c.ReasonKey, c.Unlinked = j.Run, j.ReasonKey, j.Unlinked
	if !d.ReviewSince.IsZero() {
		// This round was already closed and judged. Retry only the review
		// handback, never the work, automatic review or acceptance.
		s.signal(superviseSignal{Todo: t.ID, Kind: supervisequeue.SigReview, Key: reviewKey(t.Supervision), Detail: c.Reason})
		now, _, _ := s.tasks.turns.Lookup(ctx, t.ID)
		return now.Work.Equal(e.Work) && now.Signal != nil && taskapp.TurnSignalMatches(now.Signal.Kind, now.Signal.Key, now.Signal.Recipient, supervisequeue.SigReview, taskapp.ResultSignalKey(&d), "", d.Parent)
	}
	if d.Close {
		reason := c.Reason
		if reason == "" {
			reason = models.Mc(s.lang(ctx), doneReasonFallback)
		}
		closed, err := s.autoDoneTodo(ctx, t.ID, reason, e.Work, c.Run)
		if closed {
			s.taskClosedReport(t, reason)
		}
		return err == nil
	}
	// The round closes now, stored before the review is asked for: after a link written again while the review waited
	// (it carried a start read before), before a rework of the review (it opens the next round). Not stored: not asked.
	if closed, ok = s.tasks.turns.RoundClosed(ctx, t.ID, time.Now().UTC()); !ok {
		closed = time.Time{}
		return false
	}
	s.superviseJudged(ctx, t, e.Work, c, nil)
	s.todosChanged(ctx)
	now, _, _ := s.tasks.turns.Lookup(ctx, t.ID)
	// An independent review can take ownership before the parent is woken.
	latest, _ := s.todoNow(t.ID)
	a := latest.Supervision
	return now.Signal != nil || a != nil && a.AutoReview != nil && a.AutoReview.Work == e.Work.UTC().Format(time.RFC3339Nano)
}

func (s *Service) requestTaskResult(ctx context.Context, id string, resultID assistantwire.TaskResultID) (*assistantwire.TaskResultReport, error) {
	s.tasks.completionMu.Lock()
	defer s.tasks.completionMu.Unlock()
	t, ok := s.todoNow(id)
	if !ok {
		return nil, db.ErrTodoNotFound
	}
	e, ok, _ := s.tasks.turns.Lookup(ctx, id)
	d := e.DeferredAction()
	if !ok || d == nil || d.ResultID == "" || d.ResultID != resultID || !s.taskResultStillCurrent(t, e) ||
		!s.supervisionAllowed(ctx, superviseSignal{Kind: supervisequeue.SigReview}) || s.reporterStopped(ctx, t.Origin) {
		return nil, taskapp.ErrTaskResultChanged
	}
	if current, err := s.taskResultRunCurrent(ctx, id, e); err != nil {
		return nil, err
	} else if !current {
		return nil, taskapp.ErrTaskResultChanged
	}
	report := taskapp.DescribeResult(s.lang(ctx), e.DeferredAction())
	if !report.CanSend {
		return report, nil // repeated clicks and the automatic expiry share this delivery
	}
	next, retry := taskapp.ReleaseResult(d)
	e, err := s.tasks.turns.ReplaceDeferred(ctx, id, e, next, retry)
	if err != nil {
		return nil, err
	}
	s.todosChanged(ctx)
	// The drain waits for the release; a service stopped for good leaves it to the next one (resumeTurn), and its
	// context ends with the stop (stopTasks): the owner's choice above is written, nothing is released after it.
	s.tasks.judging.Go(context.WithoutCancel(ctx), id, func(ctx context.Context) {
		send, cancel := context.WithTimeout(ctx, taskDoneTimeout)
		defer cancel()
		if s.taskCompletionCurrent(send, t, e.Work) && !s.tasks.judging.Stopped() {
			s.resumeDeferredTaskAction(send, t, e)
		}
	})
	return taskapp.DescribeResult(s.lang(ctx), e.DeferredAction()), nil
}

func (s *Service) taskResultRoutes() {
	c := taskRoutesOf(s)
	c.HandleWave0S1("POST /api/v1/todos/{id}/send-result", c.ResultHandler(s.tasks.judging.Track, s.requestTaskResult))
}

func (s *Service) taskResultReviewSignal(ctx context.Context, g superviseSignal) (superviseSignal, bool) {
	if g.Kind != supervisequeue.SigReview || g.Recipient != "" || g.externalPRReview() || !g.Rewound.IsZero() {
		return g, true
	}
	t, ok := s.todoNow(g.Todo)
	if !ok || t.Supervision == nil {
		return g, true
	}
	e, loaded := s.tasks.turns.ResultTurn(ctx, g.Todo)
	if !loaded {
		return g, false // a retry can read the durable result and preserve its identity
	}
	d := e.DeferredAction()
	if d == nil || d.ResultID == "" || !resultReviewCurrent(e, t.Supervision) {
		return g, true
	}
	if !d.Released || d.Outcome != assistantwire.TaskResultPending {
		return g, false
	}
	g.Key, g.TaskResultID, g.To = taskapp.ResultSignalKey(d), string(d.ResultID), d.Parent
	return g, true
}

func (g superviseSignal) ordinaryTaskReview() bool {
	return g.Kind == supervisequeue.SigReview && g.Recipient == "" && g.Rewound.IsZero() && !g.ParkWake && !g.Handoff && !g.externalPRReview()
}

func (s *Service) taskResultSignalCurrent(ctx context.Context, g superviseSignal) (bool, error) {
	t, ok := s.todoNow(g.Todo)
	if !ok {
		return false, nil
	}
	e, loaded := s.tasks.turns.ResultTurn(ctx, t.ID)
	if !loaded {
		return false, errors.New("the task turn ledger is unavailable")
	}
	d := e.DeferredAction()
	if g.TaskResultID == "" {
		// A crash after recording a refusal can leave the original digest
		// in the outbox. Only the explicit retry can now send this review.
		return d == nil || d.ReviewSince.IsZero() || !resultReviewCurrent(e, t.Supervision), nil
	}
	if d == nil || string(d.ResultID) != g.TaskResultID || taskapp.ResultSignalKey(d) != g.Key ||
		d.Outcome != assistantwire.TaskResultPending || !s.taskResultStillCurrent(t, e) {
		return false, nil
	}
	return s.taskResultRunCurrent(ctx, t.ID, e)
}

func (s *Service) markTaskResultOutcome(ctx context.Context, signals []superviseSignal, outcome assistantwire.TaskResultState) {
	s.recordTaskResultOutcome(ctx, signals, outcome, "")
}

func (s *Service) saveReviewRefusal(ctx context.Context, to string, msg relayMsg, outcome assistantwire.TaskResultState) bool {
	signals, ok := decodeDigestSignals(msg.Signals)
	if !ok {
		return true // legacy unstructured supervision has no result identity
	}
	ctx, cancel := context.WithTimeout(ctx, relayWriteTimeout)
	defer cancel()
	return s.ensureTodosLoaded(ctx) == nil && s.recordTaskResultOutcome(ctx, signals, outcome, to)
}

// A normal review has no deferred result. Only promote its exact, still-current
// turn on a model refusal. Other signals in the digest have their own owners.
func (s *Service) refusedReviewResult(g superviseSignal, e turns.TaskTurn, to string) (assistantwire.DeferredTaskAction, bool) {
	if to == "" || !g.ordinaryTaskReview() ||
		e.State != turns.Done || e.Judged == nil || e.Judged.Check.Verdict != verdictDone ||
		e.Signal == nil || !taskapp.TurnSignalMatches(e.Signal.Kind, e.Signal.Key, e.Signal.Recipient, g.Kind, g.Key, g.Recipient, g.To) || e.DeferredAction() != nil {
		return assistantwire.DeferredTaskAction{}, false
	}
	t, ok := s.todoNow(g.Todo)
	v := t.Supervision
	if !ok || v == nil || v.Supervisor != to || v.PendingSince == nil || v.StateOf(t) != todobook.ReviewPending ||
		(g.Key != reviewKey(v) && g.Key != taskapp.OrdinaryReviewKey(*v.PendingSince)) || v.HandoffResult() != nil {
		return assistantwire.DeferredTaskAction{}, false
	}
	d := assistantwire.DeferredTaskAction{Parent: to, Round: v.Round, ResultID: assistantwire.TaskResultID(randomHex(12)), Released: true,
		ReviewSince: v.PendingSince.UTC().Truncate(time.Microsecond)}
	j := *e.Judged
	j.Deferred, e.Judged = &d, &j
	return d, s.taskResultStillCurrent(t, e)
}

func (s *Service) recordTaskResultOutcome(ctx context.Context, signals []superviseSignal, outcome assistantwire.TaskResultState, refusedTo string) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), relayWriteTimeout)
	defer cancel()
	for _, g := range signals {
		if g.TaskResultID == "" && (refusedTo == "" || !g.ordinaryTaskReview()) {
			continue
		}
		changed, err := taskapp.RecordResultOutcome(ctx, g.Todo, assistantwire.TaskResultID(g.TaskResultID), g.Key, outcome, refusedTo != "", s.tasks.turns.ResultTurn,
			func(e turns.TaskTurn) *assistantwire.DeferredTaskAction {
				if g.TaskResultID != "" {
					return e.DeferredAction()
				}
				d, ok := s.refusedReviewResult(g, e, refusedTo)
				if !ok {
					return nil
				}
				return &d
			}, s.tasks.turns.ReplaceDeferred)
		if err != nil {
			s.logf("task %s: save result outcome: %v", g.Todo, err)
			return false
		}
		if changed {
			s.todosChanged(ctx)
		}
	}
	return true
}

func (s *Service) markRelayTaskResultOutcome(ctx context.Context, msg relayMsg, outcome assistantwire.TaskResultState) {
	if signals, ok := decodeDigestSignals(msg.Signals); ok {
		s.markTaskResultOutcome(ctx, signals, outcome)
	}
}
