package lifecycle

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/dbtest"
)

func TestEnsureRecordingSourceTodoDeletedReplayKeepsClaimedIDPG(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	own, done, err := dbtest.Own(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(done)
	store, err := db.Open(ctx, own, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)

	const sourceKey = "rec-pg-deleted:1:a1"
	first, created, deleted, err := EnsureRecordingSourceTodo(ctx, store, sourceKey, "Title", "", "", "")
	if err != nil || !created || deleted || !strings.HasPrefix(first.ID, "todo_") || first.ItemType != "" {
		t.Fatalf("first ensure: row=%+v created=%v deleted=%v err=%v", first, created, deleted, err)
	}
	if err := store.DeleteTodo(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	replay, created, deleted, err := EnsureRecordingSourceTodo(ctx, store, sourceKey, "Title", "", "", "")
	if err != nil || created || !deleted || replay.ID != first.ID {
		t.Fatalf("deleted replay: row=%+v created=%v deleted=%v err=%v, want id %q",
			replay, created, deleted, err, first.ID)
	}
}

// Confirmed again, as in the next version of the minutes, an action takes up the to-do it became. A to-do that no action
// of that recording became is not taken, and the refused claim leaves nothing behind.
func TestAnActionTakesUpOnlyItsRecordingsToDoPG(t *testing.T) {
	base := os.Getenv(dbtest.Env)
	if base == "" {
		t.Skip(dbtest.Env + " not set")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	own, done, err := dbtest.Own(ctx, base)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(done)
	store, err := db.Open(ctx, own, db.ManagerSet)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(store.Close)

	first, created, _, err := EnsureRecordingSourceTodo(ctx, store, "rec-a:1:a1", "Write the test", "", "", "")
	if err != nil || !created {
		t.Fatalf("%+v, %v, %v", first, created, err)
	}
	again, created, deleted, err := EnsureRecordingSourceTodo(ctx, store, "rec-a:2:a1", "Write the test", "", "", first.ID)
	if err != nil || created || deleted || again.ID != first.ID {
		t.Fatalf("the next version: %+v, created %v, deleted %v, %v", again, created, deleted, err)
	}
	mine := db.TodoRow{ID: "todo_0123456789abcdef0123456789abcdef", Title: "The owner's own", CreatedAt: time.Now(), UpdatedAt: time.Now()}
	if err := store.CreateTodo(ctx, mine); err != nil {
		t.Fatal(err)
	}
	for _, foreign := range []string{first.ID, mine.ID} {
		if _, _, _, err := EnsureRecordingSourceTodo(ctx, store, "rec-b:1:a1", "Send the notes", "", "", foreign); !errors.Is(err, db.ErrSourceTodoPriorForeign) {
			t.Errorf("%s was taken: %v", foreign, err)
		}
	}
	own2, created, _, err := EnsureRecordingSourceTodo(ctx, store, "rec-b:1:a1", "Send the notes", "", "", "")
	if err != nil || !created || own2.ID == first.ID || own2.ID == mine.ID {
		t.Errorf("after the refusals: %+v, %v, %v", own2, created, err)
	}
}
