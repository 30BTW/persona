package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/codereview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/wireids"
)

// ---- result cards and recovery ----

func sessionReviewInteraction(e sessionReview) proto.Interaction {
	created := e.StartedAt
	if e.EndedAt != nil {
		created = *e.EndedAt
	}
	return codereview.BuildInteraction(assistantwire.SessionReviewCardInput{
		ID:                wireids.InteractionID(e.ID),
		MachineID:         wireids.MachineID(e.MachineID),
		SessionID:         wireids.SessionID(e.SessionID),
		ReviewerSessionID: wireids.SessionID(e.ReviewerID),
		SessionTitle:      e.SessionTitle,
		Cwd:               e.Cwd,
		Launcher:          e.Launcher,
		Model:             e.Model,
		Language:          e.Language,
		Findings:          e.Findings,
		FindingsCount:     e.FindingsCount,
		BlockingCount:     e.BlockingCount,
		CreatedAt:         created,
	})
}

func collectPendingReviewCards(reviews []sessionReview, kept []proto.Interaction, seen map[string]bool) []proto.Interaction {
	now := time.Now()
	for _, e := range reviews {
		if seen[e.ID] || e.State != sessionReviewPending || e.Findings == "" {
			continue
		}
		if ix := sessionReviewInteraction(e); now.Before(ix.ExpiresAt) {
			kept = append(kept, ix)
		}
	}
	sort.Slice(kept, func(i, j int) bool { return kept[i].CreatedAt.Before(kept[j].CreatedAt) })
	return kept
}

func (s *Service) sessionReviewInteractions(ctx context.Context) ([]proto.Interaction, bool) {
	reviews, err := s.sessionReviewRecords(ctx)
	if err != nil {
		// Keep the cards already published rather than withdrawing a finished result during a store outage.
		s.fleet.mu.Lock()
		var kept []proto.Interaction
		seen := map[string]bool{}
		for _, p := range s.fleet.interactions {
			if p.ix.ToolName == sessionReviewTool {
				kept = append(kept, p.ix)
				seen[p.ix.ID] = true
			}
		}
		s.fleet.mu.Unlock()
		return collectPendingReviewCards(reviews, kept, seen), errors.Is(err, errSessionReviewStore)
	}
	return collectPendingReviewCards(reviews, nil, nil), true
}

func (s *Service) applySessionReviewResult(ctx context.Context, e sessionReview, res assistantwire.CodeReviewResult) {
	if strings.TrimSpace(res.Reply) != "" && res.FailureText == "" && res.Cancelled == "" {
		s.finishSessionReview(ctx, e, res.Reply)
		return
	}
	why := cmp.Or(res.FailureText, res.Cancelled, "failed")
	s.failSessionReview(ctx, e, why)
}

func (s *Service) followSessionReviewFlight(e sessionReview, fl *codereview.Flight) {
	<-fl.Done()
	s.applySessionReviewResult(context.Background(), e, fl.Result())
}

func (s *Service) sessionReviewTurnEnded(ctx context.Context, machine, sid string) {
	reviews, err := s.sessionReviewRecords(ctx)
	if err != nil {
		return
	}
	var run sessionReview
	for _, e := range reviews {
		if e.State == sessionReviewRunning && e.MachineID == machine && e.ReviewerID == sid {
			run = e
			break
		}
	}
	if run.ID == "" {
		return
	}
	b := &s.sessionReviews
	b.mu.Lock()
	if b.taking == nil {
		b.taking = map[string]bool{}
	}
	if b.taking[run.ID] {
		b.mu.Unlock()
		return
	}
	b.taking[run.ID] = true
	b.mu.Unlock()
	defer func() {
		b.mu.Lock()
		delete(b.taking, run.ID)
		b.mu.Unlock()
	}()
	coord := s.codeReviewCoord()
	if res, done := coord.FlightResult(run.ID); done {
		s.applySessionReviewResult(ctx, run, res)
		return
	}
	if s.hasPendingSessionInteraction(machine, sid) {
		return
	}
	if c, ok := s.session(ctx, machine, sid); ok && s.isHiddenReviewerBlocked(machine, sid, c) {
		return
	}
	reply, usage, readOK := coord.ReadReplyAndBudget(ctx, s.codeReviewHost(), machine, sid)
	if !readOK || strings.TrimSpace(reply) == "" {
		if res, done := coord.FlightResult(run.ID); done {
			s.applySessionReviewResult(ctx, run, res)
			return
		}
	}
	if readOK {
		if breached, _, _, code := codereview.EvalBudgetBreach(run.StartedAt, time.Now().UTC(), usage, codereview.BudgetLimits(s.reviewConfig(ctx))); breached {
			s.failSessionReview(ctx, run, code)
			return
		}
	}
	if strings.TrimSpace(reply) == "" {
		s.failSessionReview(ctx, run, "empty_answer")
		return
	}
	s.finishSessionReview(ctx, run, reply)
}

