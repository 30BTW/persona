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
	return agentdelivery.HandBlockedStep(ctx, decisionReceiptHost{s}, &s.decisionSends, id, asked, timeKeyLayout, acceptance.ErrRoundOver,
		func() (*agentdelivery.DecisionAnswerReceipt, error) {
			a, err := s.blockedDecisionAnswer(ctx, id, asked)
			if err != nil || a == nil {
				return nil, err
			}
			return a.Answer, nil
		},
		func(at time.Time, r agentdelivery.DecisionAnswerReceipt) (acceptResult, error) {
			return s.recordedDeliveryFailure(ctx, id, at, r, errors.New(r.LastError))
		})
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
	_, _, imgDigest := taskapp.DecisionReplyImagesFromContext(ctx)
	fullText := ""
	if len(rawText) > 0 {
		fullText = rawText[0]
	}
	res, err := agentdelivery.ReplayDecision(&s.decisionSends, id, a.AskedAt, a.Answer, a.Recommend, choice, fullText, imgDigest, a.Blocked(), errAnswerRecorded(a), errDecisionOption,
		func(mode string) error { return permconfirm.CheckReplayExecutionMode(ctx, mode) },
		func() error {
			if err := s.userDecided(ctx, id, a.AskedAt); err != nil && !errors.Is(err, db.ErrTodoStateConflict) {
				return err
			}
			return nil
		},
		func() (acceptResult, error) { return s.reconcileDecisionAnswer(ctx, id, a) },
		func() acceptResult { return decisionAnswerResult(a) })
	return res, true, err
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
	successor, _ := ctx.Value(successorRuntimeKey{}).(string)
	storedImgs, _, imgDigest := taskapp.DecisionReplyImagesFromContext(ctx)
	imagesKey := taskapp.DecisionReplyAskKey(a.AskedAt)
	var recorded acceptance.Ask
	return agentdelivery.CommitRecordedAnswer(&s.decisionSends, id, a.AskedAt, decisionReceiptKey(a.AskedAt), row, relayText, answer, successor,
		agentdelivery.OptionGrantsExecute(a.Options, answer), len(storedImgs), imgDigest, at, func() string { return "dec_" + randomHex(8) },
		func(rowID string) *assistantwire.TodoOwnerAttestation {
			return s.attestationForAnswer(ctx, cur, a, answer, rowID)
		},
		acceptance.ErrRoundOver, acceptance.ErrStore, errRecordedChoice, s.logf,
		func(r db.TodoDecisionRow, rec *agentdelivery.DecisionAnswerReceipt) (db.TodoDecisionRow, bool, error) {
			commitCtx, images, apart := s.tasks.replyImages.BindDecisionCommit(ctx, s.todoDB(), imagesKey)
			var first bool
			var err error
			recorded, r, first, err = s.accept.RecordAnswer(commitCtx, s.todoDB(), a.AskedAt, r, rec, func() error {
				if !apart {
					return nil
				}
				return s.tasks.replyImages.Save(ctx, s.store(), id, imagesKey, images)
			})
			return r, first, err
		},
		func(r db.TodoDecisionRow, first bool) error {
			if first && s.todoDB() != nil {
				s.decisionInserted(ctx, r)
			}
			s.askChanged(ctx)
			s.todoPushOver(id)
			s.updateAskCards(ctx, id, recorded)
			if err := s.userDecided(ctx, id, a.AskedAt); err != nil && !errors.Is(err, db.ErrTodoStateConflict) {
				return err
			}
			if first {
				s.ownerDecided(id, r.ID, a.WhyOwner)
				s.decisionsChanged(ctx, id, at)
			}
			return nil
		},
		func() (acceptResult, string, error) {
			res, err := s.deliverDecisionAnswerOnce(ctx, id, a.AskedAt)
			return res, res.delivery, err
		},
		func() { s.redrawAskCards(ctx, id) })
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
	readonlyHandoff := false
	if receipt.ExecutionMode != "" {
		pred, found := s.todoPredecessor(ctx, t)
		readonlyHandoff = found && pred.agent.active() && pred.executionNeedsApproval() &&
			pred.agent.SessionID == receipt.SourceSession && pred.agent.MachineID == receipt.SourceMachine
	}
	grantsExecute := receipt.GrantsExecute || agentdelivery.OptionGrantsExecute(a.Options, cmp.Or(receipt.Answer, receipt.Choice))
	if (grantsExecute || readonlyHandoff) && a.Check == "" && a.OutsideID == "" {
		return deliverExecuteGatedDecision(ctx, s, t, a, receipt, askedAt, readonlyHandoff)
	}
	return s.submitDecision(ctx, t, a, receipt)
}
func deliverExecuteGatedDecision(ctx context.Context, s *Service, t Todo, a *acceptance.Ask, receipt agentdelivery.DecisionAnswerReceipt, askedAt time.Time, readonlyHandoff bool) (acceptResult, error) {
	id, supervisor := t.ID, cmp.Or(supervisorOf(t), t.Origin)
	targets, siblingOverlap := executeWakeTargetsAndOverlap(ctx, s, t, a, supervisor)
	ops := decisionAskOps{decisionReceiptHost: decisionReceiptHost{s}, id: id, t: t, a: a}
	return agentdelivery.DeliverExecuteGated(ctx, ops, s.decisionSends.ExecuteGate(), time.Now(), id, askedAt, decisionReceiptKey(askedAt), supervisor, targets, siblingOverlap, readonlyHandoff, receipt, s.scheduleDecisionAnswer,
		func() (string, error) {
			return permconfirm.ExecutionHandoff(ctx, s.todoDB(), id, decisionReceiptKey(askedAt), receipt.ExecutionMode, receipt.SourceMachine, receipt.SourceSession)
		},
		func(sigKey, detail string) {
			g := superviseSignal{Todo: id, Kind: sigIdle, Key: sigKey, Handoff: true, Detail: detail}
			if !readonlyHandoff && supervisor != "" && supervisor != s.settings(ctx).Main {
				g.To = supervisor
			}
			s.signal(g)
		},
		func(res acceptResult, err error) bool {
			return agentdelivery.ShouldReleaseWorkerGate(res.delivery, writeDelivered(err), res.undelivered != nil, err)
		},
		acceptResult{taken: true, delivery: decisionAnswerPending}, acceptResult{taken: true, supervisorHandled: true})
}
func releaseExecuteWakeTodo(s *Service, id string) {
	s.decisionSends.ExecuteGate().ReleaseTodo(time.Now(), id, s.scheduleDecisionAnswer)
}
func executeWakeTargetsAndOverlap(ctx context.Context, s *Service, t Todo, a *acceptance.Ask, supervisor string) ([]string, bool) {
	todos, asks := []Todo{t}, []*acceptance.Ask{a}
	if supervisor != "" {
		open, _ := s.todos.read(ctx, nil, func(other *Todo) bool {
			return other.ID != t.ID && other.DoneAt == nil && !other.Cancelled() && cmp.Or(supervisorOf(*other), other.Origin) == supervisor
		})
		for _, other := range open {
			if oa, ok := s.accept.Ask(other.ID); ok && oa.Check == "" && oa.OutsideID == "" &&
				(oa.Open(taskFacts(other)) && oa.RecheckAt.IsZero() && !ownerDecisionReturned(other.Supervision) && agentdelivery.AskHasGrantOption(oa.Options) ||
					oa.Answer != nil && oa.Answer.GrantsExecute && oa.Answer.Delivery == decisionAnswerPending) {
				cp := oa
				todos, asks = append(todos, other), append(asks, &cp)
			}
		}
	}
	all := targetsForTodos(ctx, s, todos, asks)
	return all[0], slices.ContainsFunc(all[1:], func(peer []string) bool { return agentdelivery.TargetsOverlap(all[0], peer) })
}
func targetsForTodos(ctx context.Context, s *Service, todos []Todo, asks []*acceptance.Ask) [][]string {
	ids := make([]string, len(todos))
	for i, t := range todos {
		ids[i] = t.ID
	}
	reposByTodo, stages := s.loadOpenTodoRepositories(ctx, ids), s.stages().All(ctx)
	out := make([][]string, len(todos))
	for i, t := range todos {
		var repoPath, fallbackMachine, fallbackDir, askLink string
		var askLinks []proto.TodoCardLink
		if asks[i] != nil {
			askLink, askLinks = asks[i].Link, asks[i].Links
		}
		if t.PlanID != "" {
			if p, idx, err := s.currentPlanAssignment(ctx, t); err == nil && p != nil && idx >= 0 && idx < len(p.Tasks) {
				pt := p.Tasks[idx]
				repoPath, fallbackMachine, fallbackDir = taskapp.RepoPathKey(pt.Machine, pt.Repo), pt.Machine, taskRunDir(pt)
				if pt.WorkspaceResolved != nil && pt.WorkspaceResolved.Path != "" {
					fallbackMachine, fallbackDir = cmp.Or(pt.WorkspaceResolved.Machine, pt.Machine), pt.WorkspaceResolved.Path
				}
			}
		}
		if fallbackDir == "" {
			if pred, ok := s.todoPredecessor(ctx, t); ok {
				fallbackMachine, fallbackDir = pred.agent.MachineID, pred.cwd()
			}
		}
		out[i] = agentdelivery.ExtractTodoExecuteTargets(reposByTodo[t.ID], t.PRURL, stages[t.ID].PR, t.PRs, func(add func(string)) {
			for _, pr := range t.OtherPRs {
				add(pr.URL)
			}
		}, askLink, askLinks, repoPath, t.ResourceLock, fallbackMachine, fallbackDir)
	}
	return out
}
func acquireSupervisorExecuteScope(ctx context.Context, s *Service, supervisor string, matched []Todo) {
	if supervisor == "" {
		return
	}
	var todos []Todo
	var asks []*acceptance.Ask
	for _, t := range matched {
		if a, ok := s.accept.Ask(t.ID); ok && a.Check == "" && a.OutsideID == "" && agentdelivery.AskHasGrantOption(a.Options) {
			cp := a
			todos, asks = append(todos, t), append(asks, &cp)
		}
	}
	if len(todos) > 0 {
		all := targetsForTodos(ctx, s, todos, asks)
		s.decisionSends.ExecuteGate().AcquireCoordinator(time.Now(), supervisor, func(add func(string, []string)) {
			for i, t := range todos {
				add(t.ID, all[i])
			}
		}, s.scheduleDecisionAnswer)
	}
}
func (s *Service) confirmDecision(ctx context.Context, id string, a *acceptance.Ask, r agentdelivery.DecisionAnswerReceipt) (acceptResult, error) {
	return agentdelivery.ConfirmReceipt(ctx, decisionAskOps{decisionReceiptHost: decisionReceiptHost{s}, id: id, a: a}, id, a.AskedAt, r, acceptSucceeded)
}
func (s *Service) recordedDeliveryFailure(ctx context.Context, id string, askedAt time.Time, receipt agentdelivery.DecisionAnswerReceipt, sendErr error) (acceptResult, error) {
	ops := decisionAskOps{decisionReceiptHost: decisionReceiptHost{s}, id: id}
	return agentdelivery.RecordFailure(ctx, ops, id, askedAt, receipt, sendErr, nodeRefusal(sendErr), writeDelivered(sendErr),
		clip(oneLine(i18n.Localize(sendErr, s.botLang(ctx))), 300), func() { releaseExecuteWakeTodo(s, id) },
		func(choice string, cause error) (acceptResult, error, error) {
			res, err := s.decisionNotDelivered(ctx, id, askedAt, choice, cause)
			return res, res.undelivered, err
		},
		func(e error) acceptResult { return acceptResult{taken: true, delivery: "blocked", undelivered: e} })
}

