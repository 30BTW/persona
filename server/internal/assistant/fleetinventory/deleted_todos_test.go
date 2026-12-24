package fleetinventory

import (
	"context"
	"errors"
	"maps"
	"testing"

	"github.com/nwverse/persona/server/internal/db"
)

// deletedStore is deleted_request_gates in memory.
type deletedStore struct {
	rows map[string]bool
	err  error
}

func (s *deletedStore) DeletedTodos(context.Context) (map[string]bool, error) {
	return maps.Clone(s.rows), s.err
}

func (s *deletedStore) TellDeletedTodos(_ context.Context, ids []string) error {
	for _, id := range ids {
		if s.err == nil {
			delete(s.rows, db.UntoldTodo(id))
		}
	}
	return s.err
}

// A deleted to-do is kept from the extensions until it is known that they were shown it, and whether it was a request stays apart.
func TestDeletedTodosAreUntoldUntilTold(t *testing.T) {
	var todos DeletedTodos
	store := &deletedStore{rows: map[string]bool{"todo_gate": true, db.UntoldTodo("todo_before"): true}}
	if err := todos.Load(t.Context(), store); err != nil {
		t.Fatal(err)
	}
	todos.Deleted("todo_request", true)
	todos.Deleted("todo_shown", false)
	check := func(when, id string, gate, untold bool) {
		t.Helper()
		if todos.Gate(id) != gate || todos.Untold(id) != untold {
			t.Errorf("%s: %s: gate %v untold %v, want %v %v", when, id, todos.Gate(id), todos.Untold(id), gate, untold)
		}
	}
	check("loaded", "todo_gate", true, false)
	check("loaded", "todo_before", false, true)
	check("deleted", "todo_request", true, true)
	check("deleted", "todo_shown", false, true)
	check("never", "todo_never", false, false)

	store.err = errors.New("the store is away")
	if todos.Told(t.Context(), store, []string{"todo_shown"}) == nil {
		t.Error("a store that is away takes it")
	}
	check("while the store is away", "todo_shown", false, true)
	store.err = nil
	if err := todos.Told(t.Context(), store, []string{"todo_shown", "todo_request"}); err != nil {
		t.Fatal(err)
	}
	check("told", "todo_shown", false, false)
	check("told", "todo_request", true, false)

	titles := map[string]string{"todo_kept": "Kept", "todo_before": "Made again"}
	todos.Deleted("todo_last", false)
	todos.Unnamed(titles)
	if want := map[string]string{"todo_kept": "Kept", "todo_before": "Made again", "todo_last": ""}; !maps.Equal(titles, want) {
		t.Errorf("titles %v, want %v", titles, want)
	}
	if err := todos.Load(t.Context(), struct{}{}); err != nil || !todos.Untold("todo_last") {
		t.Errorf("a store that keeps none: %v", err)
	}
}
