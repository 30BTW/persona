package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/db"
)

// What the manager keeps of to-dos' states never outlives a change of them, made by whatever program: after each of these
// writes, by a connection of its own, the next read is what reading everything anew gives, and only what changed was sent.
func TestKeptStatesFollowTheDatabase(t *testing.T) {
	ctx := t.Context()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	_, dsn := openIsolatedManagerDBWithURL(t)
	d, err := db.Open(ctx, dsn, db.ManagerSet)
	must(err)
	t.Cleanup(d.Close)
	store := repositorystore.New(d)
	other, err := pgx.Connect(ctx, dsn)
	must(err)
	defer func() { _ = other.Close(ctx) }()

	at := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	reviews := func(n int) json.RawMessage {
		var all []string
		for i := range n {
			all = append(all, fmt.Sprintf(`{"at":%q,"verdict":"accepted","note":%q}`, at.Add(time.Duration(i)*time.Minute).Format(time.RFC3339), strings.Repeat(fmt.Sprintf("note %d ", i), 500)))
		}
		return json.RawMessage("[" + strings.Join(all, ",") + "]")
	}
	ids := []string{"never_there"}
	for i := range 8 {
		id := fmt.Sprintf("todo_%d", i)
		ids = append(ids, id)
		must(d.CreateTodo(ctx, db.TodoRow{ID: id, Title: id, ItemType: db.ItemTypeTask, CreatedAt: at, UpdatedAt: at}))
		if i > 0 { // the first has no supervision
			must(d.PutTodoSupervision(ctx, db.TodoSupervisionRow{TodoID: id, Supervisor: "main", DoneWhen: []string{"It works"}, State: "accepted", Reviews: reviews(3), UpdatedAt: at}))
		}
	}

	const anyNumber = -1
	counted := &countedStates{Store: store}
	history := records.NewTodoHistory(store, func(db.TodoSupervisionRow) *struct{} { return nil })
	check := func(what string, sent int) {
		t.Helper()
		got, err := records.States(ctx, &sync.RWMutex{}, &history, counted, ids)
		must(err)
		want, err := d.ListTodoStates(ctx, ids)
		must(err)
		if !reflect.DeepEqual(got, want) {
			for id := range want {
				if !reflect.DeepEqual(got[id], want[id]) {
					t.Errorf("%s: %s reads\n%+v, want\n%+v", what, id, got[id], want[id])
				}
			}
			if len(got) != len(want) {
				t.Errorf("%s: %d to-dos, want %d", what, len(got), len(want))
			}
		}
		if counted.sent != sent && sent != anyNumber {
			t.Errorf("%s: %d states were sent, want %d", what, counted.sent, sent)
		}
	}
	check("the first read", 8)
	check("nothing changed", 0)

	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := other.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	for _, w := range []struct {
		what, sql string
		sent      int
	}{
		{"closed", `UPDATE todos SET done_at = now(), done_by = 'review' WHERE id = 'todo_1'`, 1},
		{"reopened", `UPDATE todos SET done_at = NULL, done_by = '', reopened_at = now() WHERE id = 'todo_1'`, 1},
		{"written with the same values", `UPDATE todos SET title = title WHERE id = 'todo_2'`, 1},
		{"a review added", `UPDATE todo_supervision SET reviews = reviews || '[{"at":"2026-12-21T09:00:00Z","verdict":"rework"}]' WHERE todo_id = 'todo_3'`, 1},
		{"the last review changed in place", `UPDATE todo_supervision SET reviews = jsonb_set(reviews, '{-1,verdict}', '"accepted"') WHERE todo_id = 'todo_3'`, 1},
		{"its supervision removed", `DELETE FROM todo_supervision WHERE todo_id = 'todo_4'`, 1},
		{"supervised again", `INSERT INTO todo_supervision (todo_id, supervisor, done_when, state, reviews, updated_at) VALUES ('todo_4', 'main', '[]', 'accepted', '[]', now())`, 1},
		{"supervised for the first time", `INSERT INTO todo_supervision (todo_id, supervisor, done_when, state, reviews, updated_at) VALUES ('todo_0', 'main', '[]', 'accepted', '[]', now())`, 1},
		{"a repository added", `INSERT INTO todo_repository_sets (todo_id, revision) VALUES ('todo_5', 1)`, 1},
		{"its repositories changed", `UPDATE todo_repository_sets SET revision = revision + 1 WHERE todo_id = 'todo_5'`, 1},
		{"its repositories removed", `DELETE FROM todo_repository_sets WHERE todo_id = 'todo_5'`, 1},
		{"written twice in one transaction", `BEGIN; UPDATE todos SET start_error = 'a' WHERE id = 'todo_6'; UPDATE todos SET start_error = 'b' WHERE id = 'todo_6'; COMMIT`, 1},
		{"rolled back", `BEGIN; UPDATE todos SET start_error = 'lost'; DELETE FROM todo_supervision; ROLLBACK`, 0},
		{"several at once", `UPDATE todos SET updated_at = now() WHERE id IN ('todo_1', 'todo_2', 'todo_3')`, 3},
		{"deleted", `DELETE FROM todos WHERE id = 'todo_7'`, 0},
		{"made again under its id", `INSERT INTO todos (id, title, notes, item_type, created_at, updated_at) VALUES ('todo_7', 'Another', '', 'task', now(), now())`, 1},
		{"deleted and made again between two reads", `DELETE FROM todos WHERE id = 'todo_7'; INSERT INTO todos (id, title, notes, item_type, created_at, updated_at, start_error) VALUES ('todo_7', 'A third', '', 'task', now(), now(), 'c')`, 1},
	} {
		exec(w.sql)
		check(w.what, w.sent)
		check(w.what+", read again", 0)
	}

	// A write of another connection is not there until it is committed, and is there at once when it is.
	tx, err := other.Begin(ctx)
	must(err)
	_, err = tx.Exec(ctx, `UPDATE todos SET start_error = 'soon' WHERE id = 'todo_2'`)
	must(err)
	check("written, not committed", 0)
	must(tx.Commit(ctx))
	check("committed", 1)

	// One that waits for the owner is read from the open decisions as well, whose row says nothing about it.
	exec(`UPDATE todo_supervision SET state = 'needs_user' WHERE todo_id = 'todo_2'`)
	check("a decision", 1)
	exec(`INSERT INTO settings (key, value) VALUES ('assistant.acceptance', '{"todo_2":{"asked_at":"2026-12-21T09:00:00Z"}}')`)
	check("a decision asked", 1)
	if row := mustStates(t, d, "todo_2")["todo_2"]; !strings.Contains(string(row.LegacyAsk), "asked_at") {
		t.Fatalf("this test needs a state read from the open decisions: %s", row.LegacyAsk)
	}
	exec(`UPDATE settings SET value = '{"todo_2":{"asked_at":"2026-12-22T09:00:00Z"}}' WHERE key = 'assistant.acceptance'`)
	check("the decision asked again", 1)

	// A version names the run of the server it is of, by when its first process and its checkpointer started.
	var run string
	must(other.QueryRow(ctx, `SELECT concat(extract(epoch FROM pg_postmaster_start_time()), ',', (SELECT extract(epoch FROM backend_start) FROM pg_stat_activity WHERE backend_type = 'checkpointer'), ';')`).Scan(&run))
	_, versions, err := d.ListTodoStateChanges(ctx, ids, nil)
	must(err)
	if v := versions["todo_1"]; !strings.HasPrefix(v, run) || strings.HasSuffix(run, ",;") || versions["todo_2"] != "" {
		t.Errorf("versions %q and %q in run %q", v, versions["todo_2"], run)
	}

	// Rewriting the table moves its rows; what is kept of a moved one is read again, not wrong.
	exec(`VACUUM FULL todos`)
	check("after moving the rows", anyNumber)
}

func mustStates(t *testing.T, d *db.DB, ids ...string) map[string]db.TodoStateRow {
	t.Helper()
	got, err := d.ListTodoStates(t.Context(), ids)
	if err != nil {
		t.Fatal(err)
	}
	return got
}

// countedStates counts the states the last read sent.
type countedStates struct {
	*repositorystore.Store
	sent int
}

func (c *countedStates) ListTodoStateChanges(ctx context.Context, ids []string, known map[string]string) (map[string]db.TodoStateRow, map[string]string, error) {
	changed, versions, err := c.Store.ListTodoStateChanges(ctx, ids, known)
	c.sent = len(changed)
	return changed, versions, err
}
