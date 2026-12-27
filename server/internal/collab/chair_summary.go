package collab

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// A closing summary is a separate, approved chair turn. A stopped or superseded table
// cannot start one, even if a follow-up arrives on its original Feishu thread.

// ErrNoChair is a summary asked of a run that has no chair to write it.
var ErrNoChair = errors.New("collab: the run has no chair")

// PostChairSummary appends text as the chair's summary of runID, without changing the run.
func (e *Engine) PostChairSummary(ctx context.Context, groupID collabwire.GroupID, runID collabwire.GroupRunID, chairID collabwire.ParticipantID, text string) (collabwire.GroupMessage, error) {
	defer e.lock()()
	text = strings.TrimSpace(text)
	if text == "" {
		return collabwire.GroupMessage{}, fmt.Errorf("%w: empty summary", ErrInvalidInput)
	}
	g, ok, err := e.store.GetGroup(ctx, groupID)
	if err != nil {
		return collabwire.GroupMessage{}, err
	}
	if !ok {
		return collabwire.GroupMessage{}, fmt.Errorf("%w: group %s", ErrNotFound, groupID)
	}
	run, ok, err := e.store.GetRun(ctx, runID)
	if err != nil {
		return collabwire.GroupMessage{}, err
	}
	if !ok || run.GroupID != g.ID {
		return collabwire.GroupMessage{}, fmt.Errorf("%w: run %s", ErrNotFound, runID)
	}
	chair, isMember, err := e.store.GetMember(ctx, groupID, chairID)
	if err != nil {
		return collabwire.GroupMessage{}, err
	}
	if !isMember || chairID != run.Policy.ChairID {
		return collabwire.GroupMessage{}, fmt.Errorf("%w: %s in %s", ErrNotGroupMember, chairID, groupID)
	}
	now := e.now()
	stored, _, err := e.store.AppendMessage(ctx, collabwire.GroupMessage{
		ID:         collabwire.GroupMessageID(e.nextID("msg")),
		GroupID:    g.ID,
		RunID:      run.ID,
		Round:      run.CurrentRound,
		Epoch:      g.Epoch,
		Revision:   1,
		SenderID:   chair.ParticipantID,
		SenderName: chair.DisplayName,
		SenderKind: chair.Kind,
		Kind:       collabwire.GroupMessageKindChairSummary,
		Text:       text,
		CreatedAt:  now,
	})
	if err != nil {
		return collabwire.GroupMessage{}, err
	}
	e.emit(collabwire.CollabEvent{Kind: collabwire.CollabEventKindMessageAppended, GroupID: g.ID, RunID: run.ID,
		MessageID: stored.ID, Epoch: g.Epoch, At: now})
	return stored, nil
}

// SummaryRun is the roundtable a summary asked now is about: the group's latest one (active or not).
func (e *Engine) SummaryRun(ctx context.Context, groupID collabwire.GroupID) (collabwire.GroupRun, error) {
	runs, err := e.ListRuns(ctx, groupID)
	if err != nil {
		return collabwire.GroupRun{}, err
	}
	var latest *collabwire.GroupRun
	for i := range runs {
		if runs[i].Policy.Mode == collabwire.RunPolicyModeRoundtable && (latest == nil || !runs[i].StartedAt.Before(latest.StartedAt)) {
			latest = &runs[i]
		}
	}
	if latest == nil {
		return collabwire.GroupRun{}, fmt.Errorf("%w: no roundtable in group %s", ErrNotFound, groupID)
	}
	return *latest, nil
}

// Summarize has runID's chair write its closing summary, in the background; done (when not nil) is told how it
// ended. The caller has already stopped any turn in flight (the owner's takeover). language is the owner's
// language as a name (CollabChairSummary.Language).
func (x *Executor) Summarize(groupID collabwire.GroupID, runID collabwire.GroupRunID, language string, done func(error)) {
	x.askChair(groupID, runID, language, false, done)
}

// Advise asks runID's chair, in the background, whether another round is worth it. The answer is a message in the
// group; only the owner opens the round (Engine.NextRound).
func (x *Executor) Advise(groupID collabwire.GroupID, runID collabwire.GroupRunID, language string, done func(error)) {
	x.askChair(groupID, runID, language, true, done)
}

func (x *Executor) askChair(groupID collabwire.GroupID, runID collabwire.GroupRunID, language string, advice bool, done func(error)) {
	x.mu.Lock()
	if x.closed {
		x.mu.Unlock()
		if done != nil {
			done(context.Canceled)
		}
		return
	}
	x.wg.Add(1)
	x.mu.Unlock()
	go func() {
		defer x.wg.Done()
		err := x.chairTurn(groupID, runID, language, advice)
		if err != nil {
			x.logf("collab: chair of run %s (advice %t): %v", runID, advice, err)
		}
		if done != nil {
			done(err)
		}
	}()
}

