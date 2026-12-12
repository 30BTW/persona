package db

import (
	"context"
	"errors"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

func TestConcurrentAppointmentCreationAndStaleWriters(t *testing.T) {
	database := open(t)
	now := time.Now().UTC().Truncate(time.Microsecond)
	owner := assistantwire.AppointmentInstallation{StorageID: "slot", Extension: "example", InstalledAt: now}
	ctx := assistantwire.WithAppointmentCaller(t.Context(), owner, func() bool { return true })
	due := now.Add(time.Hour)
	results := make(chan error, 2)
	start := make(chan struct{})
	for index := range 2 {
		go func() {
			<-start
			appointment := TodoAppointment{Owner: owner, Ref: "next", Binding: wire.AppointmentBinding(fmt.Sprintf("binding-%d", index)),
				Approval: wire.AppointmentApprovalID(fmt.Sprintf("approval-%d", index))}
			results <- database.CreateTodo(ctx, TodoRow{ID: fmt.Sprintf("todo_%d", index), Title: "Visit", CreatedAt: now,
				UpdatedAt: now, DueAt: &due, ItemType: ItemTypePersonal, Appointment: &appointment})
		}()
	}
	close(start)
	winners := 0
	for range 2 {
		if err := <-results; err == nil {
			winners++
		} else if !errors.Is(err, ErrAppointmentChanged) {
			t.Fatal(err)
		}
	}
	rows, err := database.ListTodos(ctx)
	if err != nil || winners != 1 || len(rows) != 1 {
		t.Fatalf("%d winners, %d to-dos: %v", winners, len(rows), err)
	}
	bound, err := database.Appointment(ctx, owner, "next")
	if err != nil || bound.TodoID != rows[0].ID || !bound.DueAt.Equal(due) {
		t.Fatalf("binding did not commit with its to-do: %+v %v", bound, err)
	}
	replay := bound
	replay.Ref, replay.Binding = "different", "different"
	if err := database.CreateTodo(ctx, TodoRow{ID: "todo_replay", Title: "Visit", CreatedAt: now, UpdatedAt: now,
		DueAt: &due, ItemType: ItemTypePersonal, Appointment: &replay}); !errors.Is(err, ErrAppointmentChanged) {
		t.Fatalf("one approval created two bookings: %v", err)
	}
	stale := WithAppointmentGuard(ctx, bound)
	manual := due.Add(time.Hour)
	if _, err := database.EditTodo(ctx, bound.TodoID, TodoEdit{SetDue: true, DueAt: &manual}, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := database.DeleteTodo(stale, bound.TodoID); !errors.Is(err, ErrAppointmentChanged) {
		t.Fatalf("cancel after owner edit: %v", err)
	}
	done := true
	if _, err := database.EditTodo(stale, bound.TodoID, TodoEdit{Done: &done}, now.Add(2*time.Second)); !errors.Is(err, ErrAppointmentChanged) {
		t.Fatalf("finish after owner edit: %v", err)
	}
	itemType := ItemTypeTask
	if _, err := database.EditTodo(ctx, bound.TodoID, TodoEdit{ItemType: &itemType}, now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	current, err := database.Appointment(ctx, owner, "next")
	if err != nil || current.TodoID != "" || current.DueAt != nil || current.Binding != bound.Binding {
		t.Fatalf("a task must not remain writable as a personal appointment: %+v %v", current, err)
	}
}

func TestAppointmentRetiredWhileWaitingForTodoLock(t *testing.T) {
	database := open(t)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	now := time.Now().UTC().Truncate(time.Microsecond)
	due := now.Add(time.Hour)
	owner := assistantwire.AppointmentInstallation{StorageID: "slot", Extension: "example", InstalledAt: now}
	var retired atomic.Bool
	caller := assistantwire.WithAppointmentCaller(ctx, owner, func() bool { return !retired.Load() })
	appointment := TodoAppointment{Owner: owner, Ref: "visit", Binding: "handle", Approval: "approved"}
	todo := TodoRow{ID: "todo_visit", Title: "Visit", CreatedAt: now, UpdatedAt: now,
		DueAt: &due, ItemType: ItemTypePersonal, Appointment: &appointment}
	if err := database.CreateTodo(caller, todo); err != nil {
		t.Fatal(err)
	}
	bound, err := database.Appointment(ctx, owner, appointment.Ref)
	if err != nil {
		t.Fatal(err)
	}
	result := make(chan error, 1)
	err = database.Transaction(ctx, func(tx pgx.Tx) error {
		if _, err := LockTodoTx(ctx, tx, todo.ID); err != nil {
			return err
		}
		go func() { result <- database.DeleteTodo(WithAppointmentGuard(caller, bound), todo.ID) }()
		tick := time.NewTicker(5 * time.Millisecond)
		defer tick.Stop()
		for {
			var waiting bool
			err := database.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_stat_activity WHERE datname = current_database()
				AND $1::int = ANY(pg_blocking_pids(pid)))`, tx.Conn().PgConn().PID()).Scan(&waiting)
			if err != nil {
				return err
			}
			if waiting {
				retired.Store(true)
				return nil
			}
			select {
			case <-tick.C:
			case <-ctx.Done():
				return ctx.Err()
			case err := <-result:
				return errors.Join(errors.New("cancel did not wait for the to-do"), err)
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-result; !errors.Is(err, ErrAppointmentDenied) {
		t.Fatalf("cancel after retirement: %v", err)
	}
	done := true
	if _, err := database.EditTodo(WithAppointmentGuard(caller, bound), todo.ID, TodoEdit{Done: &done}, now.Add(time.Second)); !errors.Is(err, ErrAppointmentDenied) {
		t.Fatalf("finish after retirement: %v", err)
	}
	current, err := database.Appointment(ctx, owner, appointment.Ref)
	if err != nil || current.TodoID != todo.ID || current.Done || current.DueAt == nil || !current.DueAt.Equal(due) {
		t.Fatalf("lost appointment after retirement: %+v %v", current, err)
	}
	todo.ID = "todo_other"
	appointment.Ref, appointment.Binding, appointment.Approval = "other", "other-handle", "other-approval"
	if err := database.CreateTodo(caller, todo); !errors.Is(err, ErrAppointmentDenied) {
		t.Fatalf("create after retirement: %v", err)
	}
	rows, err := database.ListTodos(ctx)
	if err != nil || len(rows) != 1 || rows[0].ID != bound.TodoID {
		t.Fatalf("retired insert did not roll back: %+v %v", rows, err)
	}
}