func (s *Service) completeSessionReviewFlight(ctx context.Context, run sessionReview, res assistantwire.CodeReviewResult) {
	attempted, cleaned := s.codeReviewCoord().CompleteAndClean(ctx, s.codeReviewHost(), run.ID, run.MachineID, run.ReviewerID, run.Worktree, res)
	if cleaned {
		now := time.Now().UTC()
		_ = s.mutateSessionReview(context.Background(), run.ID, func(v *sessionReview) error {
			v.CleanedAt = &now
			return nil
		})
		return
	}
	if !attempted {
		s.cleanSessionReview(ctx, run)
	}
}

func (s *Service) failSessionReview(ctx context.Context, run sessionReview, why string) {
	now := time.Now().UTC()
	changed := false
	_ = s.mutateSessionReview(ctx, run.ID, func(e *sessionReview) error {
		if e.State != sessionReviewRunning {
			return nil
		}
		e.State, e.Error, e.EndedAt, changed = sessionReviewFailed, why, &now, true
		run = *e
		return nil
	})
	if changed {
		s.publishSoon()
		out := assistantwire.AutoReviewOutcomeFailed
		if why == "timeout" {
			out = assistantwire.AutoReviewOutcomeTimedOut
		} else if why == "budget_exceeded" {
			out = assistantwire.AutoReviewOutcomeBudgetExceeded
		}
		usage := s.codeReviewCoord().Budgets().Usage(run.MachineID, run.ReviewerID)
		s.completeSessionReviewFlight(ctx, run, assistantwire.CodeReviewResult{
			FailureText: why, Outcome: out, Turns: usage.Turns, ToolCalls: usage.ToolCalls,
		})
	}
}

func (s *Service) finishSessionReview(ctx context.Context, run sessionReview, reply string) {
	findings, count, blocking, marked := codereview.ParseFindings(reply)
	if !marked || strings.TrimSpace(findings) == "" {
		s.failSessionReview(ctx, run, "missing_findings_marker")
		return
	}
	findings = clipMiddle(strings.TrimSpace(findings), codereview.FindingMaxRunes)
	now := time.Now().UTC()
	changed := false
	err := s.changeSessionReviews(ctx, func(doc *sessionReviewDocument) error {
		for i := range doc.Reviews {
			e := &doc.Reviews[i]
			if e.ID != run.ID {
				continue
			}
			if e.State != sessionReviewRunning {
				return nil
			}
			e.State, e.Findings, e.FindingsCount, e.BlockingCount, e.EndedAt, e.Error = sessionReviewPending, findings, &count, &blocking, &now, ""
			run, changed = *e, true
		}
		if changed {
			for i := range doc.Reviews {
				e := &doc.Reviews[i]
				if e.ID != run.ID && e.MachineID == run.MachineID && e.SessionID == run.SessionID && e.State == sessionReviewPending {
					e.State, e.ResolvedAt = sessionReviewReplaced, &now
				}
			}
		}
		return nil
	})
	if err != nil {
		s.logf("session review %s: finish: %v", run.ID, err)
		return
	}
	if changed {
		s.publishSoon()
		usage := s.codeReviewCoord().Budgets().Usage(run.MachineID, run.ReviewerID)
		s.completeSessionReviewFlight(ctx, run, assistantwire.CodeReviewResult{
			Reply: reply, Turns: usage.Turns, ToolCalls: usage.ToolCalls,
		})
	}
}

