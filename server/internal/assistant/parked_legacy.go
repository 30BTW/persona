package assistant

import (
	"context"

	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
)

// reconcileLegacyOwnerPriority makes an old owner choice visible without reconstructing a question. Missing
// details go through undecidableSignal in this watch; actual owner evidence, including a failed read/write, wins.
func (s *Service) reconcileLegacyOwnerPriority(ctx context.Context, t Todo, ownerEvidencePending bool) Todo {
	r := t.Supervision.LegacyOwnerPriorityReview()
	if t.DoneAt != nil || r == nil {
		return t
	}
	if t.Supervision.State == todobook.ReviewParked && r.Decided == "" && !ownerEvidencePending {
		_, _, err := s.updateSupervision(ctx, t.ID, func(v *Supervision) bool {
			p := v.Parking()
			if p == nil || p.WaitingOn != todobook.ParkOwnerPriority || !p.At.Equal(r.At) || p.Decided != "" {
				return false
			}
			if current, ok := s.todoNow(t.ID); !ok || current.DoneAt != nil {
				return false
			}
			v.State = todobook.ReviewNeedsUser
			return true
		})
		if err != nil {
			s.logf("task %s: reconcile legacy owner-priority wait: %v (retried by the watch)", t.ID, err)
		}
	}
	if current, ok := s.todoNow(t.ID); ok {
		return current
	}
	return t
}
