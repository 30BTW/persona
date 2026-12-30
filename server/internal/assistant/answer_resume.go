package assistant

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/rolepipeline"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

var errOwnerAnswerActiveAgent = errors.New("another Agent is already active on this task")

// resumeForOwnerAnswer tries the task's stopped Agent before an explicit owner answer is handed to its supervisor.
// The second result says the answer was written to the task feed after a successful resume. A returned error may be
// uncertain; the router then stops rather than risking a second start or a successor.
func (s *Service) resumeForOwnerAnswer(ctx context.Context, t Todo, c proto.Session, text string,
	guard func(Todo) bool, answer *ownerDecisionAnswer) (item assistantwire.FeedItem, delivered bool, err error) {
	link, ok := ownerAnswerLink(t, c)
	if !ok {
		return assistantwire.FeedItem{}, false, agentUnavailable("assistant-tasks.route_no_agent")
	}
	// The listed row may use a companion id while the task link keeps the pane/placeholder id. The node resolves
	// that alias on session.start; keeping the stored id also makes supervision lookup and rollback exact.
	entity := agentdelivery.DecisionEntity(c)
	c = agentdelivery.PinDecisionSession(c, link.SessionID)
	ctx = s.withDecisionLink(ctx, t.ID, c, link)
	_, _, replyDigest := taskapp.DecisionReplyImagesFromContext(ctx)
	msgKey := ""
	if at, ok := taskDecisionSend(ctx); ok {
		msgKey = taskapp.DecisionSendClientMsgIDWithImages(t.ID, at, c.SessionID, text, replyDigest)
	}
	preflight := func(cause error) (assistantwire.FeedItem, bool, error) {
		if msgKey != "" && answerResumeCanTakeOver(cause) {
			if saveErr := agentdelivery.RefuseDecisionResume(ctx, c.MachineID, c.SessionID, entity, msgKey); saveErr != nil {
				return assistantwire.FeedItem{}, false, saveErr
			}
		}
		return assistantwire.FeedItem{}, false, cause
	}
	answer.guard = func() error { return s.checkAnswerResumeGuard(t.ID, guard) }
	if err := answer.guard(); err != nil {
		return assistantwire.FeedItem{}, false, err
	}
	am, ok := s.device(ctx, c.MachineID)
	if !ok || !am.Reachable {
		return preflight(agentUnavailable("assistant-tasks.route_offline"))
	}
	if current, ok := s.todoNow(t.ID); ok {
		if active := s.otherRunningOwnerAnswerAgent(ctx, current, c); active != nil {
			return assistantwire.FeedItem{}, false, agentdelivery.MarkResumePreflight(fmt.Errorf("%w: %s/%s", errOwnerAnswerActiveAgent,
				active.MachineID, active.SessionID))
		}
	}
	relinkedAt, relinked, linkErr := agentdelivery.EnsureOwnerAnswerLink(ctx, t.ID, c.MachineID, c.SessionID, entity, msgKey, link.LinkedAt, link.ReleasedAt,
		agentdelivery.DecisionEntityAddresses(s.decisionRecipientSessions(ctx, am.ID), am.ID, c.SessionID, entity, c.Aliases()...),
		func(addr string) (string, bool) {
			cur, ok := s.todos.activeTodo([2]string{am.ID, addr})
			return cur.ID, ok
		},
		func() error { return s.verifyOwnerAnswerRelinkLocked(ctx, t.ID, c, entity, link) },
		func() bool { return s.verifyDecisionEntityOwned(ctx, t.ID, c, entity, link.LinkedAt) },
		func(at time.Time) (time.Time, error) { return s.relinkAgentForOwnerAnswer(ctx, t, c, link, entity, at) },
		func(otherID string) error {
			return fmt.Errorf("%s is already active on another open task %s", agentLabel(c), otherID)
		})
	if linkErr != nil {
		return preflight(linkErr)
	}
	if relinked {
		link.LinkedAt, link.ReleasedAt = relinkedAt, nil
		ctx = agentdelivery.WithTemporaryDecisionLink(s.withDecisionLink(ctx, t.ID, c, link), relinkedAt)
		defer func() {
			if err != nil && !answer.startSucceeded && !answerResumeUncertain(err) &&
				!agentdelivery.DecisionProbeRetainsLink(ctx, relinkedAt, err, acceptance.ErrRoundOver) {
				_ = s.rollbackResumeTodo(context.WithoutCancel(ctx), t.ID, am.ID, c.SessionID, relinkedAt)
			}
		}()
	}
	why := i18n.T(s.lang(ctx), "assistant-tasks.answer_resume_why")
	if err := s.resumeAllowed(ctx, t.Origin, am, c, why, nil, resumeReview{}); err != nil {
		return preflight(agentdelivery.MarkResumePreflight(err))
	}
	params := map[string]any{"session_id": c.SessionID, "text": text}
	told, _ := taskapp.ApplyReplyImagesToParams(ctx, params, text, decisionTextMax)
	if msgKey != "" {
		if err := agentdelivery.PrepareDecisionResume(ctx, c.MachineID, c.SessionID, entity, msgKey); err != nil {
			return assistantwire.FeedItem{}, false, err
		}
		params["client_msg_id"] = msgKey
	}
	if (entity != c.SessionID || agentdelivery.IsAGYDecisionAddress(c.SessionID)) && agentdelivery.HasDecisionProbe(ctx) {
		answer.guard = func() error {
			return agentdelivery.CheckDecisionEntityGuard(ctx, c.MachineID, c.SessionID, entity,
				func() bool { return s.verifyDecisionEntityOwned(ctx, t.ID, c, entity, link.LinkedAt) },
				s.decisionRecipientSessions, func() error { return s.checkAnswerResumeGuard(t.ID, guard) })
		}
	}
	if err := answer.guard(); err != nil {
		return assistantwire.FeedItem{}, false, err
	}
	_, err = s.resumeAndSend(ctx, t.Origin, am, c, params, why, told, "", nil)
	if err != nil {
		if answer.startSucceeded {
			err = agentdelivery.MarkResumeAfterStart(err)
		}
		return assistantwire.FeedItem{}, false, err
	}
	if answer.feedErr != nil {
		return assistantwire.FeedItem{}, true, wordsSent{answer.feedErr}
	}
	return answer.item, true, nil
}