func (s *Service) sessionReviewTick(ctx context.Context, now time.Time) {
	reviews, err := s.sessionReviewRecords(ctx)
	if err != nil {
		return
	}
	coord, host := s.codeReviewCoord(), s.codeReviewHost()
	limits := codereview.BudgetLimits(s.reviewConfig(ctx))
	for _, e := range reviews {
		switch e.State {
		case sessionReviewRunning:
			if res, done := coord.FlightResult(e.ID); done {
				s.applySessionReviewResult(ctx, e, res)
				continue
			}
			switch {
			case now.Sub(e.StartedAt) > limits.MaxDuration:
				s.failSessionReview(ctx, e, "timeout")
			case e.ReviewerID != "":
				c, ok := s.session(ctx, e.MachineID, e.ReviewerID)
				if !ok || c.Starting {
					continue
				}
				if c.Status == proto.StatusWorking {
					if usage, readOK := coord.SampleBudget(ctx, host, e.MachineID, e.ReviewerID); readOK {
						if breached, _, _, code := codereview.EvalBudgetBreach(e.StartedAt, now, usage, limits); breached {
							s.failSessionReview(ctx, e, code)
						}
					}
					continue
				}
				reply, usage, readOK := coord.ReadReplyAndBudget(ctx, host, e.MachineID, e.ReviewerID)
				if !readOK {
					continue
				}
				if breached, _, _, code := codereview.EvalBudgetBreach(e.StartedAt, now, usage, limits); breached {
					s.failSessionReview(ctx, e, code)
					continue
				}
				if reply != "" {
					s.finishSessionReview(ctx, e, reply)
				}
			}
		case sessionReviewPending:
			if !now.Before(sessionReviewInteraction(e).ExpiresAt) {
				_ = s.mutateSessionReview(ctx, e.ID, func(v *sessionReview) error {
					if v.State == sessionReviewPending {
						v.State, v.ResolvedAt = sessionReviewExpired, &now
					}
					return nil
				})
				s.publishSoon()
			}
		}
		if e.State != sessionReviewRunning && e.CleanedAt == nil {
			s.cleanSessionReview(ctx, e)
		}
	}
}

// ---- Send / Dismiss ----

func (s *Service) sessionReviewPossible(id string) bool {
	if ix, ok := s.pendingIx(id); ok {
		return ix.ToolName == sessionReviewTool
	}
	return strings.HasPrefix(id, sessionReviewPrefix)
}

func (s *Service) sessionReviewForAnswer(ctx context.Context, id string) (sessionReview, proto.Interaction, error) {
	reviews, err := s.sessionReviewRecords(ctx)
	if err != nil {
		return sessionReview{}, proto.Interaction{}, err
	}
	e, ok := sessionReviewByID(reviews, id)
	if !ok {
		return sessionReview{}, proto.Interaction{}, errGone(id)
	}
	return e, sessionReviewInteraction(e), nil
}

func (s *Service) startListedReviewWaiter(ctx context.Context, id string) (*askedOne, error) {
	s.pubMu.Lock()
	defer s.pubMu.Unlock()
	e, ix, err := s.sessionReviewForAnswer(ctx, id)
	if err != nil {
		return nil, err
	}
	if e.State != sessionReviewPending || !time.Now().Before(ix.ExpiresAt) {
		return nil, errGone(id)
	}
	s.reconcilePhoneAsks([]proto.Interaction{ix}, func(string) bool { return false })
	s.fleet.askMu.Lock()
	defer s.fleet.askMu.Unlock()
	q := s.fleet.asked[id]
	if q == nil || q.ready == nil {
		return nil, errGone(id)
	}
	return q, nil
}

func (s *Service) readySessionReview(ctx context.Context, id string) (sessionReview, error) {
	q, err := s.startListedReviewWaiter(ctx, id)
	if err != nil {
		return sessionReview{}, err
	}
	select {
	case <-ctx.Done():
		return sessionReview{}, ctx.Err()
	case <-q.ready:
	}
	if q.registrationErr != nil {
		return sessionReview{}, q.registrationErr
	}
	e, ix, err := s.sessionReviewForAnswer(ctx, id)
	if err != nil {
		return sessionReview{}, err
	}
	if _, ok := s.pendingIx(id); !ok || e.State != sessionReviewPending || !time.Now().Before(ix.ExpiresAt) {
		return sessionReview{}, errGone(id)
	}
	return e, nil
}

// prepareSessionReviewAnswer validates r against pending review id, ensures registration when requested, and delivers
// findings once before resolution. Returns (mine, pending, review, action, err).
func (s *Service) prepareSessionReviewAnswer(ctx context.Context, id string, r proto.Resolution, ensureReady bool) (bool, bool, sessionReview, string, error) {
	if !s.sessionReviewPossible(id) {
		return false, false, sessionReview{}, "", nil
	}
	e, ix, err := s.sessionReviewForAnswer(ctx, id)
	if err != nil {
		var re *rpc.Error
		if errors.As(err, &re) && re.Code == CodeGone {
			return false, false, sessionReview{}, "", nil
		}
		return true, false, sessionReview{}, "", err
	}
	if e.State != sessionReviewPending {
		return true, false, e, "", nil
	}
	if r.EditedText != "" {
		return true, true, e, "", errInvalidEditedAnswer
	}
	if r.SelectedSender != "" {
		return true, true, e, "", errInvalidSenderSelection
	}
	action := codereview.ClassifyAnswer(ix, r)
	if action == "" {
		return true, true, e, "", &rpc.Error{Code: "bad_request", Message: "a review card takes Send to agent or Dismiss"}
	}
	if ensureReady {
		if _, registered := s.pendingIx(id); !registered {
			if e, err = s.readySessionReview(ctx, id); err != nil {
				return true, true, e, "", err
			}
		}
	}
	if action == sessionReviewAnswerSend && e.Delivery != sessionReviewDeliverySent {
		if err := s.deliverSessionReview(ctx, &e); err != nil {
			return true, true, e, "", &rpc.Error{Code: "session_review_send_failed", Message: codereview.T(s.lang(ctx), "send_failed", i18n.Args{"error": err.Error()})}
		}
	}
	return true, true, e, action, nil
}

