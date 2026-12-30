package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func newDismissals(s *Service) *acceptance.Dismissals {
	return acceptance.NewDismissals(acceptanceHost{s}.Settings, &s.tasks.judging, s.logf)
}

// currentDecisionReview names the latest review while it waits for the owner, not the separately generated acceptance
// ask. Legacy needs_user reviews can have only a note and no ask; nothing is synthesized.
func currentDecisionReview(t Todo) *projection.DecisionReview {
	v := t.Supervision
	if t.DoneAt != nil || v == nil || v.State != todobook.ReviewNeedsUser || len(v.Reviews) == 0 {
		return nil
	}
	r := v.Reviews[len(v.Reviews)-1]
	if r.Verdict != todobook.ReviewNeedsUser || r.At.IsZero() {
		return nil
	}
	return &projection.DecisionReview{ReviewAt: r.At}
}

func (s *Service) listDecisionReviews(ctx context.Context, list []listedTodo) error {
	rows := make([]acceptance.Waiting, len(list))
	for i, t := range list {
		var asked time.Time
		if t.Ask != nil {
			asked = t.Ask.AskedAt
		}
		rows[i] = acceptance.NewWaiting(t.ID, currentDecisionReview(t.Todo), asked)
	}
	return s.dismissals.Show(ctx, rows, s.viewBook.Now(), func(i int, review *projection.DecisionReview, later *assistantwire.TodoDecisionLater) {
		if review != nil {
			list[i].DecisionReview = review
		}
		if later != nil {
			list[i].DecisionLater = later
		}
	})
}

func (s *Service) changeDecisionDismissal(ctx context.Context, id string, at time.Time, receipt string, undo bool) (*projection.DecisionReview, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return nil, acceptance.ErrStore
	}
	turn := s.accept.BeginTurn(id)
	defer turn.End()
	return s.changeDecisionDismissalLocked(ctx, turn, id, at, receipt, undo)
}

// changeDecisionDismissalLocked is changeDecisionDismissal once the caller has the task's turn and loaded the to-dos, so a caller that
// checks the ask's round first does so in the same turn (todo_asks_routes.go).
func (s *Service) changeDecisionDismissalLocked(ctx context.Context, turn *acceptance.Turn, id string, at time.Time, receipt string, undo bool) (*projection.DecisionReview, error) {
	a, readable, _ := s.accept.Read(id)
	if !readable {
		return nil, acceptance.ErrStore
	}
	// Freeze the review until the change is stored. No task field is changed.
	s.todos.mu.RLock()
	defer s.todos.mu.RUnlock()
	t, ok := s.todos.todos[id]
	if !ok {
		return nil, acceptance.ErrReviewChanged
	}
	r := currentDecisionReview(copyTodoLocked(t))
	if r == nil || !r.ReviewAt.Equal(at) || a.IsDecision() && !a.AcceptedAt.IsZero() && !a.AskedAt.Before(r.ReviewAt) {
		return nil, acceptance.ErrReviewChanged
	}
	if undo {
		return s.dismissals.Undo(ctx, turn, *r, receipt)
	}
	return s.dismissals.Dismiss(ctx, turn, *r)
}

func (s *Service) taskReviewDismissalRoutes() {
	register := func(path, task string, undo bool) {
		s.handleTodoAndTask("POST /api/v1/todos/{id}/"+path, task, func(w http.ResponseWriter, r *http.Request) {
			if !fullRole(r) {
				apierr.Write(w, http.StatusForbidden, i18n.ErrEnglish("http-status.forbidden"))
				return
			}
			var in struct {
				ReviewAt    string `json:"review_at"`
				DismissalID string `json:"dismissal_id"`
			}
			const maxDecisionDismissalBody = 4 << 10
			r.Body = http.MaxBytesReader(w, r.Body, maxDecisionDismissalBody)
			err := json.NewDecoder(r.Body).Decode(&in)
			at, parseErr := time.Parse(time.RFC3339Nano, in.ReviewAt)
			if err != nil || parseErr != nil || at.IsZero() || undo && in.DismissalID == "" {
				apierr.Write(w, http.StatusBadRequest, i18n.ErrEnglish("assistant-tasks.decision_review_fields"))
				return
			}
			var preHash string
			if !undo {
				preHash, _ = s.secondOpinionDecisionSnapshot(r.Context(), r.PathValue("id"))
			}
			state, err := s.changeDecisionDismissal(r.Context(), r.PathValue("id"), at, in.DismissalID, undo)
			if err != nil {
				status := http.StatusConflict
				if errors.Is(err, acceptance.ErrStore) {
					status = http.StatusServiceUnavailable
				}
				apierr.Write(w, status, err)
				return
			}
			if !undo {
				s.recordSecondOpinionDecisionOutcome(r.Context(), r.PathValue("id"), assistantwire.SecondOpinionActionRejected, preHash)
			}
			s.askChanged(r.Context())
			apierr.WriteJSON(w, state)
		})
	}
	register("decision-dismiss", assistantwire.RouteTaskDecisionDismiss, false)
	register("decision-undo-dismiss", assistantwire.RouteTaskDecisionUndoDismiss, true)
}
