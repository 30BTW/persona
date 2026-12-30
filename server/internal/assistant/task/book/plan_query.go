package book

import (
	"slices"
	"time"

	taskview "github.com/nwverse/persona/server/internal/assistant/task/projection"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	todoproj "github.com/nwverse/persona/server/internal/assistant/todo/projection"
	"github.com/nwverse/persona/server/internal/wireids"
)

// RecoveredStarts tells which of ids no longer have the start error their plan task recorded: done without a failed
// start, or open and started, parked or with the owner.
func RecoveredStarts(rows map[string]*Todo, ids []string) map[string]bool {
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		row := rows[id]
		if row == nil {
			continue
		}
		if row.DoneAt != nil {
			out[id] = !row.FailedStart()
			continue
		}
		state := row.Supervision.StateOf(*row)
		out[id] = row.StartError == "" && (HasStartedAgent(*row) || state == ReviewParked || state == ReviewNeedsUser)
	}
	return out
}

// LineageStepFromRow projects one lineage step from a hot or cold row.
func LineageStepFromRow(id string, row *Todo) (LineageStep, bool) {
	if row == nil {
		return LineageStep{}, false
	}
	step := LineageStep{TodoID: id, Title: row.Title, Started: row.CreatedAt}
	latest := records.LatestWorker(row.Agents, func(agent TodoAgent) (string, time.Time) {
		return agent.Source, agent.LinkedAt
	})
	if latest != nil {
		step.Agent, step.Machine, step.Session = latest.Agent, latest.MachineID, latest.SessionID
	}
	if row.DoneAt != nil {
		ended := *row.DoneAt
		step.Ended = &ended
		step.Why = firstNonEmpty(row.StartError, row.CancelledReason, row.DoneReason)
	}
	return step, true
}

// CardTodos returns copied rows referenced by todo or plan ids.
func CardTodos(rows map[string]*Todo, todoRefs, planRefs map[string]bool) map[string]Todo {
	out := map[string]Todo{}
	for id, row := range rows {
		if row == nil {
			continue
		}
		if todoRefs[id] || planRefs[row.PlanID] {
			out[id] = CopyTodo(row)
		}
	}
	return out
}

// ColdInventory reports whether window/history can supply cold details.
func ColdInventory(windowEnabled, historyHasCold bool) bool {
	return windowEnabled || historyHasCold
}

// ColdHistory answers whether a row is only in cold history.
type ColdHistory interface {
	Cold(id string) bool
}

// BriefIsCold reports whether id is in cold history.
func BriefIsCold(history ColdHistory, id string) bool {
	return history != nil && history.Cold(id)
}

// ResolveBlockerTargets fills blocker labels and statuses from rows.
func ResolveBlockerTargets(rows map[string]*Todo, targets map[wireids.TodoID]todoproj.BlockerTodo, fallback string) {
	taskview.ResolveBlockerTargets(targets, fallback, func(id string) (bool, string, bool, bool) {
		row := rows[id]
		if row != nil {
			return true, row.Title, row.Cancelled(), row.ClosedForGood()
		}
		return false, "", false, false
	})
}

// PrerequisiteTask is what the prerequisite collection reads of one plan task.
type PrerequisiteTask struct {
	todoID, reuseTodo, title, reservedTodoID string
	after, queueBlockers                     []string
	requestGate                              bool
}

// NewPrerequisiteTask names the task's to-dos: its own, the one it reuses and the one reserved for its start.
func NewPrerequisiteTask(todoID, reuseTodo, title, reservedTodoID string) PrerequisiteTask {
	return PrerequisiteTask{todoID: todoID, reuseTodo: reuseTodo, title: title, reservedTodoID: reservedTodoID}
}

// WithAfter adds the prerequisites the task lists.
func (t PrerequisiteTask) WithAfter(after []string) PrerequisiteTask {
	t.after = after
	return t
}

// WithQueue adds the blockers its queue entry waits for; requestGate tells that they come from its request's gate.
func (t PrerequisiteTask) WithQueue(blockers []string, requestGate bool) PrerequisiteTask {
	t.queueBlockers, t.requestGate = blockers, requestGate
	return t
}

// PlanPrerequisites returns each task's own row (zero when it has none) and prerequisite ids, with the to-dos whose
// edges to read, the prerequisites to label and the titles of siblings not started yet.
func PlanPrerequisites(rows map[string]*Todo, tasks []PrerequisiteTask) (todos []Todo, idsByTask [][]wireids.TodoID, todoIDs []string, targets map[wireids.TodoID]todoproj.BlockerTodo, siblings map[wireids.TodoID]string) {
	todos = make([]Todo, len(tasks))
	idsByTask, todoIDs, targets, siblings = taskview.CollectPlanPrerequisiteIDs(len(tasks),
		func(i int) (string, string, string, string, []string, []string, bool, []string) {
			task := tasks[i]
			selfID := firstNonEmpty(task.todoID, task.reuseTodo)
			if row := rows[selfID]; row != nil {
				todos[i] = CopyTodo(row)
			}
			return selfID, task.todoID, task.title, task.reservedTodoID, task.after, todos[i].After, task.requestGate, task.queueBlockers
		}, func(id string) bool { return rows[id] != nil })
	return todos, idsByTask, todoIDs, targets, siblings
}

// HasStartedAgent reports whether an agent of row has a session and no start error.
func HasStartedAgent(row Todo) bool {
	return slices.ContainsFunc(row.Agents, func(agent TodoAgent) bool {
		return agent.StartError == "" && agent.SessionID != ""
	})
}