func (s *Service) scheduleDecisionAnswer(id string, askedAt time.Time) {
	s.decisionSends.Schedule(agentdelivery.SendKey(id, askedAt), 3*time.Minute, func(ctx context.Context) {
		if err := s.deliverRecordedDecision(ctx, id, askedAt); err != nil {
			s.logf("task %s: recorded decision delivery: %v", id, err)
		}
	})
}

type decisionReceiptHost struct{ s *Service }

func (h decisionReceiptHost) CallNode(ctx context.Context, m, method string, params, out any) error {
	return h.s.call(ctx, m, method, params, out)
}
func (h decisionReceiptHost) Sessions(ctx context.Context, m string) []proto.Session {
	return h.s.decisionRecipientSessions(ctx, m)
}
func (h decisionReceiptHost) Lang(ctx context.Context) i18n.Lang { return h.s.botLang(ctx) }
func (h decisionReceiptHost) OpenTodo(id string) bool {
	t, ok := h.s.todoNow(id)
	return ok && t.DoneAt == nil
}
func (h decisionReceiptHost) ReleaseTempLink(ctx context.Context, id string, r *agentdelivery.DecisionAnswerReceipt, p func(*agentdelivery.DecisionAnswerReceipt, *agentdelivery.DecisionAnswerReceipt) error) {
	h.s.releaseTemporaryLink(ctx, id, r, p)
}
func (h decisionReceiptHost) Writer(ctx context.Context, id string, at time.Time) func(*agentdelivery.DecisionAnswerReceipt, *agentdelivery.DecisionAnswerReceipt) error {
	return h.s.decisionWriter(ctx, id, at)
}
func (h decisionReceiptHost) WithdrawHandoff(ctx context.Context, id string, at time.Time, choice string) bool {
	return h.s.withdrawDecisionHandoff(ctx, id, at, choice)
}
func (h decisionReceiptHost) HandUndelivered(ctx context.Context, id string, at time.Time, choice string, cause error, hasImages bool) bool {
	return h.s.handUndeliveredDecision(ctx, id, at, choice, cause, hasImages)
}
func (h decisionReceiptHost) UpdateDelivery(ctx context.Context, id string, at time.Time, r agentdelivery.DecisionAnswerReceipt) error {
	return h.s.updateDecisionAnswerDelivery(ctx, id, at, r)
}
func (h decisionReceiptHost) TellDelivery(id string, at time.Time, d string) {
	h.s.tellAnswerDelivery(id, at, d)
}
func (h decisionReceiptHost) RedrawCards(ctx context.Context, id string) { h.s.redrawAskCards(ctx, id) }
func (h decisionReceiptHost) ReplacedKeepsLink(id string, r *agentdelivery.DecisionAnswerReceipt, over bool) bool {
	return h.s.accept.ReplacedKeepsLink(id, r, over)
}
func (h decisionReceiptHost) SettleReplaced(ctx context.Context, id string, was, next agentdelivery.DecisionAnswerReceipt) (bool, error) {
	return h.s.accept.SettleReplaced(ctx, id, was, next)
}
func (h decisionReceiptHost) Logf(f string, args ...any) { h.s.logf(f, args...) }

