package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/task/acceptance"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

func (row listedTodo) decisionHidden() bool {
	return row.DecisionLater != nil || (row.DecisionReview != nil && row.DecisionReview.DismissalID != "")
}

func (s *Service) changeDecisionLater(ctx context.Context, id string, in assistantwire.TodoDecisionLaterRequest, undo bool) (state assistantwire.TodoDecisionLater, changed bool, err error) {
	turn := s.accept.BeginTurn(id)
	defer turn.End()

	todo, found, err := s.todo(ctx, id)
	if err != nil {
		return state, false, acceptance.ErrStore
	}
	if !found {
		return state, false, acceptance.ErrReviewChanged
	}
	if !s.accept.Ready(context.WithoutCancel(ctx)) {
		return state, false, acceptance.ErrStore
	}
	var asked time.Time
	if a, exists := s.todoAsksInZone(ctx, s.location(ctx), map[string]bool{id: true})[id]; exists {
		asked = a.AskedAt
	}
	waiting, now := acceptance.NewWaiting(id, currentDecisionReview(todo), asked), s.viewBook.Now().UTC()
	if undo {
		changed, err = s.dismissals.BringBack(ctx, turn, waiting, in.RoundAt, in.Receipt, now)
		return state, changed, err
	}
	return s.dismissals.PutOff(ctx, turn, waiting, in.RoundAt, now)
}

func (s *Service) taskDecisionLaterRoutes() {
	for _, path := range []string{assistantwire.RouteTodoDecisionLater, assistantwire.RouteTodoUndoDecisionLater,
		assistantwire.RouteTaskDecisionLater, assistantwire.RouteTaskUndoDecisionLater} {
		s.handle(path, func(w http.ResponseWriter, r *http.Request) {
			if !fullRole(r) {
				apierr.Write(w, http.StatusForbidden, i18n.ErrEnglish("http-status.forbidden"))
				return
			}
			undo := r.Method == http.MethodDelete
			var in assistantwire.TodoDecisionLaterRequest
			if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in); err != nil || in.RoundAt.IsZero() || undo != (in.Receipt != "") {
				apierr.WriteCode(w, http.StatusBadRequest, "decision_later_fields", i18n.ErrEnglish("assistant-tasks.decision_later_fields"))
				return
			}
			state, changed, err := s.changeDecisionLater(r.Context(), r.PathValue("id"), in, undo)
			if errors.Is(err, acceptance.ErrStore) {
				apierr.Write(w, http.StatusServiceUnavailable, err)
				return
			}
			if err != nil {
				apierr.WriteCode(w, http.StatusConflict, "decision_later_stale", err)
				return
			}
			if changed {
				s.askChanged(r.Context())
			}
			if undo {
				w.WriteHeader(http.StatusNoContent)
				return
			}
			apierr.WriteJSON(w, state)
		})
	}
}
