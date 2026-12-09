package db

import "testing"

func TestTasksKernelModuleUsage(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	assertUsage := func(want TasksKernelModuleUsage) {
		t.Helper()
		if got, err := d.TasksKernelModuleUsage(ctx); err != nil || got != want {
			t.Fatalf("module usage = %+v, %v, want %+v", got, err, want)
		}
	}
	assertUsage(TasksKernelModuleUsage{})

	// Each row has a distinct reason to be excluded from personal usage.
	if _, err := d.pool.Exec(ctx, `
		INSERT INTO todos (id, title, item_type, kind, origin, plan_id, external_run) VALUES
			('todo_core', 'Core task', 'task', '', '', '', NULL),
			('todo_concern', 'Concern', NULL, 'concern', '', '', NULL),
			('todo_ask_expired', 'Expired ask', NULL, '', '', '', NULL),
			('ask:legacy', 'Legacy ask', NULL, '', '', '', NULL),
			('todo_origin', 'Assistant task', NULL, '', 'conv_task', '', NULL),
			('todo_plan', 'Planned task', NULL, '', '', 'plan_task', NULL),
			('todo_run', 'Workflow task', NULL, '', '', '', '{"source":"workflow","run_id":"run"}'),
			('todo_linked', 'Delegated task', NULL, '', '', '', NULL),
			('todo_released', 'Previously delegated task', NULL, '', '', '', NULL);
		INSERT INTO todo_agents (todo_id, machine_id, session_id, released_at) VALUES
			('todo_linked', 'computer', 'session_active', NULL),
			('todo_released', 'computer', 'session_released', now());`); err != nil {
		t.Fatal(err)
	}
	assertUsage(TasksKernelModuleUsage{})

	if _, err := d.pool.Exec(ctx, `INSERT INTO todos (id, title) VALUES ('todo_checklist', 'Buy stamps')`); err != nil {
		t.Fatal(err)
	}
	assertUsage(TasksKernelModuleUsage{HasPersonalTodos: true})
}