func (s *Service) deliverRecordedDecision(ctx context.Context, id string, askedAt time.Time) error {
	a, err := s.storedDecisionAnswer(ctx, id, askedAt.Format(timeKeyLayout))
	if err != nil || a == nil {
		return err
	}
	return agentdelivery.DeliverRecorded(ctx, decisionReceiptHost{s}, id, askedAt, a.Answer, a.AcceptedAt,
		func(r *agentdelivery.DecisionAnswerReceipt) (string, error) {
			cp := *a
			cp.Answer = r
			res, err := s.reconcileDecisionAnswer(ctx, id, &cp)
			return res.delivery, err
		},
		func() (*agentdelivery.DecisionAnswerReceipt, time.Time, error) {
			next, err := s.storedDecisionAnswer(ctx, id, askedAt.Format(timeKeyLayout))
			if err != nil || next == nil {
				return nil, time.Time{}, err
			}
			a = next
			return next.Answer, next.AcceptedAt, nil
		})
}

func (s *Service) followReplacedAnswer(ctx context.Context, id string, r agentdelivery.DecisionAnswerReceipt) {
	if s.ensureTodosLoaded(ctx) == nil {
		agentdelivery.FollowReplaced(ctx, decisionReceiptHost{s}, id, r)
	}
}
func (s *Service) releaseTemporaryLink(ctx context.Context, id string, r *agentdelivery.DecisionAnswerReceipt, persist func(_, _ *agentdelivery.DecisionAnswerReceipt) error) {
	agentdelivery.CleanupTemporaryLink(r, func(mid, sid string, at time.Time) error {
		return s.rollbackResumeTodo(context.WithoutCancel(ctx), id, mid, sid, at)
	}, persist)
}

