package assistant

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp/roundbind"
	"github.com/nwverse/persona/server/internal/db"
)

// acceptanceHost is the service as the acceptance book asks for it.
type acceptanceHost struct{ s *Service }

func (h acceptanceHost) Settings() roundbind.RoundStore {
	if st := h.s.store(); st != nil {
		return st
	}
	return nil
}

func (h acceptanceHost) WaitsChanged() { h.s.todos.workCache.Invalidate() }

func (h acceptanceHost) TaskSaved(row db.TodoRow) {
	h.s.setTodoRow(row.ID, row, func(current *Todo) bool { return current.UpdatedAt.UnixMicro() <= row.UpdatedAt.UnixMicro() })
}

func newAcceptance(s *Service) *acceptance.Book {
	return acceptance.NewBook(acceptanceHost{s}, &s.tasks.judging, s.logf)
}

// taskFacts is t as the rounds' rules read it; the zero Todo is one that is not there.
func taskFacts(t Todo) acceptance.Task {
	if t.ID == "" && t.DoneAt == nil && t.ReopenedAt == nil && t.Supervision == nil {
		return acceptance.Task{}
	}
	v := t.Supervision
	var refused time.Time
	if r := triageLatestReview(v); r != nil && (r.Verdict != todobook.ReviewAccepted || r.Cannot) {
		refused = r.At
	}
	verifying := todobook.UserCheckAsked(t) && (v.State == todobook.ReviewUserCheck || v.State == todobook.ReviewAccepted && t.DoneAt != nil && !t.StageVerified)
	return acceptance.NewTask(t.DoneAt, t.ReopenedAt, t.DoneBy).
		Reviewed(v.StateOf(t), refused, v.LegacyOwnerPriorityReview() != nil, ownerDecisionReturned(v), verifying)
}
