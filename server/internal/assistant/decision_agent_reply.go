package assistant

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/decisionformat"
	"github.com/nwverse/persona/server/internal/assistant/ownerwords"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/turnread"
	"github.com/nwverse/persona/server/internal/closeout"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript"
)

// hookPromptSyncWait: how long after its hook a prompt is looked for in the transcript before the node's prompt_source
// stands (agentDecisionPrompt).
var hookPromptSyncWait = 15 * time.Second

// hookPromptRetry: how often an unread prompt is looked for again within hookPromptSyncWait (var for tests).
var hookPromptRetry = time.Second

// hookPromptAllowsDecision is the hub-side backstop for the hook path, whose event carries no
// prompt text. The node classifies prompt_source precisely once it knows side conversations;
// this catches an older node that still reports one as "user", and another session's message, whose
// sender the hook does not name. It blocks only on concrete provenance evidence (turnread.OwnerPrompted):
// if the node cannot be asked, or the turn has not synced yet (seen false), the node's classification
// stands, so a genuine owner reply still settles.
func (s *Service) hookPromptAllowsDecision(ctx context.Context, r SessionRef, at time.Time) (allow, seen bool) {
	var res struct {
		Items []proto.Item `json:"items"`
	}
	cctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := s.call(cctx, r.MachineID, DeviceSessionItems, map[string]any{"session_id": r.SessionID, "turns": 1, "lazy_images": true}, &res); err != nil {
		return true, false
	}
	owner, seen := turnread.OwnerPrompted(res.Items, at)
	return owner || !seen, seen
}

// priorDecisionReply anchors the scan to the Agent's actual question, within this task's current round.
// The reviewer can quote it when the card's reason paraphrases it.
func (s *Service) priorDecisionReply(ctx context.Context, t Todo, question string) *acceptance.DecisionAgentReply {
	ag := lastAgent(t)
	if ag.SessionID == "" || ag.ReleasedAt != nil || ag.DismissedAt != nil || t.AgentAborted(ag.MachineID, ag.SessionID) {
		return nil
	}
	since := later(t.CreatedAt, t.ReopenedAt)
	since = later(since, &ag.LinkedAt)
	if r := triageLatestReview(t.Supervision); r != nil {
		since = later(since, &r.At)
	}
	var res struct {
		Items []proto.Item `json:"items"`
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := s.call(ctx, ag.MachineID, DeviceSessionItems, map[string]any{"session_id": ag.SessionID, "turns": 10, "lazy_images": true}, &res); err != nil {
		return nil
	}
	question = strings.Join(strings.Fields(question), " ")
	if question == "" {
		return nil
	}
	for i := len(res.Items) - 1; i >= 0; i-- {
		it := res.Items[i]
		if it.Role != "assistant" || it.Kind != proto.KindText || it.Narration || !it.TS.After(since) ||
			!strings.Contains(strings.Join(strings.Fields(it.Text), " "), question) {
			continue
		}
		if reply := decisionTranscriptReply(res.Items[i+1:], it.TS); reply != nil {
			reply.MachineID, reply.SessionID, reply.Handled = ag.MachineID, ag.SessionID, true
			return reply
		}
		return nil
	}
	return nil
}

// decisionTranscriptReply retains the latest human text from a strictly newer transcript entry.
func decisionTranscriptReply(items []proto.Item, since time.Time) *acceptance.DecisionAgentReply {
	inputs := transcript.UserInputPositions(items)
	for i := len(inputs) - 1; i >= 0; i-- {
		id, _, _ := strings.Cut(inputs[i].ID, "#")
		var text []string
		var at time.Time
		for _, it := range items {
			itemID, _, _ := strings.Cut(it.ID, "#")
			if id == "" || itemID != id || it.Role != "user" || it.ToolUseID != "" || !it.TS.After(since) {
				continue
			}
			if it.FullSize != 0 || it.Kind == proto.KindImage {
				return nil // part of the latest input is unavailable as text
			}
			if it.Kind == proto.KindText && strings.TrimSpace(it.Text) != "" {
				text = append(text, it.Text)
				at = it.TS.UTC()
			}
		}
		if len(text) > 0 {
			return &acceptance.DecisionAgentReply{At: at, Text: strings.Join(text, "\n")}
		}
	}
	return nil
}

// decisionReplyTurnEnded handles only a human reply and the structured closeout of that same turn.
// It hands verification back to the supervisor without closing the task.
func (s *Service) decisionReplyTurnEnded(ctx context.Context, t Todo, last proto.Session, items []proto.Item, answer string) bool {
	block := closeout.DeliveryBlock(answer)
	c, _, ok := closeout.Parse(block)
	if !ok || c.Status != proto.CloseoutDone {
		return false
	}
	id := t.ID
	turn := s.accept.BeginTurn(id)
	defer turn.End()
	t, ok = s.todoNow(id)
	if !ok || t.DoneAt != nil || s.ActiveTodoOf(last.MachineID, last.SessionID) != id {
		return false
	}
	a, ok := s.accept.Ask(id)
	if !ok || a.Stale(taskFacts(t)) {
		return false
	}
	if a.IsFindingDrop() {
		return false
	}
	reply := decisionTranscriptReply(items, a.AskedAt)
	if reply == nil || exactDecisionOption(reply.Text, a.Options) != "" {
		return false
	}
	if r := a.AgentReply; r != nil && r.Handled {
		return r.MachineID == last.MachineID && r.SessionID == last.SessionID && r.At.Equal(reply.At)
	}
	if !a.Open(taskFacts(t)) || a.Ended(taskFacts(t), "") || !a.RecheckAt.IsZero() || ownerDecisionReturned(t.Supervision) {
		return false
	}
	if r := triageLatestReview(t.Supervision); r == nil || r.At.After(a.AskedAt) {
		return false // the latest review has changed and has not published its ask yet
	}
	reply.MachineID, reply.SessionID = last.MachineID, last.SessionID
	reply.Handled, reply.Closeout = true, clip(block, 3000)
	a, ok, err := s.accept.HandledInChat(ctx, id, a.AskedAt, *reply)
	if err != nil {
		s.logf("task %s: save decision handled in Agent chat: %v", id, err)
	}
	if !ok {
		return false
	}
	s.askChanged(ctx) // handled in the Agent chat: no longer held for a briefing
	s.handBackAgentDecision(ctx, id, a)
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		s.updateAskCards(ctx, id, a)
	}()
	return true
}

