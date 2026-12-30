package assistant

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/channelpace"
	todobook "github.com/nwverse/persona/server/internal/assistant/task/book"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistant/todo/roundread"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A read-only, task-bound fallback for artifacts absent from the criterion ledger.
// Final words stay separate from evidence and never change acceptance or PR state.
type todoDeliverables = assistantwire.TodoDeliverables

const deliverableFlightTimeout = 5 * time.Second

func registeredDeliverables(t Todo) []assistantwire.CriterionArtifact {
	out := []assistantwire.CriterionArtifact{}
	if t.Supervision != nil {
		for _, c := range t.Supervision.Criteria {
			out = taskapp.AppendUniqueDeliverables(out, criterionView(t, c).Artifacts)
		}
		if n := len(t.Supervision.Reviews); n > 0 {
			for _, c := range t.Supervision.Reviews[n-1].Checks {
				out = taskapp.AppendUniqueDeliverables(out, artifactViews(t, c.Artifacts, &t.Supervision.Reviews[n-1].At))
			}
		}
	}
	return out
}

func (s *Service) taskDeliverables(ctx context.Context, t Todo, now time.Time) todoDeliverables {
	out := todoDeliverables{Artifacts: registeredDeliverables(t)}
	if taskapp.HasFileAndImageDeliverables(out.Artifacts) {
		return out
	}
	var supState, supervisor string
	var userCheckAt *time.Time
	if p := t.Supervision; p != nil {
		supState, supervisor = p.State, p.Supervisor
		if p.State == todobook.ReviewUserCheck {
			for i := len(p.Reviews) - 1; i >= 0; i-- {
				if r := p.Reviews[i]; r.Verdict == todobook.ReviewAccepted && r.UserCheck && !r.At.IsZero() {
					at := r.At
					userCheckAt = &at
					break
				}
			}
		}
	}
	start, end, reviewCutoff := taskapp.DeliverableWindow(t.CreatedAt, now, t.ReopenedAt, t.DoneAt, userCheckAt)
	if p := t.Supervision; p != nil && p.Progress != nil && p.Progress.Kind == "done" {
		bound := make([]taskapp.DeliverableAgentKey, len(t.Agents))
		for i, a := range t.Agents {
			bound[i] = taskapp.NewDeliverableBoundAgent(a.MachineID, a.SessionID, a.Cwd, a.LinkedAt, a.DismissedAt != nil, a.ReleasedAt)
		}
		if sources, ok := taskapp.DoneReportBoundClosing(start, end, p.Progress.At, p.Progress.Detail, p.Progress.Text, bound); ok {
			out.Sources = sources
			return out
		}
	}
	agents := slices.DeleteFunc(slices.Clone(t.Agents), func(a TodoAgent) bool {
		return a.DismissedAt != nil || a.ReleasedAt != nil || a.StartError != ""
	})
	if len(agents) == 0 {
		return out
	}
	slices.SortStableFunc(agents, func(a, b TodoAgent) int { return b.LinkedAt.Compare(a.LinkedAt) })
	agentKeys := make([]taskapp.DeliverableAgentKey, len(agents))
	for i, a := range agents {
		agentKeys[i] = taskapp.NewDeliverableAgentKey(a.MachineID, a.SessionID, a.LinkedAt, a.Cwd)
	}
	key := taskapp.DeliverableFlightKey(t.ID, t.UpdatedAt, start, t.DoneAt, t.Origin, t.Notes, supState, supervisor, reviewCutoff, agentKeys)
	out.Sources, _ = s.todos.deliverables.Do(ctx, key, s.runCtx(), deliverableFlightTimeout, func(sharedCtx context.Context) []assistantwire.TodoClosingProducts {
		return roundread.Collect(sharedCtx, agents, 4, func(ctx context.Context, a TodoAgent) (assistantwire.TodoClosingProducts, bool) {
			items, ok := s.lastTurnItems(ctx, a.MachineID, a.SessionID)
			if !ok {
				return assistantwire.TodoClosingProducts{}, false
			}
			_, side := taskTurnSource(t, items)
			if side != "" || !sourceTurnInRound(items, start, end) {
				return assistantwire.TodoClosingProducts{}, false
			}
			words, pending := sourceReplyItems(items)
			if pending || len(words) == 0 || words[len(words)-1].TS.Before(a.LinkedAt) {
				return assistantwire.TodoClosingProducts{}, false
			}
			text := readSourceReply(ctx, channelpace.NewTranscript(s.call, a.MachineID, a.SessionID), words)
			return assistantwire.TodoClosingProducts{Text: text, MachineID: wireids.MachineID(a.MachineID), SessionID: wireids.SessionID(a.SessionID), Cwd: a.Cwd}, text != ""
		})
	})
	return out
}

func (s *Service) todoDeliverableRoutes() {
	s.handleTodoAndTask("GET /api/v1/todos/{id}/deliverables", assistantwire.RouteTaskDeliverables, func(w http.ResponseWriter, r *http.Request) {
		// Unlike the ordinary scoped summary, final transcript words require the owner's full device role.
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("full device role required"))
			return
		}
		t, ok, err := s.todo(r.Context(), r.PathValue("id"))
		if err != nil {
			apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
			return
		}
		if !ok {
			apierr.Write(w, http.StatusNotFound, errors.New("to-do not found"))
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), deliverableFlightTimeout)
		defer cancel()
		products := s.taskDeliverables(ctx, t, time.Now().UTC())
		current, exists := s.todoNow(t.ID)
		if !exists || !current.UpdatedAt.Equal(t.UpdatedAt) || !reflect.DeepEqual(current.Agents, t.Agents) || !reflect.DeepEqual(current.ReopenedAt, t.ReopenedAt) {
			apierr.Write(w, http.StatusConflict, errors.New("task changed while reading products"))
			return
		}
		apierr.WriteJSON(w, products)
	})
}
