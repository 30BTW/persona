package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/lifecycle"
	"github.com/nwverse/persona/server/internal/db"
)

const importBatchMax = 1000

func (s *Service) createImportedTodo(ctx context.Context, title, notes string, due db.TodoEdit) (Todo, error) {
	if err := s.ensureTodosLoaded(ctx); err != nil {
		return Todo{}, err
	}
	row := newPlannedTodo(title, notes, due)
	row = lifecycle.CreationDefaults(ctx, s.store(), row, row.LifecycleProtected)
	t, err := s.putPersonalTodo(ctx, s.personalStore(), row, nil)
	if err != nil {
		return Todo{}, err
	}
	s.categoryAfterTodoWrite(ctx, t.ID)
	s.todosChangedImmediate(ctx)
	return t, nil
}

// reminderActions adapts the service's personal-todo write path to the importer's ReminderActions interface.
type reminderActions struct{ s *Service }

func (a reminderActions) Store() db.PersonalTodoStore { return a.s.personalStore() }

func (a reminderActions) Create(ctx context.Context, title, notes string, due db.TodoEdit) (string, error) {
	t, err := a.s.createImportedTodo(ctx, title, notes, due)
	if err != nil {
		return "", err
	}
	return t.ID, nil
}

func (a reminderActions) Remove(ctx context.Context, id string) {
	_ = a.s.removeTodoIn(ctx, a.s.personalStore(), id, nil, true) // another manager imported it first
}

func (a reminderActions) Alive(id string) bool {
	_, ok := a.s.todoNow(id)
	return ok
}

func (a reminderActions) Edit(ctx context.Context, id string, edit db.TodoEdit) error {
	_, err := a.s.editTodo(ctx, id, edit)
	return err
}

func (s *Service) reminderActions() lifecycle.ReminderActions { return reminderActions{s: s} }

// importedReminder is the route's wire shape; its JSON error names and tags are unchanged from the original entry.
type importedReminder struct {
	ExternalID string          `json:"external_id"`
	Title      string          `json:"title"`
	Notes      string          `json:"notes"`
	DueAt      json.RawMessage `json:"due_at"`
	DueDate    json.RawMessage `json:"due_date"`
}

func (s *Service) todoImportRoutes() {
	s.handle("POST /api/v1/todos/import/reminders", func(w http.ResponseWriter, r *http.Request) {
		if !fullRole(r) {
			apierr.Write(w, http.StatusForbidden, errors.New("read-only role cannot modify todos"))
			return
		}
		if !s.todosReadable(r.Context(), w) {
			return
		}
		var in struct {
			Items []importedReminder `json:"items"`
		}
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			apierr.Write(w, http.StatusBadRequest, err)
			return
		}
		if len(in.Items) > importBatchMax {
			apierr.Write(w, http.StatusBadRequest, fmt.Errorf("at most %d items at a time", importBatchMax))
			return
		}
		items := make([]lifecycle.Reminder, len(in.Items))
		for i, item := range in.Items {
			items[i] = lifecycle.NewReminder(item.ExternalID, item.Title, item.Notes, item.DueAt, item.DueDate)
		}
		res, err := s.todos.imports.ImportReminders(r.Context(), items, s.reminderActions())
		var bad *lifecycle.BadImport
		switch {
		case errors.As(err, &bad):
			apierr.Write(w, http.StatusBadRequest, bad.Unwrap())
		case err != nil:
			apierr.Write(w, http.StatusInternalServerError, err)
		default:
			apierr.WriteJSON(w, res)
		}
	})
}
