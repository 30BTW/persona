package db

import (
	"errors"
	"maps"
	"testing"
	"time"
)

// Deleting a to-do keeps its id from the extensions, and that it was a request when it was one. It is told of again only when it is
// said to be, and a to-do that was not there leaves nothing.
func TestDeletedTodosKeepTheirIDs(t *testing.T) {
	d := open(t)
	ctx := t.Context()
	at := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	for _, row := range []TodoRow{{ID: "todo_request", RequireAcceptedAfter: true}, {ID: "todo_shown"}, {ID: "todo_apart"}} {
		row.Title, row.CreatedAt, row.UpdatedAt = "Plan a gift", at, at
		if err := d.CreateTodo(ctx, row); err != nil {
			t.Fatal(err)
		}
		if err := d.DeleteTodo(ctx, row.ID); err != nil {
			t.Fatal(err)
		}
	}
	if err := d.DeleteTodo(ctx, "todo_never"); !errors.Is(err, ErrTodoNotFound) {
		t.Fatalf("one that was never there: %v", err)
	}
	check := func(when string, want ...string) {
		t.Helper()
		rows := map[string]bool{}
		for _, row := range want {
			rows[row] = true
		}
		if got, err := d.DeletedTodos(ctx); err != nil || !maps.Equal(got, rows) {
			t.Errorf("%s: %v (%v), want %v", when, got, err, rows)
		}
	}
	check("deleted", "todo_request", UntoldTodo("todo_request"), UntoldTodo("todo_shown"), UntoldTodo("todo_apart"))
	if err := d.TellDeletedTodos(ctx, []string{"todo_request", "todo_shown"}); err != nil {
		t.Fatal(err)
	}
	check("told", "todo_request", UntoldTodo("todo_apart"))
}
