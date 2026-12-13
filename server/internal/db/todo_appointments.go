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

type AppointmentRevision struct {
	Owner              assistantwire.AppointmentInstallation
	Version            string
	Source             string
	BuiltinPredecessor bool
	UpdatedAt          time.Time
	TrustedBuiltin     bool
}

type appointmentScope struct {
	revision AppointmentRevision
	grant    string
	run      string
	storage  bool
}

type appointmentScopeKey struct{}

func WithAppointmentScope(ctx context.Context, revision AppointmentRevision, grant, run string, storage bool) context.Context {
	return context.WithValue(ctx, appointmentScopeKey{}, appointmentScope{revision, grant, run, storage})
}

func AppointmentRevisionOf(ctx context.Context) AppointmentRevision {
	scope, _ := ctx.Value(appointmentScopeKey{}).(appointmentScope)
	return scope.revision
}

func fenceAppointmentTx(ctx context.Context, tx pgx.Tx, appointment *TodoAppointment) error {
	scope, scoped := ctx.Value(appointmentScopeKey{}).(appointmentScope)
	if !scoped {
		return nil
	}
	if appointment == nil {
		expected, guarded := ctx.Value(appointmentGuardKey{}).(TodoAppointment)
		if !guarded {
			return nil
		}
		appointment = &expected
	}
	owner := appointment.Owner
	if scope.revision.Owner != owner || scope.run == "" || scope.revision.UpdatedAt.IsZero() {
		return ErrAppointmentDenied
	}
	var allowed bool
	revision := scope.revision
	err := tx.QueryRow(ctx, `SELECT true FROM plugins WHERE `+extensionRecordMatch+`
		AND updated_at=$7 AND enabled AND (granted->'hub') ? $8 FOR SHARE`,
		owner.StorageID, owner.Extension, revision.Version, owner.InstalledAt, revision.Source, revision.BuiltinPredecessor, revision.UpdatedAt, scope.grant).Scan(&allowed)
	if err == nil && scope.storage {
		err = tx.QueryRow(ctx, `SELECT true FROM extension_storage_spaces WHERE plugin=$1 AND installed_at=$2
			AND NOT retained AND runtime=$3 FOR SHARE`, owner.StorageID, owner.InstalledAt, scope.run).Scan(&allowed)
	}
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrAppointmentDenied
	}
	return err
}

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

type appointmentDeadlineKey struct{}

func WithAppointmentDeadline(ctx context.Context, deadline time.Time) context.Context {
	return context.WithValue(ctx, appointmentDeadlineKey{}, deadline)
}

func WithAppointmentGuard(ctx context.Context, expected TodoAppointment) context.Context {
	return context.WithValue(ctx, appointmentGuardKey{}, expected)
}

func checkAppointmentCaller(ctx context.Context, owner assistantwire.AppointmentInstallation) error {
	if deadline, ok := ctx.Value(appointmentDeadlineKey{}).(time.Time); ok && !time.Now().Before(deadline) {
		return ErrAppointmentDenied
	}
	if scope, scoped := ctx.Value(appointmentScopeKey{}).(appointmentScope); scoped {
		if scope.revision.Owner != owner || ctx.Err() != nil {
			return ErrAppointmentDenied
		}
		return nil
	}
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
	if err := fenceAppointmentTx(ctx, tx, &expected); err != nil {
		return err
	}
	row, err := LockTodoTx(ctx, tx, expected.TodoID)
	if err != nil {
		return err
	}
	if err := checkAppointment(WithAppointmentGuard(ctx, expected), row); err != nil {
		return err
	}
	var matched bool
	err = tx.QueryRow(ctx, `SELECT true FROM todo_appointments WHERE installation=$1 AND installed_at=$2
		AND external_ref=$3 AND binding=$4 AND todo_id=$5 FOR SHARE`, expected.Owner.StorageID, expected.Owner.InstalledAt,
		expected.Ref, expected.Binding, expected.TodoID).Scan(&matched)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrAppointmentChanged
	}
	return err
}
