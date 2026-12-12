package db

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
)

var ErrAppointmentChanged = errors.New("appointment changed")
var ErrAppointmentDenied = errors.New("appointment caller no longer authorized")

type TodoAppointment struct {
	Owner     assistantwire.AppointmentInstallation
	Ref       wire.AppointmentRef
	Binding   wire.AppointmentBinding
	Approval  wire.AppointmentApprovalID
	TodoID    string
	Title     string
	DueAt     *time.Time
	UpdatedAt time.Time
	Done      bool
}

func (database *DB) Appointment(ctx context.Context, owner assistantwire.AppointmentInstallation, ref wire.AppointmentRef) (TodoAppointment, error) {
	row := TodoAppointment{Owner: owner, Ref: ref}
	err := database.QueryRow(ctx, `SELECT a.binding, a.approval_id, COALESCE(t.id,''), COALESCE(t.title,''), t.due_at,
		COALESCE(t.updated_at, a.installed_at), t.done_at IS NOT NULL
		FROM todo_appointments a LEFT JOIN todos t ON t.id = a.todo_id AND t.item_type = 'personal' AND t.origin = ''
		WHERE a.installation = $1 AND a.installed_at = $2 AND a.external_ref = $3`, owner.StorageID, owner.InstalledAt, ref).
		Scan(&row.Binding, &row.Approval, &row.TodoID, &row.Title, &row.DueAt, &row.UpdatedAt, &row.Done)
	if errors.Is(err, pgx.ErrNoRows) {
		return row, nil
	}
	return row, err
}

func (database *DB) AppointmentConflicts(ctx context.Context, except string, start, end time.Time) ([]time.Time, error) {
	var times []time.Time
	err := database.QueryRow(ctx, `SELECT ARRAY(SELECT DISTINCT due_at FROM todos
		WHERE done_at IS NULL AND due_at >= $1 AND due_at < $2 AND id <> $3 ORDER BY due_at)`, start, end, except).Scan(&times)
	return times, err
}

type appointmentGuardKey struct{}

func WithAppointmentGuard(ctx context.Context, expected TodoAppointment) context.Context {
	return context.WithValue(ctx, appointmentGuardKey{}, expected)
}

func checkAppointmentCaller(ctx context.Context, owner assistantwire.AppointmentInstallation) error {
	if caller, live := assistantwire.AppointmentCaller(ctx); !live || caller != owner {
		return ErrAppointmentDenied
	}
	return nil
}

func checkAppointment(ctx context.Context, row *TodoRow) error {
	expected, guarded := ctx.Value(appointmentGuardKey{}).(TodoAppointment)
	if !guarded {
		return nil
	}
	if expected.TodoID != row.ID || row.DoneAt != nil || row.ItemType != ItemTypePersonal || row.Origin != "" ||
		row.DueAt == nil || !sameMoment(row.DueAt, expected.DueAt) || !row.UpdatedAt.Equal(expected.UpdatedAt) {
		return ErrAppointmentChanged
	}
	return checkAppointmentCaller(ctx, expected.Owner)
}

func LockAppointmentTx(ctx context.Context, tx pgx.Tx, expected TodoAppointment) error {
	row, err := LockTodoTx(ctx, tx, expected.TodoID)
	if err != nil {
		return err
	}
	return checkAppointment(WithAppointmentGuard(ctx, expected), row)
}