func (s *Service) checkAnswerResumeGuard(id string, guard func(Todo) bool) error {
	return agentdelivery.CheckTodoGuard(guard, func() (Todo, bool) { return s.todoNow(id) })
}

// ownerAnswerResumeCandidate resolves the latest non-dismissed task link even after release or omission.
func (s *Service) ownerAnswerResumeCandidate(ctx context.Context, t Todo) (proto.Session, bool) {
	pipeline, err := s.loadRolePipeline(ctx, t.ID)
	if err != nil {
		s.logf("task %s: owner answer resume pipeline lookup: %v", t.ID, err)
	}
	return agentdelivery.SelectResumeCandidate(t.Agents, func(a TodoAgent) (string, string, string, string, time.Time, bool) {
		return a.MachineID, a.SessionID, a.Cwd, a.Agent, a.LinkedAt, a.DismissedAt != nil || a.ReleasedAt != nil && rolepipeline.IsReleasedReadonlyStageCandidate(pipeline, a.MachineID, a.SessionID)
	}, func(mid, sid string) (proto.Session, bool) {
		c, _, ok := s.resolveTaskSession(ctx, mid, sid)
		return c, ok
	})
}

// ownerAnswerLink finds the task link represented by c, including a listed companion/alias row.
func ownerAnswerLink(t Todo, c proto.Session) (TodoAgent, bool) {
	return agentdelivery.SelectDecisionLink(t.Agents, c, func(a TodoAgent) (string, string, time.Time, bool, bool) {
		return a.MachineID, a.SessionID, a.LinkedAt, a.Active(), a.DismissedAt != nil
	}, sessionNamesID)
}

func (s *Service) withDecisionLink(ctx context.Context, id string, c proto.Session, a TodoAgent) context.Context {
	if !agentdelivery.IsAGYDecisionAddress(c.SessionID) || !agentdelivery.HasDecisionProbe(ctx) {
		return ctx
	}
	return agentdelivery.WithDecisionLink(ctx, a.LinkedAt, func(callCtx context.Context, entity string) bool {
		return s.verifyDecisionEntityOwned(callCtx, id, c, entity, a.LinkedAt)
	}, s.decisionRecipientSessions)
}

