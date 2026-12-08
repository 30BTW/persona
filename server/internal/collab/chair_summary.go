package collab

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/prompts"
)

// The chair's closing summary on the owner's request (#24839): the owner says "summary" and the run's chair writes it.
// A roundtable waiting for the chair's evaluation is closed by it as converged (ChairEvaluate); any other run (one the
// owner took over, a linear hand-off after it) gets the summary as a chair_summary message of its own, which changes
// no run. Either way it is one message from the chair, so whatever reads the log sees it the same way.

// ErrNoChair is a summary asked of a run that has no chair to write it.
var ErrNoChair = errors.New("collab: the run has no chair")

// summaryWait bounds how long the chair may take over a summary.
const summaryWait = 10 * time.Minute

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
	if !isMember {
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
		err := x.summarize(groupID, runID, language)
		if err != nil {
			x.logf("collab: summary of run %s: %v", runID, err)
		}
		if done != nil {
			done(err)
		}
	}()
}

func (x *Executor) summarize(groupID collabwire.GroupID, runID collabwire.GroupRunID, language string) error {
	ctx, cancel := context.WithTimeout(x.ctx, summaryWait)
	defer cancel()
	e := x.engine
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
	if !ok {
		return ErrNoChair
	}
	members, err := e.ListMembers(ctx, groupID)
	if err != nil {
		return err
	}
	msgs, err := e.listAllMessages(ctx, groupID)
	if err != nil {
		return err
	}
	permit := collabwire.TurnPermit{GroupID: groupID, RunID: runID, Epoch: g.Epoch, SpeakerID: chair.ParticipantID,
		Round: run.CurrentRound, TurnID: collabwire.GroupTurnID(fmt.Sprintf("summary_%s_%d", runID, g.Epoch)), IssuedAt: e.now()}
	prompt := renderChairSummaryPrompt(g, run, chair, members, permit, msgs, language)
	out, err := x.transport.DispatchTurn(ctx, collabwire.TurnDispatchRequest{Permit: permit, Member: chair, Prompt: prompt,
		Context: collabwire.TurnContextPack{Permit: permit, GroupName: g.Name, Topic: run.Topic, Agenda: run.Agenda}})
	text := strings.TrimSpace(out.Text)
	if err != nil && text == "" {
		return err
	}
	if text == "" {
		return fmt.Errorf("%w: the chair gave no summary", ErrInvalidInput)
	}
	saveCtx, saveCancel := context.WithTimeout(context.WithoutCancel(ctx), cancelTimeout)
	defer saveCancel()
	if cur, err := e.GetRun(saveCtx, runID); err == nil && cur.Status == collabwire.GroupRunStatusRunning &&
		cur.Policy.Mode == collabwire.RunPolicyModeRoundtable && cur.ActiveTurn == nil {
		if _, err := e.ChairEvaluate(saveCtx, collabwire.ChairDecisionRequest{GroupID: groupID, RunID: runID,
			ChairID: chair.ParticipantID, Converged: true, Summary: text}); err == nil {
			return nil
		} else if !errors.Is(err, ErrInvalidTransition) {
			return err
		}
	}
	_, err = e.PostChairSummary(saveCtx, groupID, runID, chair.ParticipantID, text)
	return err
}

// renderChairSummaryPrompt is the chair's summary prompt over the group's messages since the roundtable started: its
// statements, the owner's words, the hand-offs the owner asked for after a takeover and earlier summaries; never relay
// drafts, system lines or replies that came back after a takeover.
func renderChairSummaryPrompt(g collabwire.Group, run collabwire.GroupRun, chair collabwire.GroupMember, members []collabwire.GroupMember,
	permit collabwire.TurnPermit, msgs []collabwire.GroupMessage, language string) string {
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
	return prompts.RenderCollabChairSummary(s)
}
