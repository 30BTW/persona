package assistant

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

const personalTodoLinkKind = db.PersonalTodoLinkKind

func (p personalTodoPort) Delegate(ctx context.Context, id modapi.PersonalTodoID) (modapi.PersonalTodoDelegation, error) {
	if err := p.load(ctx); err != nil {
		return modapi.PersonalTodoDelegation{}, err
	}
	store, ok := p.s.store().(personalTodoStore)
	if !ok {
		return modapi.PersonalTodoDelegation{}, modapi.ErrPersonalTodoUnavailable
	}
	s := p.s
	s.todos.writing.Lock()
	result, created, err := p.delegateLocked(ctx, store, id)
	s.todos.writing.Unlock()
	if created {
		s.categoryAfterTodoWrite(ctx, string(result.TaskID))
		s.todosChanged(ctx)
	}
	return result, err
}

func (p personalTodoPort) delegateLocked(ctx context.Context, store personalTodoStore, id modapi.PersonalTodoID) (modapi.PersonalTodoDelegation, bool, error) {
	s := p.s
	current, ok := s.todoNow(string(id))
	if !ok {
		return modapi.PersonalTodoDelegation{}, false, modapi.ErrPersonalTodoNotFound
	}
	item, err := p.projectOne(ctx, current)
	if err != nil {
		return modapi.PersonalTodoDelegation{}, false, err
	}
	var task db.TodoRow
	if !item.ScheduleOnly {
		caller, _ := ctx.Value(toolCallerKey{}).(toolCaller)
		origin := caller.conversation
		if origin == "" {
			origin = s.settings(ctx).Main
		}
		task = s.newTaskTodoRow(ctx, "todo_"+randomHex(8), item.Title, item.Notes, origin, "", "", "", "", "")
		task.ItemType = db.ItemTypeTask
		s.setCreatedDirection(ctx, &task)
	}
	var taskID string
	var created bool
	err = store.Transaction(ctx, func(tx pgx.Tx) error {
		// Serialize delegations on the source row. The durable reference is the receipt for a retry.
		source, err := db.LockTodoTx(ctx, tx, string(id))
		if err != nil {
			return err
		}
		links := db.TaskLinksTx(tx)
		role := db.TaskLinkReference()
		previous, err := links.ListForExternalRef(ctx, personalTodoLinkKind, source.ID, &role)
		if err != nil {
			return err
		}
		if len(previous) > 0 {
			taskID = previous[0].TaskID
			return nil
		}
		if item.ScheduleOnly {
			taskID = source.ID
			return nil
		}
		task.Title, task.Notes = source.Title, source.Notes
		task.OwnerRequested, task.OwnerPriorityOverride = source.OwnerRequested, source.OwnerPriorityOverride
		if err := db.CreateTodoTx(ctx, tx, task); err != nil {
			return err
		}
		if _, err := links.CreateLink(ctx, db.TaskLinkRow{
			ID: "link_" + randomHex(8), TaskID: task.ID, Kind: personalTodoLinkKind, ExternalRef: source.ID,
			TaskLinkAttributes: db.TaskLinkAttributes{Role: role}, CreatedAt: task.CreatedAt, UpdatedAt: task.CreatedAt,
		}); err != nil {
			return err
		}
		taskID, created = task.ID, true
		return nil
	})
	if err != nil {
		return modapi.PersonalTodoDelegation{}, false, personalTodoError(err)
	}
	if created {
		s.todos.mu.Lock()
		s.addTodoRowLocked(task)
		s.todos.mu.Unlock()
	}
	return modapi.PersonalTodoDelegation{TaskID: assistantwire.TaskID(taskID)}, created, nil
}
