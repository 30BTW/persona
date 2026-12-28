package assistant

import (
	"context"
	"maps"
	"slices"

	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
)

// supervisorVerified says supervised task t was closed accepted with its evidence checked, and the owner was not asked
// to look themselves: its supervisor (the main conversation or a leader) did so with task_review accepted and no
// user_check, or a legacy done judge's spot check did (before #5732) on anything but a big feature (high priority,
// #3205), which the owner tries. What it asked the owner is then passed for them, not left for them (#3240). A task with
// no supervisor still asks; so does a big feature's "Please verify" (verifyBySupervisor).
func supervisorVerified(t Todo) bool {
	v := t.Supervision
	if v == nil || v.Supervisor == "" || v.state(t) != reviewAccepted || len(v.Reviews) == 0 {
		return false
	}
	r := v.Reviews[len(v.Reviews)-1]
	if r.Verdict != reviewAccepted || r.UserCheck {
		return false
	}
	return r.By == "" || r.By == reviewerJudge && t.Priority != "high"
}

// verifyBySupervisor passes task id's "Please verify" for its supervisor, as the owner's "Pass" would (the task is
// verified, its cards say who passed it), and so a done or cannot conclusion its owner was to acknowledge; false when
// there is none waiting (a decision, a claim still going out, one passed already or from before the latest reopen) or
// it is a big feature's "Please verify", which the owner tries themselves (high priority, ownerVerifies, #3205).
// acceptance.ErrStore: the asks could not be read or saved.
func (s *Service) verifyBySupervisor(ctx context.Context, id string) (bool, error) {
	t, _ := s.todoNow(id)
	cp, ok, err := s.accept.PassForSupervisor(ctx, id, taskFacts(t), t.Priority == "high")
	if !ok {
		return false, err
	}
	s.askChanged(ctx)
	if cp.Conclusion {
		s.updateAskCards(ctx, id, cp) // "verified" is for deployed work: a conclusion's card only says it is checked
	} else {
		s.taskVerified(ctx, id, cp)
	}
	return true, nil
}

// verifySupervisedAsks passes every "Please verify" or done conclusion still waiting whose task its supervisor accepted
// (supervisorVerified). Owner Pass recovery requires a latest user check, which the task window keeps resident.
func (s *Service) verifySupervisedAsks(ctx context.Context) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		s.logf("acceptance: supervisor verify: %v", err)
		return
	}
	waiting, readable := s.accept.Waiting(ctx, nil, false)
	if !readable {
		return
	}
	ids := make(map[string]struct{})
	for id, a := range waiting {
		if !a.IsDecision() {
			ids[id] = struct{}{}
		}
	}
	s.todos.mu.RLock()
	for id, t := range s.todos.todos {
		if (t.DoneAt == nil && t.Supervision.state(*t) == reviewUserCheck) || userCheckAsked(*t) {
			ids[id] = struct{}{}
		}
	}
	s.todos.mu.RUnlock()
	for _, id := range slices.Sorted(maps.Keys(ids)) {
		s.verifySupervisedAsk(ctx, id)
	}
}

func (s *Service) verifySupervisedAsk(ctx context.Context, id string) {
	turn := s.accept.BeginTurn(id)
	defer turn.End()
	t, ok := s.todoNow(id)
	if !ok {
		return
	}
	if a, ok := s.accept.Ask(id); ok && a.PassPending(taskFacts(t)) {
		if _, err := s.acceptTryAsDismissalLocked(ctx, id, "", a.AskedAt, false); err != nil {
			s.logf("task %s: recover owner Pass: %v", id, err)
		}
		return
	}
	if t.Supervision != nil && t.Supervision.State == reviewUserCheck {
		if t.DoneAt == nil && userCheckAsked(t) {
			s.restoreUserCheckAsk(ctx, t)
		}
		return
	}
	if supervisorVerified(t) {
		if ok, err := s.verifyBySupervisor(ctx, id); err != nil {
			s.logf("task %s: supervisor verify: %v", id, err)
		} else if ok {
			s.logf("task %s: its \"Please verify\" passed by its supervisor's acceptance", id)
		}
	}
}

// restoreUserCheckAsk uses the stored review to recover a missing or unusable Pass in its task's turn.
func (s *Service) restoreUserCheckAsk(ctx context.Context, t Todo) {
	// Use the durable review's time so a retry belongs to that round, even if work reopens meanwhile.
	review := t.Supervision.Reviews[len(t.Supervision.Reviews)-1]
	ag := lastAgent(t)
	restored, err := s.accept.RestoreVerification(ctx, t.ID, acceptance.Ask{Link: review.Link, Links: review.Links, AskedAt: review.At,
		MachineID: ag.MachineID, SessionID: ag.SessionID, Changed: clip(oneLine(t.Title), 40)}, taskFacts(t))
	if err != nil {
		s.logf("task %s: restore personal verification: %v", t.ID, err)
	} else if restored {
		s.askChanged(ctx)
	}
}

// reworkedSinceAccepted is how many times the task was sent back since it was last accepted (by anyone: a
// conversation, a task leader, the independent reviewer), the review just written counted when it is a rework and
// passed over when it is the acceptance being recorded. Out of the ledger's reviews, of which it keeps the last 20.
func (v Supervision) reworkedSinceAccepted() int {
	n := 0
	for i := len(v.Reviews) - 1; i >= 0; i-- {
		switch r := v.Reviews[i]; {
		case r.Verdict == reviewRework:
			n++
		case r.Verdict == reviewAccepted && i < len(v.Reviews)-1:
			return n
		}
	}
	return n
}

// taskReviewed records conversation self's review of task todo: verdict as written, kind the round's rework_kind, v the ledger after it.
func (s *Service) taskReviewed(ctx context.Context, self, todo, verdict, kind string, v Supervision) {
	s.availability().TaskReviewed(ctx, self, todo, verdict, v.Round, v.reworkedSinceAccepted(), kind)
}

// leaderTaskReviewed records task leader agent lead's review of its worker task todo, by what the agent's node lists
// it running on, kind the round's rework_kind.
func (s *Service) leaderTaskReviewed(ctx context.Context, lead TodoAgent, todo, verdict, kind string, v Supervision) {
	s.availability().LeaderTaskReviewed(ctx, lead.MachineID, lead.SessionID, todo, verdict, v.Round, v.reworkedSinceAccepted(), kind)
}