type decisionAskOps struct {
	decisionReceiptHost
	id string
	t  Todo
	a  *acceptance.Ask
}

func (o decisionAskOps) Confirm(ctx context.Context, r agentdelivery.DecisionAnswerReceipt) (acceptResult, error) {
	return o.s.confirmDecision(ctx, o.id, o.a, r)
}
func (o decisionAskOps) DeliverOnce(ctx context.Context) (acceptResult, error) {
	return o.s.deliverDecisionAnswerOnce(ctx, o.id, o.a.AskedAt)
}
func (o decisionAskOps) RecordFailure(ctx context.Context, r agentdelivery.DecisionAnswerReceipt, cause error) (acceptResult, error) {
	return o.s.recordedDeliveryFailure(ctx, o.id, o.a.AskedAt, r, cause)
}
func (o decisionAskOps) FinishObserved(ctx context.Context, r agentdelivery.DecisionAnswerReceipt, cause error) (acceptResult, error) {
	return o.s.finishObservedDecision(ctx, o.id, o.a, r, cause)
}
func (o decisionAskOps) Submit(ctx context.Context, r agentdelivery.DecisionAnswerReceipt) (acceptResult, error) {
	return o.s.submitDecision(ctx, o.t, o.a, r)
}
func (o decisionAskOps) ResultOf(r agentdelivery.DecisionAnswerReceipt) acceptResult {
	return decisionAnswerResult(&acceptance.Ask{Answer: &r})
}
func (o decisionAskOps) CurrentResult() acceptResult { return decisionAnswerResult(o.a) }
func (o decisionAskOps) Reason(ctx context.Context, err error) string {
	return decisionNotDeliveredReason(err, o.s.botLang(ctx))
}