// chairTurn gives runID's chair one turn: its closing summary, or its suggestion (advice). A summary that fails ends the
// run; a suggestion that fails leaves the decision with the owner. A restart ends the run either way, as for any turn
// under way.
func (x *Executor) chairTurn(groupID collabwire.GroupID, runID collabwire.GroupRunID, language string, advice bool) (result error) {
	ctx, e := x.ctx, x.engine
	run, err := e.GetRun(ctx, runID)
	if err != nil {
		return err
	}
	if run.GroupID != groupID || run.Policy.ChairID == "" {
		return ErrNoChair
	}
	g, err := e.GetGroup(ctx, groupID)
	if err != nil {
		return err
	}
	chair, ok, err := e.store.GetMember(ctx, groupID, run.Policy.ChairID)
	if err != nil {
		return err
	}
	if !ok || chair.Role != collabwire.GroupMemberRoleChair || !CanSpeakAtRoundtable(chair) {
		return ErrNoChair
	}
	permit, err := e.reserveChair(ctx, groupID, runID, chair.ParticipantID)
	if err != nil {
		return err
	}
	defer func() {
		if result == nil || x.ctx.Err() != nil {
			return
		}
		reason := collabwire.RunStopReasonDispatchFailed
		switch {
		case errors.Is(result, ErrDispatchDenied):
			reason = collabwire.RunStopReasonDispatchDenied
		case errors.Is(result, context.DeadlineExceeded):
			reason = collabwire.RunStopReasonTimeoutGuardrail
		case errors.Is(result, ErrGuardrailTripped):
			reason = collabwire.RunStopReasonCausalBudgetExhausted
		}
		if advice {
			ctx, cancel := context.WithTimeout(context.WithoutCancel(x.ctx), cancelTimeout)
			defer cancel()
			if err := e.dropAdvice(ctx, permit, reason); err != nil && !errors.Is(err, ErrStaleTurnPermit) {
				x.logf("collab: releasing the chair of run %s: %v", runID, err)
			}
			return
		}
		x.abandon(permit, reason, "chair did not finish")
	}()
	budget, err := e.TurnBudgetFor(ctx, permit)
	if err != nil {
		return err
	}
	if !budget.Allowed {
		return ErrGuardrailTripped
	}
	members, err := e.ListMembers(ctx, groupID)
	if err != nil {
		return err
	}
	msgs, err := e.roundtableMessages(ctx, run)
	if err != nil {
		return err
	}
	render, commit := prompts.RenderCollabChairSummary, e.commitChair
	if advice {
		render, commit = prompts.RenderCollabChairAdvice, e.commitAdvice
	}
	prompt := render(chairPrompt(g, run, chair, members, permit, msgs, language))
	turnCtx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	t := &inflightTurn{permit: permit, member: chair, cancel: stop}
	if !x.track(t) {
		return ErrStaleTurnPermit
	}
	defer x.untrack(t)
	out, err := x.send(turnCtx, collabwire.TurnDispatchRequest{Permit: permit, Member: chair, Prompt: prompt,
		Context: collabwire.TurnContextPack{Permit: permit, GroupName: g.Name, Topic: run.Topic, Agenda: run.Agenda}})
	x.mu.Lock()
	t.dispatched = false
	x.mu.Unlock()
	if err != nil && errors.Is(context.Cause(turnCtx), collabwire.ErrOwnerTookOver) {
		return fmt.Errorf("%w: %w", collabwire.ErrOwnerTookOver, err)
	}
	if err != nil {
		return err
	}
	text := strings.TrimSpace(out.Text)
	if errors.Is(context.Cause(turnCtx), collabwire.ErrOwnerTookOver) {
		return x.fileLateSummary(permit, text)
	}
	if err := turnCtx.Err(); err != nil {
		return err
	}
	if text == "" {
		return fmt.Errorf("%w: the chair gave no answer", ErrInvalidInput)
	}
	tokens := out.Tokens
	if tokens <= 0 {
		tokens = EstimateTokens(prompt) + EstimateTokens(text)
	}
	commitCtx, commitCancel := context.WithTimeout(context.WithoutCancel(ctx), cancelTimeout)
	defer commitCancel()
	if err := commit(commitCtx, permit, text, tokens); !errors.Is(err, ErrStaleTurnPermit) {
		return err
	}
	return x.fileLateSummary(permit, text) // the takeover was saved while the answer was on its way here
}

// fileLateSummary keeps what the chair answered after the owner took over: a late reply like any member's, never a
// summary. The engine accepts it only from the turn the takeover revoked.
func (x *Executor) fileLateSummary(permit collabwire.TurnPermit, text string) error {
	if text != "" {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(x.ctx), cancelTimeout)
		defer cancel()
		if _, err := x.engine.SubmitTurn(ctx, collabwire.SubmitTurnRequest{Permit: permit, Text: text}); err != nil {
			return err
		}
	}
	return fmt.Errorf("%w: %w", collabwire.ErrOwnerTookOver, context.Canceled)
}

