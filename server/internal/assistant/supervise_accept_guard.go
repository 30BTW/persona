package assistant

import (
	"context"
	"errors"
)

// acceptOpenDecisionError protects the current owner request for a task with a declared contract.
func (s *Service) acceptOpenDecisionError(ctx context.Context, t Todo) error {
	if t.Supervision == nil || len(t.Supervision.DoneWhen) == 0 {
		return nil
	}
	brief, _ := s.tbriefs.CommittedOfTodo(s, t.ID)
	if !brief.WorkModeWasDeclared() && !brief.CompletionModeNow.Valid() {
		return nil
	}
	a, readable, ok := s.accept.Read(t.ID)
	if !readable {
		return errors.New("bare accepted refused: the owner request ledger could not be read. Retry the review")
	}
	if ok && a.AcceptedAt.IsZero() && !a.Stale(taskFacts(t)) && !a.Ended(taskFacts(t), s.settings(ctx).Permissions.SavedPolicy()) {
		return errors.New("bare accepted refused: the owner request is still open. Resolve it or withdraw an unneeded decision before accepting")
	}
	return nil
}
