package assistant

import (
	"context"
	"errors"
	"net/http"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/repository"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
)

func (s *Service) taskLinkRoutes() {
	taskapp.NewLinks(s).Register(s.handleTask, s.ownerTaskID, writeTaskLinkError)
	taskapp.RegisterInbox(s.handleTask, fullRole, s)
}

func (s *Service) RepositoryTaskLinks(ctx context.Context, id string) ([]assistantwire.TaskLinkRecord, error) {
	st, ok := s.store().(todoRepositoryStore)
	if !ok {
		return nil, nil
	}
	set, err := st.TodoRepositories(ctx, id)
	if err != nil {
		return nil, err
	}
	todo, _ := s.todoNow(id)
	var out []assistantwire.TaskLinkRecord
	for _, row := range set.Repositories {
		for _, link := range row.Links {
			out = append(out, repositoryTaskLinkRecord(row, link, todo))
		}
	}
	return out, nil
}

func (s *Service) listTaskLinks(ctx context.Context, id string) ([]assistantwire.TaskLinkRecord, error) {
	return taskapp.NewLinks(s).List(ctx, id)
}

func (s *Service) saveTaskLink(ctx context.Context, id string, in assistantwire.TaskLinkInput, create bool) (assistantwire.TaskLinkRecord, error) {
	return taskapp.NewLinks(s).Save(ctx, id, in, create)
}

func (s *Service) deleteTaskLink(ctx context.Context, taskID, linkID string) error {
	return taskapp.NewLinks(s).Delete(ctx, taskID, linkID)
}

func writeTaskLinkError(w http.ResponseWriter, err error) {
	var pgErr *pgconn.PgError
	var inputErr taskapp.LinkInputError
	var repositoryErr repository.Problem
	switch {
	case errors.As(err, &inputErr):
		apierr.Write(w, http.StatusBadRequest, inputErr)
	case errors.Is(err, taskapp.ErrLinkManaged):
		apierr.WriteCode(w, http.StatusConflict, "task_link_managed", err)
	case errors.Is(err, errTodosUnavailable), errors.Is(err, taskapp.ErrInboxUnavailable):
		apierr.Write(w, http.StatusServiceUnavailable, errTodosUnavailable)
	case errors.Is(err, db.ErrTodoNotFound):
		writeTaskNotFound(w)
	case errors.Is(err, pgx.ErrNoRows):
		apierr.WriteCode(w, http.StatusNotFound, "task_link_not_found", errors.New("task link not found"))
	case errors.As(err, &repositoryErr):
		taskRepositoriesError(w, err)
	case errors.As(err, &pgErr) && pgErr.Code == "23505":
		apierr.WriteCode(w, http.StatusConflict, "task_link_exists", errors.New("the task already has this link"))
	case pgErr != nil && pgErr.Code == "23503":
		writeTaskNotFound(w)
	default:
		apierr.Write(w, http.StatusInternalServerError, err)
	}
}