// roundtableMessages is what the chair sums up: run's own messages, and what the owner wrote in the group while it ran.
// A message posted during a roundtable starts no turn, so it carries no run; the speakers already read it as a recent
// group message. Messages of other runs, and from before this one started, stay out.
func (e *Engine) roundtableMessages(ctx context.Context, run collabwire.GroupRun) ([]collabwire.GroupMessage, error) {
	all, err := e.listAllMessages(ctx, run.GroupID)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(all, func(m collabwire.GroupMessage) bool {
		during := m.RunID == "" && m.SenderKind == collabwire.ParticipantKindHuman && !m.CreatedAt.Before(run.StartedAt)
		return m.RunID != run.ID && !during
	}), nil
}

// The summary is dispatched by Summarize, so notify observers without issuing a
// second ordinary statement. Persist the permit before asking for approval.
func (e *Engine) reserveChair(ctx context.Context, groupID collabwire.GroupID, runID collabwire.GroupRunID, chair collabwire.ParticipantID) (collabwire.TurnPermit, error) {
	defer e.lock()()
	var empty collabwire.TurnPermit
	g, err := e.GetGroup(ctx, groupID)
	if err != nil {
		return empty, err
	}
	run, err := e.GetRun(ctx, runID)
	if err != nil {
		return empty, err
	}
	if run.GroupID != g.ID || run.Epoch != g.Epoch || g.ActiveRunID != run.ID || run.Status != collabwire.GroupRunStatusRunning ||
		run.ActiveTurn != nil || run.Policy.ChairID != chair || run.RoundtablePhase != collabwire.RoundtablePhaseFeedbackWindow {
		return empty, ErrInvalidTransition
	}
	now := e.now()
	run = afterOwnerWait(run, now)
	permit := e.issuePermitLocked(groupID, runID, run.Epoch, chair, run.CurrentRound, now, run.DeadlineAt)
	run.ActiveTurn = &permit
	run.UpdatedAt = now
	if err := e.store.PutRun(ctx, run); err != nil {
		return empty, err
	}
	e.emit(collabwire.CollabEvent{Kind: collabwire.CollabEventKindPhaseChanged, GroupID: groupID, RunID: runID, TurnID: permit.TurnID, Epoch: permit.Epoch, Detail: string(collabwire.RoundtablePhaseChairEval), At: now})
	return permit, nil
}

func (e *Engine) commitChair(ctx context.Context, permit collabwire.TurnPermit, text string, tokens int) error {
	defer e.lock()()
	return e.commitTurnChange(func() error {
		run, err := e.GetRun(ctx, permit.RunID)
		if err != nil {
			return err
		}
		if run.ActiveTurn == nil || !collabwire.PermitMatches(*run.ActiveTurn, permit) {
			return ErrStaleTurnPermit
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		// A summary that crosses the budget is kept and charged, as a member's answer is: it ends the run, so nothing
		// is handed on, and the group's next turn is refused before it is dispatched.
		if _, err := e.chargeBudgetLocked(ctx, permit.GroupID, permit.RunID, tokens, e.now()); err != nil {
			return err
		}
		summary, todos, card := linkProposals(text)
		_, err = e.chairEvaluateLocked(ctx, collabwire.ChairDecisionRequest{GroupID: permit.GroupID, RunID: permit.RunID, ChairID: permit.SpeakerID,
			Converged: true, Summary: summary, ProposedTodoIDs: todos, ProposedCardRef: card}, permit.TurnID)
		return err
	})
}

// chairPrompt is what the chair's prompts are made from: roundtableMessages, that is the statements, the owner's words and
// earlier summaries; never relay drafts, system lines or replies that came back after a takeover.
func chairPrompt(g collabwire.Group, run collabwire.GroupRun, chair collabwire.GroupMember, members []collabwire.GroupMember,
	permit collabwire.TurnPermit, msgs []collabwire.GroupMessage, language string) prompts.CollabChairSummary {
	names := map[collabwire.ParticipantID]string{}
	for _, m := range members {
		names[m.ParticipantID] = m.DisplayName
	}
	s := prompts.CollabChairSummary{GroupName: g.Name, Topic: run.Topic, ChairName: chair.DisplayName, RunID: string(run.ID),
		TurnID: string(permit.TurnID), Agenda: slices.Clone(run.Agenda), Language: language}
	for _, m := range msgs {
		if m.CreatedAt.Before(run.StartedAt) || m.ReturnedAfterTakeover {
			continue
		}
		switch m.Kind {
		case collabwire.GroupMessageKindStatement, collabwire.GroupMessageKindHandoff, collabwire.GroupMessageKindChairSummary:
		default:
			continue
		}
		sender := m.SenderName
		if sender == "" {
			sender = names[m.SenderID]
		}
		l := prompts.CollabTurnLine{ID: string(m.ID), Revision: max(1, m.Revision), RunID: string(m.RunID), Sender: sender, Text: m.Text}
		for _, a := range collabwire.ActiveAnnotationsForRevision(m) {
			by := names[a.ActorID]
			if by == "" {
				by = string(a.ActorID)
			}
			l.Notes = append(l.Notes, prompts.CollabTurnNote{ID: string(a.ID), Kind: string(a.Kind), By: by, Text: a.Text})
		}
		s.Messages = append(s.Messages, l)
	}
	return s
}
