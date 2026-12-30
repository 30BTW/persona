package lifecycle

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
)

func TestImportSerializesBeforeCreation(t *testing.T) {
	ctx := context.Background()
	var creates int
	var mu sync.Mutex
	entered := make(chan struct{})
	release := make(chan struct{})

	actions := reminderTestActions{
		store: nil,
		create: func(context.Context, string, string, db.TodoEdit) (string, error) {
			mu.Lock()
			creates++
			mu.Unlock()
			close(entered)
			<-release
			return "todo-1", nil
		},
	}
	importer := Importer{}
	items := []Reminder{NewReminder("r1", "Buy milk", "", nil, nil)}

	firstDone := make(chan modapi.ReminderImportResult, 1)
	go func() {
		res, err := importer.ImportReminders(ctx, items, actions)
		if err != nil {
			t.Errorf("first import: %v", err)
		}
		firstDone <- res
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("first batch did not reach Create")
	}

	secondDone := make(chan modapi.ReminderImportResult, 1)
	go func() {
		res, err := importer.ImportReminders(ctx, items, actions)
		if err != nil {
			t.Errorf("second import: %v", err)
		}
		secondDone <- res
	}()
	// No channel exposes mutex queueing; give the second batch a moment to block on the batch mutex.
	time.Sleep(50 * time.Millisecond) // sleep-ok: wait for the second batch to queue on the batch mutex
	close(release)

	select {
	case res := <-firstDone:
		if res.Created != 1 {
			t.Fatalf("first result = %+v, want Created 1", res)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("first batch did not finish")
	}
	select {
	case res := <-secondDone:
		if res.Unchanged != 1 || res.Created != 0 {
			t.Fatalf("second result = %+v, want Unchanged 1 and no create", res)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("second batch did not finish after the first")
	}
	mu.Lock()
	defer mu.Unlock()
	if creates != 1 {
		t.Fatalf("Create called %d times, want exactly 1", creates)
	}
}

type reminderTestActions struct {
	store  db.PersonalTodoStore
	create func(context.Context, string, string, db.TodoEdit) (string, error)
}

func (a reminderTestActions) Store() db.PersonalTodoStore { return a.store }
func (a reminderTestActions) Create(ctx context.Context, title, notes string, due db.TodoEdit) (string, error) {
	return a.create(ctx, title, notes, due)
}
func (a reminderTestActions) Remove(context.Context, string) {}
func (a reminderTestActions) Alive(string) bool              { return true }
func (a reminderTestActions) Edit(context.Context, string, db.TodoEdit) error {
	return nil
}
