package assistant

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
)

// checkDecided hands the owner's option label on decision a, which task t's recurring progress check raised (a.Check),
// to t's supervising conversation, not its Agent. Change approach asks the supervisor for another approach and Keep
// waiting keeps the one it has: neither is an instruction for the Agent at work, which hears only what the supervisor
// then sends it. The supervisor gets the decision as asked, with each option's result. A worker's decision goes to
// the conversation above its task leader, which reviewed it. told: the answer is already in the Agent's chat (the
// owner named the option there, or a conversation passed it on: decisionTold), and the supervisor hears that instead
// of "not told". The caller records the decision and ends the ask.
func (s *Service) checkDecided(ctx context.Context, t Todo, a *acceptance.Ask, label string, told bool) error {
	if a.Check == parkDelayCheck {
		return s.decideParkDelay(ctx, t, a, label, told)
	}
	if err := s.userDecided(ctx, t.ID, a.AskedAt); err != nil {
		return err
	}
	g := superviseSignal{Todo: t.ID, Kind: sigCheck, Report: checkDecidedReport,
		Key: checkDecidedReport + "@" + a.AskedAt.UTC().Format(time.RFC3339Nano), Detail: label,
		Decision: s.signalDecision(ctx, a), Told: told}
	if imgs, _, _ := taskapp.DecisionReplyImagesFromContext(ctx); len(imgs) > 0 {
		g.DecisionImageAskKey = taskapp.DecisionReplyAskKey(a.AskedAt)
	}
	if ag := scheduleAgent(t); ag.SessionID != "" {
		g.Machine, g.Session = ag.MachineID, ag.SessionID
	}
	if s.agentSupervised(t) {
		g.To, _ = s.supervisorAboveTask(ctx, t)
	}
	s.signal(g)
	return nil
}

// scheduleAgent is the task Agent a check's signal names: the latest one still working on t, else the latest one.
func scheduleAgent(t Todo) TodoAgent {
	for i := len(t.Agents) - 1; i >= 0; i-- {
		if a := t.Agents[i]; a.ReleasedAt == nil && a.DismissedAt == nil {
			return a
		}
	}
	return lastAgent(t)
}