// sessionReviewResolve makes an app's answer synchronous. Send happens before the card is claimed: a failure keeps the
// same card and no outcome. A durable delivery marker and client_msg_id make a later retry safe after any uncertain step.
func (s *Service) sessionReviewResolve(ctx context.Context, id string, r proto.Resolution, approver *assistantwire.HandoffApprover) (bool, error) {
	mine, pending, e, action, err := s.prepareSessionReviewAnswer(ctx, id, r, true)
	if !mine || err != nil {
		return mine, err
	}
	if !pending {
		return true, s.resolveAnswer(ctx, id, r, true, nil, approver)
	}
	if err := s.resolveAnswer(ctx, id, r, true, nil, approver); err != nil {
		return true, err
	}
	return true, s.finishSessionReviewAnswer(ctx, e, action)
}

// sessionReviewAction handles the manager.action replay after the ordinary card queue resolves. Delivery is idempotent.
func (s *Service) sessionReviewAction(ctx context.Context, id string, r proto.Resolution) (bool, error) {
	mine, pending, e, action, err := s.prepareSessionReviewAnswer(ctx, id, r, false)
	if !mine || err != nil || !pending {
		return mine, err
	}
	return true, s.finishSessionReviewAnswer(ctx, e, action)
}

func (s *Service) deliverSessionReview(ctx context.Context, e *sessionReview) error {
	mode := e.AnswerMode
	if mode == "" {
		c, ok := s.session(ctx, e.MachineID, e.SessionID)
		if !ok {
			return errors.New("the source Agent session is unavailable")
		}
		mode = sessionReviewAnswerSend
		if stoppedAgent(c) {
			mode = sessionReviewAnswerResume
		}
		if err := s.mutateSessionReview(ctx, e.ID, func(v *sessionReview) error {
			if v.State != sessionReviewPending {
				return errGone(v.ID)
			}
			v.AnswerMode, e.AnswerMode = mode, mode
			return nil
		}); err != nil {
			return err
		}
	}
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sessionReviewSendWait)
	defer cancel()
	var err error
	sendParams := map[string]any{"session_id": e.SessionID, "text": e.Findings, "client_msg_id": e.ID}
	switch mode {
	case sessionReviewAnswerResume:
		if err = s.call(sctx, e.MachineID, DeviceSessionStart, map[string]any{"resume_session_id": e.SessionID}, nil); err == nil {
			err = s.call(sctx, e.MachineID, DeviceSessionSendOnce, sendParams, nil)
		}
	case sessionReviewAnswerSend:
		err = s.call(sctx, e.MachineID, DeviceSessionSendOnce, sendParams, nil)
	default:
		err = fmt.Errorf("unknown review answer mode %q", mode)
	}
	if err != nil {
		return err
	}
	return s.mutateSessionReview(context.Background(), e.ID, func(v *sessionReview) error {
		if v.State != sessionReviewPending {
			return errGone(v.ID)
		}
		v.Delivery, e.Delivery = sessionReviewDeliverySent, sessionReviewDeliverySent
		return nil
	})
}

func (s *Service) finishSessionReviewAnswer(ctx context.Context, e sessionReview, action string) error {
	now := time.Now().UTC()
	state := sessionReviewDismissed
	if action == sessionReviewAnswerSend {
		state = sessionReviewSent
	}
	if err := s.mutateSessionReview(ctx, e.ID, func(v *sessionReview) error {
		if v.State != sessionReviewPending {
			return nil
		}
		v.State, v.ResolvedAt = state, &now
		return nil
	}); err != nil {
		if !errors.Is(err, errSessionReviewConflict) {
			return err
		}
		winner, _, readErr := s.sessionReviewForAnswer(ctx, e.ID)
		if readErr != nil {
			return readErr
		}
		if winner.MachineID != e.MachineID || winner.SessionID != e.SessionID || winner.State != state ||
			(state == sessionReviewSent && winner.Delivery != sessionReviewDeliverySent) {
			return err
		}
	}
	s.publishSoon()
	return nil
}