func (s *Service) rememberUnlistedDecision(ctx context.Context, t Todo, text string) error {
	at, ok := taskDecisionSend(ctx)
	if !ok || !agentdelivery.HasDecisionProbe(ctx) {
		return nil
	}
	_, _, replyDigest := taskapp.DecisionReplyImagesFromContext(ctx)
	return agentdelivery.PrepareUnlistedDecision(t.Agents,
		func(a TodoAgent) (string, string, bool) {
			return a.MachineID, a.SessionID, a.Active() && agentdelivery.IsAGYDecisionAddress(a.SessionID)
		},
		func(a TodoAgent, addr proto.Session) context.Context { return s.withDecisionLink(ctx, t.ID, addr, a) },
		func(sid string) string {
			return taskapp.DecisionSendClientMsgIDWithImages(t.ID, at, sid, text, replyDigest)
		})
}

func (s *Service) otherRunningOwnerAnswerAgent(ctx context.Context, t Todo, c proto.Session) *TodoAgent {
	idx, ok := agentdelivery.OtherRunningAgent(t.Agents, c,
		func(a TodoAgent) (string, string, bool) { return a.MachineID, a.SessionID, !a.Active() },
		sessionNamesID, func(mid, sid string) (proto.Session, bool) {
			row, _, ok := s.resolveTaskSession(ctx, mid, sid)
			return row, ok
		}, stoppedAgent)
	if !ok {
		return nil
	}
	return &t.Agents[idx]
}
func (s *Service) relinkAgentForOwnerAnswer(ctx context.Context, t Todo, c proto.Session, link TodoAgent, entity string, fixedAt time.Time) (time.Time, error) {
	if err := othersTask(c, t, t.Origin); err != nil || t.DoneAt != nil {
		return time.Time{}, cmp.Or(err, db.ErrTodoCompleted)
	}
	if active := s.otherRunningOwnerAnswerAgent(ctx, t, c); active != nil {
		return time.Time{}, agentdelivery.MarkResumePreflight(fmt.Errorf("%w: %s/%s", errOwnerAnswerActiveAgent, active.MachineID, active.SessionID))
	}
	var relinkedAt time.Time
	err := s.linkTodoAgentMembership(ctx, t.ID, c.MachineID, c.SessionID, link.Title, link.Cwd, cmp.Or(c.Agent, link.Agent), "", "answer_resume", "resume", todoAgentLinkMode{
		beforeWrite: func() error {
			if cur, open := s.todos.activeTodo([2]string{c.MachineID, c.SessionID}); open {
				if cur.ID != t.ID && !agentdelivery.IsAGYDecisionAddress(c.SessionID) {
					return agentdelivery.MarkResumePreflight(fmt.Errorf("%s is already active on another open task %s", agentLabel(c), cur.ID))
				}
				return agentdelivery.ErrDecisionResumePending
			}
			return s.verifyOwnerAnswerRelinkLocked(ctx, t.ID, c, entity, link)
		},
		linkedAt:      &relinkedAt,
		fixedLinkedAt: fixedAt,
	})
	return relinkedAt, err
}

func (s *Service) verifyOwnerAnswerRelinkLocked(ctx context.Context, todoID string, c proto.Session, entity string, want TodoAgent) error {
	addrs := agentdelivery.DecisionEntityAddresses(s.decisionRecipientSessions(ctx, c.MachineID), c.MachineID, c.SessionID, entity, c.Aliases()...)
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	cur := s.todos.todos[todoID]
	var curLinks []TodoAgent
	if cur != nil {
		curLinks = cur.Agents
	}
	return agentdelivery.VerifyRelinkGeneration(c.MachineID, c.SessionID, addrs, want.MachineID, want.SessionID, cur != nil, cur != nil && cur.DoneAt != nil,
		curLinks, want.LinkedAt, want.ReleasedAt, want.DismissedAt, func(v func(bool, []TodoAgent) bool) { s.visitOtherTodosLocked(todoID, v) }, todoLinkMeta)
}
func (s *Service) verifyDecisionEntityOwned(ctx context.Context, todoID string, c proto.Session, entity string, wantLinkedAt time.Time, temp ...time.Time) bool {
	addrs := agentdelivery.DecisionEntityAddresses(s.decisionRecipientSessions(ctx, c.MachineID), c.MachineID, c.SessionID, entity, c.Aliases()...)
	return s.todos.decisionEntityOwned(todoID, c.MachineID, c.SessionID, addrs, wantLinkedAt, temp...)
}