func (s *Service) handBackAgentDecision(ctx context.Context, id string, a acceptance.Ask) {
	_, _, err := s.updateSupervision(ctx, id, func(v *Supervision) bool {
		r := triageLatestReview(v)
		if v.State != todobook.ReviewNeedsUser || r == nil || r.At.After(a.AskedAt) || r.Verdict != todobook.ReviewNeedsUser {
			return false
		}
		v.State = todobook.ReviewPending
		return true
	})
	if err != nil {
		s.logf("task %s: hand handled decision back to supervisor: %v", id, err)
	}
	s.askChanged(ctx)
	s.signalAgentDecisionReply(id, a)
}

// keepPriorDecisionReply records a resolved round without posting an owner ask, under the caller's action lock.
func (s *Service) keepPriorDecisionReply(ctx context.Context, t Todo, decision reviewDecision, reply *acceptance.DecisionAgentReply, asked time.Time) (string, error) {
	id := t.ID
	cur, ok := s.todoNow(id)
	r := triageLatestReview(cur.Supervision)
	if !ok || cur.DoneAt != nil || r == nil || !r.At.Equal(asked) || (&acceptance.Ask{AskedAt: asked}).Stale(taskFacts(cur)) {
		return "", fmt.Errorf("the task's review changed while checking the Agent conversation")
	}
	a := acceptance.Ask{Conclusion: true, Outcome: acceptance.OutcomeDecide, Headline: decision.Headline, Reason: decision.Reason,
		EvidenceDetail: decision.EvidenceDetail, WhyOwner: decision.WhyOwner,
		Options: decision.Options, OptionLeadsFull: decision.OptionLeadsFull,
		CostOfWaiting: decision.CostOfWaiting, CostOfWaitingFull: decision.CostOfWaitingFull,
		Recommend: decision.Recommend, AskedAt: asked, AcceptedAt: asked, NoCard: true,
		AgentReply: reply}
	a, err := s.accept.KeepHandled(ctx, id, a)
	if err != nil {
		return "", err
	}
	s.askChanged(ctx) // the Agent conversation's reply ends any hold for a briefing
	// A letter typed before the card cannot refer to the card's displayed order.
	label := matchDecisionOption(reply.Text, decision.Options, false)
	if label != "" {
		if err := s.recordToldDecision(ctx, id, &a, label, reply.MachineID, reply.SessionID, reply.Text); err != nil {
			s.logf("task %s: record prior Agent-chat choice: %v", id, err)
			label = "" // the supervisor still receives the owner's words and can act on the evidence
		}
	}
	s.handBackAgentDecision(ctx, id, a)
	return label, nil
}