// Restarts and explicit retries use the same receipt and echo policy.
func (s *Service) reconcileDecisionAnswer(ctx context.Context, id string, a *acceptance.Ask) (acceptResult, error) {
	r := *a.Answer
	t, ok := s.todoNow(id)
	ops := decisionAskOps{decisionReceiptHost: decisionReceiptHost{s}, id: id, t: t, a: a}
	return agentdelivery.ReconcileReceipt(ctx, ops, id, a.AskedAt, decisionReceiptKey(a.AskedAt), &r, ok, acceptance.ErrRoundOver,
		func(rec *agentdelivery.DecisionAnswerReceipt) error {
			return agentdelivery.ConfirmLegacyAgents(ctx, rec, t.Agents, a.AcceptedAt,
				func(ag TodoAgent) (string, string, time.Time, *time.Time) {
					return ag.MachineID, ag.SessionID, ag.LinkedAt, ag.ReleasedAt
				},
				func(sid string) string {
					return taskapp.DecisionSendClientMsgIDWithImages(id, a.AskedAt, sid, rec.RelayText, rec.ImageDigest)
				},
				s.call, s.decisionWriter(ctx, id, a.AskedAt))
		},
		func(rec *agentdelivery.DecisionAnswerReceipt) (bool, error) {
			_, found, err := s.decisionRecipient(ctx, id, a, rec)
			return found, err
		})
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
	s.decisionSends.ExecuteGate().Expire(time.Now(), s.scheduleDecisionAnswer)
	eligible, replaced := s.accept.Replays(ctx, retell, func(id string, r agentdelivery.DecisionAnswerReceipt) {
		s.decisionSends.Schedule(agentdelivery.SendKey(id, r.DecisionAskedAt), time.Minute, func(ctx context.Context) { s.followReplacedAnswer(ctx, id, r) })
	})
	agentdelivery.ReplayReplacedReceipts(replaced, retell, s.tellAnswerDelivery)
	for id, ask := range eligible {
		agentdelivery.ReplayPendingReceipt(ctx, decisionReceiptHost{s}, id, ask.AskedAt, ask.Answer, retell, s.scheduleDecisionAnswer)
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

func (s *Service) observeDecision(ctx context.Context, t Todo, a *acceptance.Ask, row db.TodoDecisionRow, option, text string, relay bool) (acceptResult, error) {
	settlement, _ := ctx.Value(supervisorDecisionSettlementKey{}).(supervisorSettle)
	ops := decisionAskOps{decisionReceiptHost: decisionReceiptHost{s}, id: t.ID, t: t, a: a}
	return agentdelivery.ObserveDecision(ctx, ops, &s.decisionSends, t.ID, a.AskedAt, a.Answer, row, decisionReceiptKey(a.AskedAt), option, text, cmp.Or(settlement.block, "none"), relay,
		acceptance.ErrRoundOver, errRecordedChoice,
		func() error { return s.requireUnrecordedDecision(ctx, t.ID, a.AskedAt) },
		func(r *agentdelivery.DecisionAnswerReceipt) error {
			return s.accept.Intend(ctx, t.ID, a.AskedAt, nil, r)
		},
		func() (acceptResult, error) { return s.reconcileDecisionAnswer(ctx, t.ID, a) })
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
	feedItemID, early, hasEarly, err := agentdelivery.RouteDecisionSend(&r,
		func() (string, error) {
			it, e := s.routeToTaskAs(send, t.Origin, t.ID, r.RelayText, relay, r.Answer, guard)
			return it.ID, e
		},
		func() (string, bool, error) {
			worker, found, rerr := s.decisionRecipient(ctx, t.ID, a, &r)
			if rerr != nil {
				return "", true, rerr
			}
			pinned := agentdelivery.PinDecisionSession(worker, r.ProbeSession)
			link, linked := ownerAnswerLink(t, pinned)
			ownerCtx := s.withDecisionLink(withOwnerDecisionAnswer(send), t.ID, pinned, link)
			return agentdelivery.DispatchResumeWorker(&r, worker, found, linked, link.SessionID, link.ReleasedAt != nil, stoppedAgent(worker),
				func() bool { return s.bindDecision(ctx, t.ID, a, &r, true) },
				func(p proto.Session) (string, error) {
					if e := agentdelivery.BindLiveDecisionResume(ownerCtx, worker); e != nil {
						return "", e
					}
					it, e := s.sendToTaskAgent(ownerCtx, t.Origin, t.ID, p, r.RelayText, relay, r.Answer, guard)
					return it.ID, e
				},
				func(p proto.Session) (string, error) {
					owner, _ := ownerAnswerContext(ownerCtx)
					owner.relay, owner.answer = relay, r.Answer
					it, _, e := s.resumeForOwnerAnswer(ownerCtx, t, p, r.RelayText, guard, owner)
					return it.ID, e
				},
				answerResumeCanTakeOver, agentUnavailable("assistant-tasks.route_agents_stopped"))
		},
		func() (string, bool, bool, error) {
			live, _ := filterTaskRouteAgents(s.taskAgents(ctx, t), true)
			return agentdelivery.DispatchLiveWorker(&r, live,
				func() bool { return s.bindDecision(ctx, t.ID, a, &r, true) },
				func(w proto.Session) (string, error) {
					it, e := s.sendToTaskAgent(send, t.Origin, t.ID, w, r.RelayText, relay, r.Answer, guard)
					return it.ID, e
				},
				func() (bool, error) { return s.preflightUnlistedRefusal(send, t, a, &r) })
		},
		func() acceptResult { return decisionAnswerResult(a) })
	if hasEarly {
		return early, err
	}
	_, unconfirmed := errors.AsType[*completedNodeWriteError](err)
	ops := decisionAskOps{decisionReceiptHost: decisionReceiptHost{s}, id: t.ID, t: t, a: a}
	return agentdelivery.SettleSubmit(ctx, ops, t.ID, a.AskedAt, r, a.Answer, feedItemID, err,
		unconfirmed || errors.Is(err, agentdelivery.ErrDecisionResumePending),
		errors.Is(err, acceptance.ErrStore) || errors.Is(err, acceptance.ErrRoundOver), writeDelivered(err) == "yes", handback)
}
func (s *Service) finishObservedDecision(ctx context.Context, id string, a *acceptance.Ask, r agentdelivery.DecisionAnswerReceipt, sendErr error) (acceptResult, error) {
	if t, ok := s.todoNow(id); !ok || t.DoneAt != nil || a.Stale(taskFacts(t)) || !r.ValidFor(id, decisionReceiptKey(a.AskedAt)) {
		return acceptResult{}, acceptance.ErrRoundOver
	}
	return agentdelivery.FinishObserved(ctx, s.todoDB(), r, a.Recommend, acceptance.TextAgent, acceptance.TextRecorded, sendErr,
		func(row db.TodoDecisionRow) {
			s.decisionInserted(ctx, row)
			s.ownerDecided(id, row.ID, a.WhyOwner)
			s.decisionsChanged(ctx, id, row.CreatedAt)
		},
		func(choice string, cause error) (acceptResult, string, error) {
			res, err := s.decisionNotDelivered(ctx, id, a.AskedAt, choice, cause)
			return res, decisionNotDeliveredReason(res.undelivered, s.botLang(ctx)), err
		},
		func() error { return s.userDecided(ctx, id, a.AskedAt) },
		func(chosen, delivery string, rec *agentdelivery.DecisionAnswerReceipt) error {
			return s.endAsk(ctx, id, a.AskedAt, "", chosen, delivery, rec)
		},
		acceptSucceeded)
}