func (b *todoBook) decisionEntityOwned(todoID, machine, session string, addresses []string, wantLinkedAt time.Time, temp ...time.Time) bool {
	b.mu.RLock()
	defer b.mu.RUnlock()
	return todobook.DecisionEntityOwned(b.todos, todoID, machine, session, addresses, wantLinkedAt, temp...)
}
func (s *Service) visitOtherTodosLocked(skip string, visit func(bool, []TodoAgent) bool) {
	for oid, other := range s.todos.todos {
		if oid != skip && !visit(other.DoneAt == nil, other.Agents) {
			return
		}
	}
}
func todoLinkMeta(a TodoAgent) (string, string, time.Time, *time.Time, *time.Time) {
	return a.MachineID, a.SessionID, a.LinkedAt, a.ReleasedAt, a.DismissedAt
}

// preflightUnlistedRefusal checks an unsubmitted direct receipt whose live
// worker is gone. A stopped target that may resume is upgraded into the
// existing owner-answer resume flow; a forbidden resume records the handback.
// The first result reports whether the receipt was upgraded for another pass.
func (s *Service) preflightUnlistedRefusal(ctx context.Context, t Todo, a *acceptance.Ask, r *agentdelivery.DecisionAnswerReceipt) (bool, error) {
	if !r.CanPreflightLocalRefusal() {
		return false, nil
	}
	worker, found, err := s.decisionRecipient(ctx, t.ID, a, r)
	pinned := agentdelivery.PinDecisionSession(worker, r.ProbeSession)
	link, linked := ownerAnswerLink(t, pinned)
	am, ok := s.device(ctx, pinned.MachineID)
	if err != nil || !found || !linked || link.SessionID != r.ProbeSession || !link.Active() || !r.MatchesLink(link.LinkedAt) ||
		!ok || !am.Reachable || s.otherRunningOwnerAnswerAgent(ctx, t, pinned) != nil {
		return false, err
	}
	ownerCtx := s.withDecisionLink(ctx, t.ID, pinned, link)
	resumable := false
	err = agentdelivery.PreflightLocalRefusal(ownerCtx, worker, r.ProbeSession, r.ProbeID, func(p proto.Session) error {
		if cur, open := s.todos.activeTodo([2]string{am.ID, p.SessionID}); open && cur.ID != t.ID {
			return fmt.Errorf("%s is already active on another open task %s", agentLabel(p), cur.ID)
		}
		if err := s.resumeAllowed(ownerCtx, t.Origin, am, p, i18n.T(s.lang(ownerCtx), "assistant-tasks.answer_resume_why"), nil, resumeReview{}); err != nil {
			if s.bindDecision(ctx, t.ID, a, r, true) {
				return err
			}
			return nil
		}
		resumable = true
		return nil
	}, answerResumeCanTakeOver, agentUnavailable("assistant-tasks.route_agents_stopped"))
	if err != nil || !resumable {
		return false, err
	}
	if err := agentdelivery.UpgradeDecisionResume(ownerCtx, pinned.MachineID, pinned.SessionID, agentdelivery.DecisionEntity(pinned), r.ProbeID); err != nil {
		return false, err
	}
	return true, nil
}

// noteAnswerTakeover records why the owner's answer could not stay with the original session. The supervisor handoff
// itself remains the existing decisionNotDelivered path; this line only explains the recovery choice in task history.
func (s *Service) noteAnswerTakeover(ctx context.Context, conversation, todoID string, c proto.Session, cause error) {
	_, _ = s.appendFeedAt(context.WithoutCancel(ctx), conversation, feedRouted, todoID, agentdelivery.AnswerTakeoverNote(s.lang(ctx), c, cause), time.Now())
}

func answerResumeUncertain(err error) bool {
	return err != nil && !agentdelivery.ResumeFailedBeforeStart(err) && (sendUnknown(err) || startResultUnknown(err))
}

func answerResumeCanTakeOver(err error) bool {
	var notKept errSendNotKept
	return !errors.As(err, &notKept) && agentdelivery.CanTakeOverResume(err, answerResumeUncertain(err),
		db.ErrTodoCompleted, db.ErrTodoNotFound, acceptance.ErrStore, errOwnerAnswerActiveAgent, acceptance.ErrRoundOver)
}
