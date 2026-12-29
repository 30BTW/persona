package assistant

import (
	"cmp"
	"context"
	"errors"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/agentdelivery"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/permconfirm"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The owner-visible transport states of an answer already recorded for one ask round (agentdelivery.DecisionAnswerReceipt.Delivery).
// They are plain strings: application code adds no named primitive types (TestDomainLayers, app-named-primitive).
const (
	decisionAnswerPending = "pending"
	decisionAnswerSent    = "sent"
	decisionAnswerNone    = "none"
	decisionAnswerBlocked = "blocked"
)

// answerRecorded refuses any other answer to a blocked round (#25534): only its recorded answer can be sent again.
type answerRecorded struct{ error }

func (e answerRecorded) Unwrap() error          { return e.error }
func errAnswerRecorded(a *acceptance.Ask) error { return errRecordedChoice(a.Answer.Choice) }
func errRecordedChoice(choice string) error {
	return answerRecorded{i18n.Err("assistant-reports.answer_recorded", i18n.Args{"answer": clip(oneLine(choice), 80)})}
}
func (s *Service) blockedDecisionAnswer(ctx context.Context, id, asked string) (*acceptance.Ask, error) {
	a, err := s.storedDecisionAnswer(ctx, id, asked)
	if err != nil || a == nil || !a.Blocked() {
		return nil, err
	}
	return a, nil
}
func (s *Service) handBlockedAnswer(ctx context.Context, id, asked string) (acceptResult, error) {
	at, err := time.Parse(timeKeyLayout, asked)
	if err != nil || !s.decisionSends.Begin(agentdelivery.SendKey(id, at)) {
		return acceptResult{}, acceptance.ErrRoundOver
	}
	defer s.decisionSends.End(agentdelivery.SendKey(id, at))
	a, err := s.blockedDecisionAnswer(ctx, id, asked)
	if err != nil || a == nil {
		return acceptResult{}, cmp.Or(err, acceptance.ErrRoundOver)
	}
	receipt := *a.Answer
	if err := receipt.RequestHandback(receipt.LastError, s.decisionWriter(ctx, id, at)); err != nil {
		return acceptResult{}, err
	}
	return s.recordedDeliveryFailure(ctx, id, at, receipt, errors.New(receipt.LastError))
}
func decisionReceiptKey(askedAt time.Time) string {
	return agentdelivery.ReceiptKey(askedAt, timeKeyLayout)
}
func decisionAnswerResult(a *acceptance.Ask) acceptResult {
	if a == nil || a.Answer == nil {
		return acceptResult{}
	}
	delivery, err := a.Answer.Outcome()
	return acceptResult{taken: true, delivery: delivery, undelivered: err}
}
func (s *Service) storedDecisionAnswer(ctx context.Context, id, asked string) (*acceptance.Ask, error) {
	at, err := time.Parse(timeKeyLayout, asked)
	if err != nil {
		return nil, nil
	}
	a, readable, ok := s.accept.Read(id)
	if !readable {
		return nil, acceptance.ErrStore
	}
	if !ok || a.Answer == nil || !a.AskedAt.Equal(at) {
		return nil, nil
	}
	a.Answer, err = agentdelivery.PrepareStoredReceipt(a.Answer, at, a.Chosen, a.Recommend, a.TextDelivery == acceptance.TextAgent, acceptance.ErrRoundOver, errAnswerRecorded(&a))
	return &a, err
}
func (s *Service) replayDecisionAnswer(ctx context.Context, id, asked, choice string, rawText ...string) (acceptResult, bool, error) {
	a, err := s.storedDecisionAnswer(ctx, id, asked)
	if err != nil || a == nil {
		return acceptResult{}, a != nil, err
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return acceptResult{}, true, err
	}
	if err := permconfirm.CheckReplayExecutionMode(ctx, a.Answer.ExecutionMode); err != nil {
		return acceptResult{}, true, err
	}
	_, _, imgDigest := taskapp.DecisionReplyImagesFromContext(ctx)
	fullText := ""
	if len(rawText) > 0 {
		fullText = rawText[0]
	}
	if err := agentdelivery.CheckReplayAnswer(choice, fullText, a.Recommend, a.Answer.Choice, a.Answer.Answer, a.Answer.RelayText, imgDigest, a.Answer.ImageDigest, a.Blocked(), errAnswerRecorded(a), errDecisionOption); err != nil {
		return acceptResult{}, true, err
	}
	if a.Answer.Unsettled() || a.Blocked() {
		key := agentdelivery.SendKey(id, a.AskedAt)
		if !s.decisionSends.Begin(key) {
			return decisionAnswerResult(a), true, nil
		}
		defer s.decisionSends.End(key)
		if a.Answer.Delivery != agentdelivery.Verifying {
			if err := s.userDecided(ctx, id, a.AskedAt); err != nil && !errors.Is(err, db.ErrTodoStateConflict) {
				return acceptResult{}, true, err
			}
		}
		result, err := s.reconcileDecisionAnswer(ctx, id, a)
		return result, true, err
	}
	return decisionAnswerResult(a), true, nil
}

// Callers that do not write a receipt cannot safely finish an interrupted answer.
func (s *Service) requireUnrecordedDecision(ctx context.Context, id string, at time.Time) error {
	return agentdelivery.RequireUnrecorded(ctx, s.todoDB(), id, decisionReceiptKey(at), errRecordedChoice, acceptance.ErrStore)
}

type supervisorDecisionSettlementKey struct{}

func (s *Service) takeRecordedDecisionAnswer(ctx context.Context, id string, t Todo, a *acceptance.Ask, row db.TodoDecisionRow, relayText, answer string) (acceptResult, string, error) {
	// Perform the potentially slow Agent lookup before committing, then re-read the round: the owner may have closed
	// or reopened the to-do while the lookup was in flight, so a stale answer is not inserted and only then refused.
	s.taskAgents(ctx, t)
	cur, ok := s.todoNow(id)
	if !ok {
		return acceptResult{}, "", db.ErrTodoNotFound
	}
	if a.Stale(taskFacts(cur)) || cur.DoneAt != nil && cur.DoneBy != db.DoneByAuto && cur.DoneBy != db.DoneByReview {
		return acceptResult{}, "", db.ErrTodoCompleted
	}
	if index := slices.IndexFunc(a.Options, func(option DecisionOption) bool { return answer == option.Label }); answer != "" && index >= 0 {
		if a.Options[index].ExecutionPermission != nil && ctx.Value(ownerDecisionCardKey{}) == true {
			var err error
			ctx, err = s.checkExecutionMode(ctx, cur, a, index)
			if err != nil {
				return acceptResult{}, "", err
			}
		}
		row = ownerDecisionProvenance(ctx, cur, *a, a.Options[index], row)
	}
	if err := permconfirm.CheckReplayExecutionMode(ctx, row.ExecutionMode); err != nil {
		return acceptResult{}, "", err
	}
	at := decisionNow()
	agentdelivery.InitDecisionRow(&row, id, decisionReceiptKey(a.AskedAt), at, func() string { return "dec_" + randomHex(8) })
	successor, _ := ctx.Value(successorRuntimeKey{}).(string)
	receipt := agentdelivery.NewPendingReceipt(row, relayText, answer, successor,
		"none", a.AskedAt, s.attestationForAnswer(ctx, cur, a, answer, row.ID))
	if storedImgs, _, imgDigest := taskapp.DecisionReplyImagesFromContext(ctx); len(storedImgs) > 0 {
		receipt.ImageCount, receipt.ImageDigest = len(storedImgs), imgDigest
	}
	// Reserve before the receipt becomes visible to a sweep or a retry.
	key := agentdelivery.SendKey(id, a.AskedAt)
	if !s.decisionSends.Begin(key) {
		return acceptResult{}, "", acceptance.ErrRoundOver
	}
	defer s.decisionSends.End(key)
	// Store the pending answer before exposing it to replay or to any recipient.
	imagesKey := taskapp.DecisionReplyAskKey(a.AskedAt)
	commitCtx, images, apart := s.tasks.replyImages.BindDecisionCommit(ctx, s.todoDB(), imagesKey)
	recorded, row, first, err := s.accept.RecordAnswer(commitCtx, s.todoDB(), a.AskedAt, row, receipt, func() error {
		if !apart {
			return nil // stored in the answer's transaction
		}
		return s.tasks.replyImages.Save(ctx, s.store(), id, imagesKey, images)
	})
	if err != nil {
		if !errors.Is(err, acceptance.ErrRoundOver) && !errors.Is(err, acceptance.ErrStore) {
			err = agentdelivery.MapCommitError(err, id, row.Choice, errRecordedChoice, acceptance.ErrRoundOver, acceptance.ErrStore, s.logf)
		}
		return acceptResult{}, "", err
	}
	if first && s.todoDB() != nil {
		s.decisionInserted(ctx, row)
	}
	s.askChanged(ctx)
	s.todoPushOver(id)
	s.updateAskCards(ctx, id, recorded)
	if err := s.userDecided(ctx, id, a.AskedAt); err != nil && !errors.Is(err, db.ErrTodoStateConflict) {
		return acceptResult{}, "", err
	}
	if first {
		s.ownerDecided(id, row.ID, a.WhyOwner)
		s.decisionsChanged(ctx, id, at)
	}
	result, err := s.deliverDecisionAnswerOnce(ctx, id, a.AskedAt)
	if result.delivery == decisionAnswerPending {
		s.redrawAskCards(ctx, id)
	}
	return result, row.ID, err
}
func (s *Service) takeRecordedRecommendation(ctx context.Context, id string, t Todo, a *acceptance.Ask, row db.TodoDecisionRow, msg string) (acceptResult, error) {
	result, decisionID, err := s.takeRecordedDecisionAnswer(ctx, id, t, a, row, msg, a.Recommend)
	if err == nil {
		if idx := slices.IndexFunc(a.Options, func(o DecisionOption) bool { return o.Label == a.Recommend }); idx >= 0 {
			s.issueCompositeOneShot(ctx, t, a, idx, decisionID)
		}
	}
	return result, err
}

// deliverDecisionAnswerOnce performs the request's first attempt and translates every outcome into a recorded
// receipt. Only supervision/check state errors return an error; transport failures never undo the answer.
func (s *Service) deliverDecisionAnswerOnce(ctx context.Context, id string, askedAt time.Time) (acceptResult, error) {
	a, err := s.storedDecisionAnswer(ctx, id, askedAt.Format(timeKeyLayout))
	if err != nil || a == nil || a.Answer == nil {
		return acceptResult{}, cmp.Or(err, acceptance.ErrRoundOver)
	}
	if a.Answer.Delivery != decisionAnswerPending && !a.Blocked() {
		return decisionAnswerResult(a), nil // another attempt finished before we acquired the send lock
	}
	t, ok := s.todoNow(id)
	if !ok {
		return acceptResult{}, db.ErrTodoNotFound
	}
	receipt := *a.Answer
	if receipt.Attestation != nil { // acceptance attestation feeds the gate, not the worker (#33743)
		return s.finishAcceptanceAttestation(ctx, id, askedAt, a, receipt)
	}
	if receipt.ExecutionMode != "" {
		pred, found := s.todoPredecessor(ctx, t)
		if found && pred.agent.active() && pred.executionNeedsApproval() &&
			pred.agent.SessionID == receipt.SourceSession && pred.agent.MachineID == receipt.SourceMachine {
			detail, err := permconfirm.ExecutionHandoff(ctx, s.todoDB(), id, decisionReceiptKey(askedAt), receipt.ExecutionMode, receipt.SourceMachine, receipt.SourceSession)
			if err != nil {
				return acceptResult{}, err
			}
			receipt.Delivery, receipt.LastError, receipt.NeedsReconcile = decisionAnswerNone, "", false
			if err := s.updateDecisionAnswerDelivery(ctx, id, askedAt, receipt); err != nil {
				return acceptResult{}, err
			}
			s.signal(superviseSignal{Todo: id, Kind: sigIdle, Key: "execute|" + decisionReceiptKey(askedAt), Handoff: true, Detail: detail})
			return acceptResult{taken: true, supervisorHandled: true}, nil
		}
	}
	return s.submitDecision(ctx, t, a, receipt)
}
func (s *Service) confirmDecision(ctx context.Context, id string, a *acceptance.Ask, r agentdelivery.DecisionAnswerReceipt) (acceptResult, error) {
	if err := r.Confirm(s.decisionWriter(ctx, id, a.AskedAt)); err != nil {
		return acceptResult{}, err
	}
	if r.Observed != nil {
		return s.finishObservedDecision(ctx, id, a, r, nil)
	}
	r.Delivery, r.NeedsReconcile, r.LastError, r.TemporaryLinkedAt = decisionAnswerSent, false, "", time.Time{}
	if err := s.updateDecisionAnswerDelivery(ctx, id, a.AskedAt, r); err != nil {
		return acceptResult{}, err
	}
	return acceptSucceeded(), nil
}
func (s *Service) recordedDeliveryFailure(ctx context.Context, id string, askedAt time.Time, receipt agentdelivery.DecisionAnswerReceipt, sendErr error) (acceptResult, error) {
	s.logf("task %s: conclusion to agent after recorded answer: %v", id, sendErr)
	if receipt.HandbackPending() {
		result, err := s.decisionNotDelivered(ctx, id, askedAt, receipt.Choice, sendErr)
		if err != nil {
			return acceptResult{}, err
		}
		receipt.Delivery, receipt.NeedsReconcile = decisionAnswerNone, false
		receipt.LastError = decisionNotDeliveredReason(result.undelivered, s.botLang(ctx))
		return result, s.updateDecisionAnswerDelivery(ctx, id, askedAt, receipt)
	}
	blocked := agentdelivery.ApplyDeliveryFailure(&receipt, nodeRefusal(sendErr), writeDelivered(sendErr),
		decisionNotDeliveredReason(sendErr, s.botLang(ctx)), clip(oneLine(i18n.Localize(sendErr, s.botLang(ctx))), 300))
	if err := s.updateDecisionAnswerDelivery(ctx, id, askedAt, receipt); err != nil {
		return acceptResult{}, err
	}
	if blocked {
		return acceptResult{taken: true, delivery: "blocked", undelivered: sendErr}, nil
	}
	return decisionAnswerResult(&acceptance.Ask{Answer: &receipt}), nil
}

func (s *Service) scheduleDecisionAnswer(id string, askedAt time.Time) {
	s.decisionSends.Schedule(agentdelivery.SendKey(id, askedAt), 3*time.Minute, func(ctx context.Context) {
		if err := s.deliverRecordedDecision(ctx, id, askedAt); err != nil {
			s.logf("task %s: recorded decision delivery: %v", id, err)
		}
	})
}
func (s *Service) deliverRecordedDecision(ctx context.Context, id string, askedAt time.Time) error {
	a, err := s.storedDecisionAnswer(ctx, id, askedAt.Format(timeKeyLayout))
	if err != nil || a == nil {
		return err
	}
	if !a.Answer.Sweepable() {
		s.releaseTemporaryLink(ctx, id, a.Answer, s.decisionWriter(ctx, id, a.AskedAt))
		if r := *a.Answer; r.Arrived(ctx, s.call) && s.withdrawDecisionHandoff(ctx, id, askedAt, r.Choice) {
			return s.updateDecisionAnswerDelivery(ctx, id, askedAt, r)
		}
		return nil // one that arrived and could not be taken back is still looked for: the next sweep tries again
	}
	if r := *a.Answer; r.HandbackPending() && r.Ended(a.AcceptedAt) {
		r.Delivery = decisionAnswerNone // the round has no answer to finish, and must not hold up the next one
		return s.updateDecisionAnswerDelivery(ctx, id, askedAt, r)
	}
	result, err := s.reconcileDecisionAnswer(ctx, id, a)
	if err != nil || result.delivery != decisionAnswerPending {
		return err
	}
	if t, ok := s.todoNow(id); !ok || t.DoneAt != nil {
		return nil
	}
	if a, err = s.storedDecisionAnswer(ctx, id, askedAt.Format(timeKeyLayout)); err != nil || a == nil {
		return err
	}
	if !a.Answer.Sweepable() || a.Answer.Ended(a.AcceptedAt) {
		return nil
	}
	changed, err := a.Answer.Overdue(s.decisionRecipientSessions(ctx, a.Answer.ProbeMachine), time.Now(), s.botLang(ctx), s.decisionWriter(ctx, id, askedAt))
	if err == nil && a.Answer.HandbackPending() {
		_, err = s.reconcileDecisionAnswer(ctx, id, a)
	} else if changed {
		s.redrawAskCards(ctx, id)
	}
	return err
}

// followReplacedAnswer looks at r, the answer of a round of task id that a newer round replaced (agentdelivery.Follow),
// and tells the hub how it ended: the app that gave it still waits to hear.
func (s *Service) followReplacedAnswer(ctx context.Context, id string, r agentdelivery.DecisionAnswerReceipt) {
	if s.ensureTodosLoaded(ctx) != nil {
		return // a task that cannot be read is not one that is gone
	}
	was := r
	hand, late := r.Follow(ctx, s.call, s.decisionRecipientSessions(ctx, r.ProbeMachine), time.Now(), s.botLang(ctx))
	t, ok := s.todoNow(id)
	over := !ok || t.DoneAt != nil
	if !s.accept.ReplacedKeepsLink(id, &r, over) {
		s.releaseTemporaryLink(ctx, id, &r, func(_, next *agentdelivery.DecisionAnswerReceipt) error { r = *next; return nil })
	}
	if over {
		r, hand = r.Over(hand), nil
	}
	if (late || was.Unsettled() && r.Delivery == decisionAnswerSent) && !s.withdrawDecisionHandoff(ctx, id, r.DecisionAskedAt, r.Choice) ||
		hand != nil && !s.handUndeliveredDecision(ctx, id, r.DecisionAskedAt, r.Choice, hand, r.ImageCount > 0) {
		return // the next sweep tries again
	}
	changed, err := s.accept.SettleReplaced(ctx, id, was, r)
	if err != nil {
		s.logf("task %s: save a replaced round's answer: %v", id, err)
	} else if changed {
		s.tellAnswerDelivery(id, r.DecisionAskedAt, r.Delivery)
	}
}
func (s *Service) releaseTemporaryLink(ctx context.Context, id string, r *agentdelivery.DecisionAnswerReceipt, persist func(_, _ *agentdelivery.DecisionAnswerReceipt) error) {
	agentdelivery.CleanupTemporaryLink(r, func(mid, sid string, at time.Time) error {
		return s.rollbackResumeTodo(context.WithoutCancel(ctx), id, mid, sid, at)
	}, persist)
}

// Restarts and explicit retries use the same receipt and echo policy.
func (s *Service) reconcileDecisionAnswer(ctx context.Context, id string, a *acceptance.Ask) (acceptResult, error) {
	r := *a.Answer
	defer func() { s.releaseTemporaryLink(ctx, id, &r, s.decisionWriter(ctx, id, a.AskedAt)) }()
	if !r.MatchesAsk(a.AskedAt) || r.Delivery == agentdelivery.Verifying && !r.ValidFor(id, decisionReceiptKey(a.AskedAt)) {
		return acceptResult{}, acceptance.ErrRoundOver
	}
	if local, ok := r.LocalConfirmation(ctx); ok {
		return s.confirmDecision(local, id, a, r)
	}
	if r.Delivery != agentdelivery.Verifying && !r.NeedsReconcile && r.ProbeID == "" {
		return s.deliverDecisionAnswerOnce(ctx, id, a.AskedAt)
	}
	if cause := r.HandbackCause(s.botLang(ctx)); cause != nil {
		if r.Observed != nil {
			return s.finishObservedDecision(ctx, id, a, r, cause)
		}
		return s.recordedDeliveryFailure(ctx, id, a.AskedAt, r, cause)
	}
	t, ok := s.todoNow(id)
	if ok && r.NeedsReconcile && r.ProbeID == "" {
		meta := func(a TodoAgent) (string, string, time.Time, *time.Time) {
			return a.MachineID, a.SessionID, a.LinkedAt, a.ReleasedAt
		}
		key := func(sid string) string {
			return taskapp.DecisionSendClientMsgIDWithImages(id, a.AskedAt, sid, r.RelayText, r.ImageDigest)
		}
		if err := agentdelivery.ConfirmLegacyAgents(ctx, &r, t.Agents, a.AcceptedAt, meta, key, s.call, s.decisionWriter(ctx, id, a.AskedAt)); err != nil {
			return acceptResult{}, err
		}
	}
	if r.RequiresRecipientCheck() {
		if _, found, err := s.decisionRecipient(ctx, id, a, &r); err != nil || !found {
			return decisionAnswerResult(a), err
		}
	}
	confirmed, retry := r.Observation(ctx, s.call)
	if confirmed {
		return s.confirmDecision(ctx, id, a, r)
	}
	if retry && ok {
		if cause, handled, herr := r.HandbackUnpreparedFeishu(func(e error) string { return decisionNotDeliveredReason(e, s.botLang(ctx)) }, s.decisionWriter(ctx, id, a.AskedAt)); handled {
			if herr != nil {
				return acceptResult{}, herr
			}
			return s.recordedDeliveryFailure(ctx, id, a.AskedAt, r, cause)
		}
		return s.submitDecision(ctx, t, a, r)
	}
	return decisionAnswerResult(a), nil
}
func (s *Service) updateDecisionAnswerDelivery(ctx context.Context, id string, askedAt time.Time, receipt agentdelivery.DecisionAnswerReceipt) error {
	a, settled, ok, err := s.accept.Delivered(ctx, id, askedAt, receipt)
	if err != nil || !ok {
		return err
	}
	s.askChanged(ctx)
	s.updateAskCards(ctx, id, a)
	s.releaseTemporaryLink(ctx, id, a.Answer, s.decisionWriter(ctx, id, a.AskedAt))
	if settled { // a write may have been answered pending: tell the hub (#25289)
		s.tellAnswerDelivery(id, askedAt, receipt.Delivery)
	}
	return nil
}
func (s *Service) tellAnswerDelivery(id string, askedAt time.Time, delivery string) {
	if d, handed, ok := agentdelivery.AnswerDelivered(delivery); ok && s.hello(context.Background()).TodoAnswerDelivery {
		_ = s.hub.Tell(assistantwire.EventTodoAnswerDelivery, assistantwire.TodoAnswerDelivery{Ref: agentdelivery.SendKey(id, askedAt), Delivered: d, Handed: handed})
	}
}
func (s *Service) replayPendingDecisionAnswers(ctx context.Context, retell time.Duration) {
	if s.hello(ctx).Assistant.DRQuarantine {
		return
	}
	eligible, replaced := s.accept.Replays(ctx, retell, func(id string, r agentdelivery.DecisionAnswerReceipt) {
		s.decisionSends.Schedule(agentdelivery.SendKey(id, r.DecisionAskedAt), time.Minute, func(ctx context.Context) { s.followReplacedAnswer(ctx, id, r) })
	})
	for id, list := range replaced {
		for _, r := range list {
			if time.Since(r.UpdatedAt) < retell {
				s.tellAnswerDelivery(id, r.DecisionAskedAt, r.Delivery)
			}
		}
	}
	for id, ask := range eligible {
		if time.Since(ask.Answer.UpdatedAt) < retell {
			s.tellAnswerDelivery(id, ask.AskedAt, ask.Answer.Delivery)
		}
		s.releaseTemporaryLink(ctx, id, ask.Answer, s.decisionWriter(ctx, id, ask.AskedAt))
		if ask.Answer.Sweepable() || ask.Answer.HandedUnconfirmed() {
			s.scheduleDecisionAnswer(id, ask.AskedAt)
		}
	}
}
func (s *Service) decisionWriter(ctx context.Context, id string, at time.Time) func(*agentdelivery.DecisionAnswerReceipt, *agentdelivery.DecisionAnswerReceipt) error {
	return func(previous, next *agentdelivery.DecisionAnswerReceipt) error {
		return s.accept.Intend(context.WithoutCancel(ctx), id, at, previous, next)
	}
}
func (s *Service) bindDecision(ctx context.Context, id string, a *acceptance.Ask, r *agentdelivery.DecisionAnswerReceipt, retry bool) bool {
	return r.MatchesAsk(a.AskedAt) && r.Bind(cmp.Or(r.DecisionBlock, "none"), s.decisionWriter(ctx, id, a.AskedAt))
}

// observeDecision retains the original answer and its block before relaying it
// or recording direct evidence that the Agent already has it.
func (s *Service) observeDecision(ctx context.Context, t Todo, a *acceptance.Ask, row db.TodoDecisionRow, option, text string, relay bool) (acceptResult, error) {
	id, key := t.ID, agentdelivery.SendKey(t.ID, a.AskedAt)
	if !s.decisionSends.Begin(key) {
		return acceptResult{}, acceptance.ErrRoundOver
	}
	defer s.decisionSends.End(key)
	if a.Answer != nil {
		if a.Answer.Delivery == agentdelivery.Verifying && a.Answer.Choice == row.Choice {
			if !relay && a.Answer.NeedsReconcile {
				return decisionAnswerResult(a), nil // told_agent never submits the earlier relay
			}
			return s.reconcileDecisionAnswer(ctx, id, a)
		}
		return acceptResult{}, errAnswerRecorded(a)
	}
	if err := s.requireUnrecordedDecision(ctx, id, a.AskedAt); err != nil {
		return acceptResult{}, err
	}
	row.AskID = decisionReceiptKey(a.AskedAt)
	r := agentdelivery.NewObservedReceipt(&row, option, text, a.AskedAt)
	r.NeedsReconcile = relay
	if relay {
		settlement, _ := ctx.Value(supervisorDecisionSettlementKey{}).(supervisorSettle)
		r.DecisionBlock = cmp.Or(settlement.block, "none")
		return s.submitDecision(ctx, t, a, r)
	}
	r.DecisionBlock = "none"
	if err := s.accept.Intend(ctx, id, a.AskedAt, nil, &r); err != nil {
		return acceptResult{}, err
	}
	return s.finishObservedDecision(ctx, id, a, r, nil)
}
func (s *Service) decisionRecipient(ctx context.Context, id string, a *acceptance.Ask, r *agentdelivery.DecisionAnswerReceipt) (proto.Session, bool, error) {
	t, ok := s.todoNow(id)
	owned := !r.NeedsLinkCheck() || s.verifyDecisionEntityOwned(ctx, id, proto.Session{MachineID: r.ProbeMachine, SessionID: r.ProbeSession}, r.OriginalEntity(), r.ProbeLinkedAt, r.TemporaryLinkedAt)
	return agentdelivery.ResolveDecisionRecipient(r, s.decisionRecipientSessions(ctx, r.ProbeMachine), ok && t.DoneAt == nil, owned, s.decisionWriter(ctx, id, a.AskedAt))
}
func (s *Service) decisionRecipientSessions(ctx context.Context, machine string) []proto.Session {
	agents, _, complete, err := s.sessionsMutedWithCompleteness(ctx, machine)
	if err != nil || !complete || s.devs != nil && !s.machineFresh(machine) {
		return nil
	}
	return s.deletionRows(ctx, machine, agents, false)
}
func (s *Service) submitDecision(ctx context.Context, t Todo, a *acceptance.Ask, r agentdelivery.DecisionAnswerReceipt) (acceptResult, error) {
	ctx = context.WithValue(ctx, successorRuntimeKey{}, r.SuccessorRuntime)
	writer := s.decisionWriter(ctx, t.ID, a.AskedAt)
	handback := r.HandbackReasonFor(decisionWaitsForSupervisor, func(e error) string { return decisionNotDeliveredReason(e, s.botLang(ctx)) })
	send := r.WithHandbackProbe(withTaskDecisionSend(ctx, a.AskedAt), writer, handback)
	if r.ImageCount > 0 {
		var loadErr error
		if send, loadErr = s.tasks.replyImages.LoadDecisionReplyImagesForSend(send, s.store(), t.ID, a.AskedAt, r.ImageCount, r.ImageDigest); loadErr != nil {
			return acceptResult{}, acceptance.ErrStore
		}
	}
	guard := func(cur Todo) bool { return cur.DoneAt == nil && !a.Stale(taskFacts(cur)) }
	relay := ""
	if r.Answer != "" {
		relay = routedRelay
	}
	var item FeedItem
	var err error
	switch {
	case r.OwnershipBlocked:
		return decisionAnswerResult(a), nil
	case r.ProbeID == "":
		item, err = s.routeToTaskAs(send, t.Origin, t.ID, r.RelayText, relay, r.Answer, guard)
	case r.Resume.Required:
		worker, found, rerr := s.decisionRecipient(ctx, t.ID, a, &r)
		pinned := agentdelivery.PinDecisionSession(worker, r.ProbeSession)
		link, linked := ownerAnswerLink(t, pinned)
		if rerr != nil || !found || !linked || link.SessionID != r.ProbeSession || !s.bindDecision(ctx, t.ID, a, &r, true) {
			return decisionAnswerResult(a), rerr
		}
		ownerCtx := s.withDecisionLink(withOwnerDecisionAnswer(send), t.ID, pinned, link)
		if link.ReleasedAt == nil && !stoppedAgent(worker) && agentdelivery.CanReceiveOwnerAnswer(worker) {
			if err = agentdelivery.BindLiveDecisionResume(ownerCtx, worker); err == nil {
				item, err = s.sendToTaskAgent(ownerCtx, t.Origin, t.ID, pinned, r.RelayText, relay, r.Answer, guard)
			}
		} else if r.Resume.CanWake() {
			owner, _ := ownerAnswerContext(ownerCtx)
			owner.relay, owner.answer = relay, r.Answer
			item, _, err = s.resumeForOwnerAnswer(ownerCtx, t, pinned, r.RelayText, guard, owner)
			if answerResumeCanTakeOver(err) {
				err = agentUnavailable("assistant-tasks.route_agents_stopped")
			}
		} else {
			return decisionAnswerResult(a), nil
		}
	default:
		live, _ := filterTaskRouteAgents(s.taskAgents(ctx, t), true)
		if worker, ok := agentdelivery.SelectLiveDecisionWorker(&r, live); ok {
			if !s.bindDecision(ctx, t.ID, a, &r, true) {
				return decisionAnswerResult(a), nil
			}
			item, err = s.sendToTaskAgent(send, t.Origin, t.ID, worker, r.RelayText, relay, r.Answer, guard)
		} else if err = s.preflightUnlistedRefusal(send, t, a, &r); err == nil {
			return decisionAnswerResult(a), nil
		}
	}
	if _, unconfirmed := errors.AsType[*completedNodeWriteError](err); unconfirmed || errors.Is(err, agentdelivery.ErrDecisionResumePending) {
		s.releaseTemporaryLink(ctx, t.ID, &r, s.decisionWriter(ctx, t.ID, a.AskedAt))
		return decisionAnswerResult(&acceptance.Ask{Answer: &r}), nil
	}
	if errors.Is(err, acceptance.ErrStore) || errors.Is(err, acceptance.ErrRoundOver) {
		return acceptResult{}, err
	}
	if err == nil || writeDelivered(err) == "yes" {
		r.FeedItemID = item.ID
		return s.confirmDecision(ctx, t.ID, a, r)
	}
	if r.NotSent() && a.Answer != nil && a.Answer.ProbeID != "" {
		return decisionAnswerResult(&acceptance.Ask{Answer: &r}), nil
	}
	if err, saveErr := r.ResolveHandback(err, s.botLang(ctx), handback, writer); saveErr != nil {
		return acceptResult{}, saveErr
	} else if r.Observed == nil {
		return s.recordedDeliveryFailure(ctx, t.ID, a.AskedAt, r, err)
	} else if !r.HandbackPending() {
		return acceptResult{}, err
	} else {
		return s.finishObservedDecision(ctx, t.ID, a, r, err)
	}
}
func (s *Service) finishObservedDecision(ctx context.Context, id string, a *acceptance.Ask, r agentdelivery.DecisionAnswerReceipt, sendErr error) (acceptResult, error) {
	if t, ok := s.todoNow(id); !ok || t.DoneAt != nil || a.Stale(taskFacts(t)) || !r.ValidFor(id, decisionReceiptKey(a.AskedAt)) {
		return acceptResult{}, acceptance.ErrRoundOver
	}
	row := *r.Observed
	if first, err := agentdelivery.RecordObservation(ctx, s.todoDB(), row); err != nil {
		return acceptResult{}, err
	} else if first {
		s.decisionInserted(ctx, row)
		s.ownerDecided(id, row.ID, a.WhyOwner)
		s.decisionsChanged(ctx, id, row.CreatedAt)
	}
	result := acceptSucceeded()
	r.Delivery = decisionAnswerSent
	if sendErr != nil {
		var err error
		if result, err = s.decisionNotDelivered(ctx, id, a.AskedAt, r.Choice, sendErr); err != nil {
			return acceptResult{}, err
		}
		r.Delivery, r.LastError = decisionAnswerNone, decisionNotDeliveredReason(result.undelivered, s.botLang(ctx))
	} else if err := s.userDecided(ctx, id, a.AskedAt); err != nil {
		return acceptResult{}, err
	}
	chosen, delivery := agentdelivery.ObservedChoice(r, a.Recommend, acceptance.TextAgent, acceptance.TextRecorded)
	if err := s.endAsk(ctx, id, a.AskedAt, "", chosen, delivery, &r); err != nil {
		return acceptResult{}, err
	}
	return result, nil
}