// agentDecisionSpoke settles only an exact owner choice; anything else pauses for the supervisor.
// The same action lock as the deadline's final check fences a default already collected by a sweep.
func (s *Service) agentDecisionSpoke(ctx context.Context, r SessionRef, at time.Time, text string) {
	if !taskapp.DecisionTextAllowed(ctx, text) {
		// A side conversation, relay or other non-owner input must never settle or withdraw a
		// pending decision card, even if an older node reported it with prompt_source=user.
		return
	}
	if err := s.ensureTodosLoaded(ctx); err != nil {
		s.logf("decision: agent reply: load tasks: %v", err)
		return
	}
	id := s.ActiveTodoOf(r.MachineID, r.SessionID)
	if id == "" {
		return
	}
	t, ok := s.todoNow(id)
	state := t.Supervision.StateOf(t)
	if !ok || t.DoneAt != nil || state != todobook.ReviewUserCheck && state != todobook.ReviewNeedsUser {
		return // input can only answer a round that is already waiting on the owner
	}
	turn := s.accept.BeginTurn(id)
	defer turn.End()
	t, ok = s.todoNow(id)
	if ok && t.Supervision.StateOf(t) == todobook.ReviewUserCheck {
		if !s.accept.Concerns(ctx, id, at, taskFacts(t)) {
			return
		}
		// The owner is asking the same Agent for more, not passing the verification card.
		if err := s.reopenTodo(ctx, id); err != nil {
			s.logf("task %s: personal verification feedback: %v", id, err)
		}
		return
	}
	if !ok || t.DoneAt != nil || t.Supervision == nil || t.Supervision.State != todobook.ReviewNeedsUser {
		return
	}
	// Hook events carry no text. A node older than the prompt-source fix still reports a side
	// conversation as prompt_source=user, so read the turn's prompt and block on its provenance
	// before touching the ask. The read happens only for a genuinely pending decision. The hook
	// time bounds the read: an older transcript turn must not judge the current submission.
	if allow, _ := s.hookPromptAllowsDecision(ctx, r, at); text == "" && !allow {
		return
	}
	cp, first, waiting, err := s.accept.Replied(ctx, id, acceptance.DecisionAgentReply{MachineID: r.MachineID, SessionID: r.SessionID, At: at.UTC()}, taskFacts(t))
	if !waiting {
		return
	}
	label := exactDecisionOption(text, cp.Options)
	if !first && label == "" {
		return
	}
	if err != nil { // the pause holds in this process all the same
		s.logf("task %s: decision: persist agent reply: %v", id, err)
	}
	if label != "" && err == nil {
		result, err := s.decisionToldLocked(ctx, id, label, r.MachineID, r.SessionID, text, at)
		if err == nil && result.taken {
			return
		}
		if err != nil {
			s.logf("task %s: decision: record exact agent reply: %v", id, err)
		}
	}
	s.askChanged(ctx)
	s.signalAgentDecisionReply(id, cp)
	// Card updates can involve the network; never wait for them on a user's send or a node hook.
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
		defer cancel()
		s.updateAskCards(ctx, id, cp)
	}()
}

// Letters refer to displayed order; labels match in full, ignoring only whitespace and punctuation.
// A letter and a normalized label pointing at different options are ambiguous, not a choice.
func exactDecisionOption(text string, options []DecisionOption) string {
	return matchDecisionOption(text, options, true)
}

func matchDecisionOption(text string, options []DecisionOption, allowLetters bool) string {
	labels := make([]string, len(options))
	for i, o := range options {
		labels[i] = o.Label
	}
	if i := decisionformat.MatchOption(text, labels, allowLetters); i >= 0 {
		return options[i].Label
	}
	return ""
}

func (s *Service) signalAgentDecisionReply(id string, a acceptance.Ask) {
	r := a.AgentReply
	if r == nil || !r.ToldAt.IsZero() || !r.Handled && !a.AcceptedAt.IsZero() {
		return
	}
	s.signal(superviseSignal{Todo: id, Kind: sigDecisionReply, Key: a.ReplyKey(),
		At: r.At, Machine: r.MachineID, Session: r.SessionID})
}

// signalSupervisorDecisionReply hands an owner reply written in a supervisor / direction
// conversation back to that very conversation. It is distinct from signalAgentDecisionReply,
// which keeps the shared routing (an Agent-chat reply and the restart sweep rely on digestTo's
// needs_user escalation to the main conversation and digestTarget's runtime-policy handling).
// A leader distinct from Main is named explicitly so the reverse-lookup hand-back reaches the
// direction that raised the card; a main-conversation card keeps the legacy no-To route.
func (s *Service) signalSupervisorDecisionReply(ctx context.Context, id string, a acceptance.Ask) {
	r := a.AgentReply
	if r == nil || !r.ToldAt.IsZero() || !r.Handled && !a.AcceptedAt.IsZero() {
		return
	}
	g := superviseSignal{Todo: id, Kind: sigDecisionReply, Key: a.ReplyKey(),
		At: r.At, Machine: r.MachineID, Session: r.SessionID}
	if t, ok := s.todoNow(id); ok && t.Supervision != nil {
		lead := t.Supervision.Supervisor
		if lead != "" && lead != s.settings(ctx).Main {
			g.To = lead
		}
	}
	s.signal(g)
}

