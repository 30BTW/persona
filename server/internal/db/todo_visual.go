package db

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// TodoVisualRow is the durable, source-revisioned UI v14 view and its mandatory text fallback.
type TodoVisualRow struct {
	TodoID               string
	View                 json.RawMessage
	Summary              string
	SourceRev            time.Time
	SourceConversationID *string
	GeneratedBy          string
	UpdatedAt            time.Time
}

// ErrTodoVisualSourceRevStale rejects a late write without changing the current stored visual.
var (
	ErrTodoVisualSourceRevStale = errors.New("todo visual source revision is older than the stored revision")
	ErrInvalidTodoVisual        = errors.New("invalid todo visual storage shape")
)

// UpsertTodoVisual replaces only the visual sidecar. It deliberately does not update todos.updated_at.
// The row-lock-qualified conflict update is monotonic: equal revisions allow a refresh; older ones conflict.
func (d *DB) UpsertTodoVisual(ctx context.Context, r TodoVisualRow) error {
	tag, err := d.pool.Exec(ctx, `INSERT INTO todo_visuals
		(todo_id, view, summary, source_rev, source_conversation_id, generated_by, updated_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (todo_id) DO UPDATE SET view=EXCLUDED.view, summary=EXCLUDED.summary,
			source_rev=EXCLUDED.source_rev, source_conversation_id=EXCLUDED.source_conversation_id,
			generated_by=EXCLUDED.generated_by, updated_at=EXCLUDED.updated_at
			WHERE todo_visuals.source_rev <= EXCLUDED.source_rev`,
		r.TodoID, r.View, r.Summary, r.SourceRev, r.SourceConversationID, r.GeneratedBy, r.UpdatedAt)
	if err == nil && tag.RowsAffected() == 0 {
		return ErrTodoVisualSourceRevStale
	}
	var pgErr *pgconn.PgError
	if errors.As(err, &pgErr) {
		switch pgErr.Code {
		case "23503":
			return ErrTodoNotFound
		case "23514":
			return ErrInvalidTodoVisual
		}
	}
	return err
}

// GetTodoVisual returns false when the to-do has no adaptive visual.
func (d *DB) GetTodoVisual(ctx context.Context, todoID string) (TodoVisualRow, bool, error) {
	var r TodoVisualRow
	err := d.pool.QueryRow(ctx, `SELECT todo_id, view, summary, source_rev, source_conversation_id, generated_by, updated_at
		FROM todo_visuals WHERE todo_id=$1`, todoID).Scan(&r.TodoID, &r.View, &r.Summary, &r.SourceRev,
		&r.SourceConversationID, &r.GeneratedBy, &r.UpdatedAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return TodoVisualRow{}, false, nil
	}
	return r, err == nil, err
}
