package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/routes"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// handleTodoAndTask installs both public entries for one command. The handlers
// share validation, side effects and persistence, with the response at the edge.
func (s *Service) handleTodoAndTask(todo, task string, fn http.HandlerFunc) {
	s.handle(todo, fn)
	s.handleTask(task, fn)
}

func (s *Service) handleTask(pattern string, fn http.HandlerFunc) {
	if assistantwire.IsTaskItemRoute(pattern) {
		fn = s.taskScoped(fn)
	}
	s.handle(pattern, routes.WithKernel(s.tasksKernelEnabled, fn))
}

func taskItemRequest(r *http.Request) bool {
	return assistantwire.IsTaskItemRoute(r.Pattern)
}

func (s *Service) taskScoped(next http.HandlerFunc) http.HandlerFunc {
	return s.todoScopedWith(next, func(w http.ResponseWriter, r *http.Request, id string, kept bool) bool {
		if !kept {
			writeTaskNotFound(w)
			return false
		}
		verdict, decided, err := s.extensionTodoVerdict(r.Context(), id, nil, nil)
		return !writeTaskSubjectRefusal(w, verdict, decided, err, assistantwire.CodeTaskNotFound, i18n.Err("assistant-task_reads.not_found"))
	})
}

func (s *Service) taskWritten(t Todo) assistantwire.TaskWritten {
	written := assistantwire.TaskWritten{
		ID: assistantwire.TaskID(t.ID), Manager: s.taskManagerID(), Title: assistantwire.TaskTitle(t.Title),
		Notes: t.Notes, CreatedAt: t.CreatedAt.UTC(), UpdatedAt: t.UpdatedAt.UTC(), Quiet: t.Quiet,
		ExternalRun: taskview.ExternalRun(t.ExternalRun),
	}
	if t.DoneAt != nil {
		written.DoneAt = t.DoneAt.UTC()
	}
	if t.ReopenedAt != nil {
		written.ReopenedAt = t.ReopenedAt.UTC()
	}
	if t.SeenAt != nil {
		written.SeenAt = t.SeenAt.UTC()
	}
	return written
}

func (s *Service) writeTaskReply(w http.ResponseWriter, t Todo) {
	apierr.WriteJSON(w, assistantwire.TaskWriteReply{Task: s.taskWritten(t)})
}

func (s *Service) putTaskQuiet(w http.ResponseWriter, r *http.Request) {
	if !fullRole(r) {
		apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
		return
	}
	var in struct {
		Quiet *bool `json:"quiet"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<10)).Decode(&in); err != nil {
		apierr.Write(w, http.StatusBadRequest, err)
		return
	}
	if in.Quiet == nil {
		apierr.Write(w, http.StatusBadRequest, errors.New("quiet is required"))
		return
	}
	ctx := r.Context()
	if err := s.ensureTodosLoaded(ctx); err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
		return
	}
	t, err := s.editTodo(ctx, r.PathValue("id"), db.TodoEdit{Quiet: in.Quiet})
	switch {
	case errors.Is(err, db.ErrTodoNotFound):
		writeTaskNotFound(w)
	case err != nil:
		todoErr(w, err)
	default:
		s.writeTaskReply(w, t)
	}
}

func writeTaskItemNotFound(w http.ResponseWriter, r *http.Request) {
	if taskItemRequest(r) {
		writeTaskNotFound(w)
		return
	}
	apierr.Write(w, http.StatusNotFound, errors.New("todo not found"))
}

// ownerTaskID gates the same records as Core detail: full credentials may
// inspect and change private links and prerequisites on their own Manager.
func (s *Service) ownerTaskID(w http.ResponseWriter, r *http.Request) (string, bool) {
	if !fullRole(r) {
		apierr.Write(w, http.StatusForbidden, i18n.Err("http-status.forbidden"))
		return "", false
	}
	id := r.PathValue("id")
	_, found, err := s.todo(r.Context(), id)
	if err != nil {
		apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
		return "", false
	}
	if !found {
		writeTaskNotFound(w)
		return "", false
	}
	return id, true
}

// CommitInboxTask uses the same request topology lock and book publication as other task creation.
func (s *Service) CommitInboxTask(ctx context.Context, row db.TodoRow, commit func(context.Context, db.TodoRow) error) (assistantwire.TaskWritten, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return assistantwire.TaskWritten{}, taskapp.ErrInboxUnavailable
	}
	if row.DirectionID != "" {
		exists, err := s.externalDirectionExists(ctx, assistantwire.ExternalTargetID(row.DirectionID))
		if err != nil {
			return assistantwire.TaskWritten{}, taskapp.ErrInboxUnavailable
		}
		if !exists {
			return assistantwire.TaskWritten{}, taskapp.ErrInvalidPlacement
		}
	}
	s.todos.writing.Lock()
	defer func() {
		s.todos.writing.Unlock()
		if _, ok := s.todoNow(row.ID); ok {
			s.categoryAfterTodoWrite(ctx, row.ID)
		}
	}()
	if row.PartOf != "" {
		if _, err := s.checkPieces("", pieceEdit{PartOf: &row.PartOf}); err != nil {
			return assistantwire.TaskWritten{}, errors.Join(taskapp.ErrInvalidPlacement, err)
		}
	}
	s.setCreatedDirection(ctx, &row)
	if err := commit(ctx, row); err != nil {
		return assistantwire.TaskWritten{}, err
	}
	s.todos.mu.Lock()
	out := s.addTodoRowLocked(row)
	s.todos.mu.Unlock()
	return s.taskWritten(out), nil
}

// TaskInboxChanged invalidates the Task views and gives the durable delivery worker a turn.
func (s *Service) TaskInboxChanged(ctx context.Context, forward bool) {
	s.todosChanged(ctx)
	if forward {
		s.wakeExternalInbox()
	}
}

func taskCapabilities() []string {
	return []string{assistantwire.CapabilityTaskContracts, assistantwire.CapabilityTaskReadRoutes,
		assistantwire.CapabilityTaskWriteRoutes, assistantwire.CapabilityTaskInbox, assistantwire.CapabilityTaskSearch}
}