// Recover the supervisor handoff from the persisted round after a manager restart.
func (s *Service) sweepAgentDecisionReplies() {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	for id, a := range s.accept.RepliesUntold(ctx) {
		if a.AgentReply.Handled {
			s.handBackAgentDecision(ctx, id, a)
		} else if a.AgentReply.FromSupervisor {
			// A reply captured through the supervisor reverse-lookup must route back to the
			// direction that owns the card; the persisted flag survives the restart that erased
			// the in-memory signal's explicit destination.
			s.signalSupervisorDecisionReply(ctx, id, a)
		} else {
			s.signalAgentDecisionReply(id, a)
		}
	}
}

func (s *Service) agentDecisionRepliesTold(ctx context.Context, signals []superviseSignal) {
	for _, g := range signals {
		if g.Kind != sigDecisionReply {
			continue
		}
		if err := s.accept.ReplyTold(ctx, g.Todo, g.Key); err != nil {
			s.logf("task %s: decision: save supervisor handoff: %v", g.Todo, err)
		}
	}
}

func (s *Service) agentDecisionPrompt(machine, session string, p map[string]any) {
	if p["event"] != "UserPromptSubmit" || p["prompt_source"] != promptSourceUser {
		return
	}
	at := time.Now()
	if raw, ok := p["spooled_at"].(string); ok {
		var err error
		if at, err = time.Parse(time.RFC3339Nano, raw); err != nil {
			return
		}
	}
	// acceptTryAs holds this todo's action lock across session.send. Waiting for it here would deadlock the read loop
	// with that send, its reverse calls and every reply. Queue the decision work instead: the send completes first, then
	// the hook acquires the lock in event order.
	// The prompt lands in the transcript after its hook, and a long relayed or scripted one reaches the hook wrapped as
	// a paste, its source block unseen (#26600). For a task waiting on the owner, an unread prompt is looked for again
	// each hookPromptRetry (a second) off the ordered queue, up to hookPromptSyncWait after the hook; past that the node's prompt_source
	// stands: the owner's words are never taken for a script's, at worst a script's for the owner's. A turn that has only
	// others' lines so far is read again too: the owner's own may still be on its way. Past the wait it is not the owner's.
	r := SessionRef{MachineID: machine, SessionID: session}
	var settle func()
	settle = func() {
		_ = s.ensureTodosLoaded(context.Background())
		t, ok := s.todoNow(s.ActiveTodoOf(machine, session))
		if state := t.Supervision.StateOf(t); ok && t.DoneAt == nil && (state == todobook.ReviewNeedsUser || state == todobook.ReviewUserCheck) {
			allow, seen := s.hookPromptAllowsDecision(context.Background(), r, at)
			if !(allow && seen) && time.Since(at) < hookPromptSyncWait {
				go func() {
					select {
					case <-time.After(hookPromptRetry):
						s.logicalHistory().InOrder(settle)
					case <-s.runCtx().Done():
					}
				}()
				return
			}
			if !allow {
				return
			}
		}
		s.holdForLine(r, at)
	}
	s.logicalHistory().InOrder(settle)
}

var promptHoldFor = ownerwords.PromptHoldFor // how long a prompt waits for its line (var for tests)

// holdForLine: where the node reports its Agents' lines, a prompt to a task's Agent waits for its line's judgement, its
// deadline default too (supervisorSettlePending); only the owner's line, or none by promptHoldFor, pauses the default,
// with its words, so an exact option still answers (#28478). Elsewhere it pauses it now, as before.
func (s *Service) holdForLine(r SessionRef, at time.Time) {
	todo := s.ActiveTodoOf(r.MachineID, r.SessionID)
	if todo == "" || !s.ownerWords().LinesReported(r.MachineID, s.logicalHistory().PhysicalDevices()) {
		s.agentDecisionSpoke(context.Background(), r, at, "")
		return
	}
	s.supervisorSettles.prompts.Hold(r.MachineID, r.SessionID, todo, at, time.Now(), promptHoldFor, func(text string) {
		s.logicalHistory().InOrder(func() { s.agentDecisionSpoke(context.Background(), r, at, text) })
	})
}

// lineJudged hears a line NodeLines judged (ownerwords.LineJudged), for the prompts held for it.
func (s *Service) lineJudged(machine, session string, at time.Time, owner bool, text string) {
	s.supervisorSettles.prompts.Judge(machine, session, at, owner, text, time.Now())
}
