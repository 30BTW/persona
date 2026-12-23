package integration_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/repositorystore"
	"github.com/nwverse/persona/server/internal/assistant/todo/topology"
	"github.com/nwverse/persona/server/internal/db"
)

// prerequisiteReads counts the reads of one piece's saved prerequisites. With apart it cannot read several pieces' at once.
type prerequisiteReads struct {
	*repositorystore.Store
	one   atomic.Int32
	apart atomic.Bool
}

func (s *prerequisiteReads) ListTodoReadinessBlockers(ctx context.Context, ids []string) ([]db.TodoBlockerRow, error) {
	if s.apart.Load() {
		return nil, errors.New("unavailable")
	}
	return s.Store.ListTodoReadinessBlockers(ctx, ids)
}

func (s *prerequisiteReads) ListTodoBlockersByTodo(ctx context.Context, id string) ([]db.TodoBlockerRow, error) {
	s.one.Add(1)
	return s.Store.ListTodoBlockersByTodo(ctx, id)
}

// A list reads what the pieces of a request wait for together, however many there are, and says of each piece what
// reading that one alone says.
func TestListReadsPiecesPrerequisitesTogether(t *testing.T) {
	database := openIsolatedManagerDB(t)
	store := &prerequisiteReads{Store: repositorystore.New(database)}
	at := time.Now().UTC().Truncate(time.Microsecond)
	create := func(row db.TodoRow) {
		t.Helper()
		row.Title, row.ItemType, row.CreatedAt, row.UpdatedAt = row.ID, db.ItemTypeTask, at, at
		if err := database.CreateTodo(t.Context(), row); err != nil {
			t.Fatal(err)
		}
	}
	create(db.TodoRow{ID: "request", RequireAcceptedAfter: true})
	svc := assistant.New(assistant.Options{Hub: inboxHub{}, Store: func() assistant.Store { return store }, Logf: safeTestLogf(t)})
	t.Cleanup(svc.Close)
	read := func(path string, out any) {
		t.Helper()
		if err := json.Unmarshal(permHTTP(t, svc, http.MethodGet, path, nil, "", http.StatusOK), out); err != nil {
			t.Fatal(err)
		}
	}
	type piece struct {
		ID       string
		Blockers *[]string `json:"prerequisite_blockers"`
	}
	for i := range 12 {
		create(db.TodoRow{ID: fmt.Sprintf("piece_%02d", i), PartOf: "request"})
	}
	setAfter := func(i int, after ...string) {
		t.Helper()
		id := fmt.Sprintf("piece_%02d", i)
		if err := topology.Transact(t.Context(), store.Store, at, func(w topology.Write) error {
			return topology.SetAfter(t.Context(), w, id, after, func() string { return "blocker_" + id })
		}); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 12 { // each third one waits for nothing, the others for the one before
		if i%3 != 0 {
			setAfter(i, fmt.Sprintf("piece_%02d", i-1))
		}
	}
	setAfter(11) // it no longer waits: its row is cancelled
	if err := store.Transaction(t.Context(), func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `UPDATE todo_blockers SET state = 'satisfied', observed_at = created_at WHERE todo_id = 'piece_10'`)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var list struct{ Todos []piece }
	read("/api/v1/todos", &list)
	if n := store.one.Load(); n != 0 {
		t.Errorf("the list read the prerequisites of %d pieces one by one", n)
	}
	store.apart.Store(true)
	waiting := 0
	for _, row := range list.Todos {
		if row.ID == "request" {
			continue
		}
		var alone struct{ Todo piece }
		read("/api/v1/todos/"+row.ID, &alone)
		if row.Blockers == nil || alone.Todo.Blockers == nil || !slices.Equal(*row.Blockers, *alone.Todo.Blockers) {
			t.Errorf("%s waits for %v in the list and for %v alone", row.ID, row.Blockers, alone.Todo.Blockers)
			continue
		}
		waiting += len(*row.Blockers)
	}
	if len(list.Todos) != 13 || waiting != 7 || store.one.Load() < 12 {
		t.Errorf("%d to-dos with %d prerequisites, %d read alone; want 13 with 7, 12 read alone or more", len(list.Todos), waiting, store.one.Load())
	}
}
