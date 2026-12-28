package db

import (
	"slices"
	"strings"
	"testing"
	"time"
)

func TestTodoGraphLocalJIT(t *testing.T) {
	d, ids := stateChangesFixture(t)
	ctx := t.Context()
	const setting = "SELECT current_setting('jit')"
	before, err := d.todoIDs(ctx, setting)
	if err != nil {
		t.Fatal(err)
	}
	got, err := d.queryTodoIDs(ctx, true, setting)
	if err != nil || !slices.Equal(got, []string{"off"}) {
		t.Fatalf("graph jit: %v, %v", got, err)
	}
	after, err := d.todoIDs(ctx, setting)
	if err != nil || !slices.Equal(before, after) {
		t.Fatalf("ordinary read changed from %v to %v: %v", before, after, err)
	}
	resident, err := d.ResidentTodoIDs(ctx, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	slices.Sort(resident)
	slices.Sort(ids)
	if !slices.Equal(resident, ids) {
		t.Fatalf("resident: %v, want %v", resident, ids)
	}
	group, err := d.TodoGroup(ctx, ids[0])
	if err != nil || !slices.Equal(group, ids[:1]) {
		t.Fatalf("group: %v, %v", group, err)
	}
}

// TestTodoWindowTerminalHeadersSelection covers the merged ListTodos query:
// the terminal-header join from #45445 and the hashable selection predicate
// must compose, including the empty selection.
func TestTodoWindowTerminalHeadersSelection(t *testing.T) {
	d, _ := stateChangesFixture(t)
	ctx := t.Context()
	at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	prior := createTodoState(t, d, "closed-one", at)
	if err := d.WriteTodoState(ctx, prior,
		TodoStateRecord{Lifecycle: "closed", CloseReason: "accepted", ExecutionState: "idle"},
		TodoStateProjection{Todo: TodoStateLegacy{DoneAt: &at, DoneBy: DoneByReview, DoneReason: "Reviewed", UpdatedAt: at}}); err != nil {
		t.Fatal(err)
	}

	rows, err := d.ListTodos(WithTerminalHeaders(WithTodoSelection(ctx, []string{"closed-one", "missing"}, true)))
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 1 || rows[0].ID != "closed-one" {
		t.Fatalf("selected terminal headers: got %+v, want only closed-one", rows)
	}
	if rows[0].Terminal == nil || rows[0].Terminal.Lifecycle != "closed" || rows[0].Terminal.CloseReason != "accepted" {
		t.Fatalf("terminal header not projected: %+v", rows[0].Terminal)
	}

	none, err := d.ListTodos(WithTerminalHeaders(WithTodoSelection(ctx, nil, true)))
	if err != nil {
		t.Fatal(err)
	}
	if len(none) != 0 {
		t.Fatalf("empty selection must stay empty, got %d rows", len(none))
	}

	all, err := d.ListTodos(WithTerminalHeaders(WithTodoSelection(ctx, []string{"one", "two", "three", "closed-one"}, true)))
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 4 {
		t.Fatalf("full selection: got %d rows, want 4", len(all))
	}
}

func TestTodoWindowGenericSelection(t *testing.T) {
	d, _ := stateChangesFixture(t)
	ctx := t.Context()
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "SET LOCAL plan_cache_mode = force_generic_plan"); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{
		"SELECT count(*) FROM " + todosTable + " WHERE " + selectedTodoFilter,
		"SELECT count(*) FROM todo_supervision WHERE " + selectedTodoLinkFilter,
	} {
		if _, err := tx.Exec(ctx, "PREPARE window_rows(text[]) AS "+query); err != nil {
			t.Fatal(err)
		}
		for args, want := range map[string]int{"NULL": 3, "'{}'": 0, "'{one,one,three,missing}'": 2} {
			var count int
			if err := tx.QueryRow(ctx, "EXECUTE window_rows("+args+")").Scan(&count); err != nil || count != want {
				t.Fatalf("%s with %s returned %d, want %d, err %v", query, args, count, want, err)
			}
		}
		var plan []byte
		if err := tx.QueryRow(ctx, "EXPLAIN (FORMAT JSON) EXECUTE window_rows('{one,three}')").Scan(&plan); err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, "DEALLOCATE window_rows"); err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(plan), "hashed SubPlan") {
			t.Errorf("generic selection must hash the page of IDs: %s", plan)
		}
	}
}
