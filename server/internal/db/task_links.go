package db

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// TaskLinkRole describes why a task is associated with an external reference. Its zero value is invalid.
type TaskLinkRole struct{ name string }

// String returns the stored role name.
func (role TaskLinkRole) String() string { return role.name }

// TaskLinkDelivery is the only role that can participate in delivery acceptance.
func TaskLinkDelivery() TaskLinkRole { return TaskLinkRole{name: "delivery"} }

// TaskLinkReference points to related information.
func TaskLinkReference() TaskLinkRole { return TaskLinkRole{name: "reference"} }

// TaskLinkContext supplies background for a task.
func TaskLinkContext() TaskLinkRole { return TaskLinkRole{name: "context"} }

// ErrInvalidTaskLinkRole means a write or a role filter supplied an unknown role.
var ErrInvalidTaskLinkRole = errors.New("invalid task link role")

func (role TaskLinkRole) validate() error {
	switch role {
	case TaskLinkDelivery(), TaskLinkReference(), TaskLinkContext():
		return nil
	default:
		return fmt.Errorf("%w: %q", ErrInvalidTaskLinkRole, role.name)
	}
}

// TaskLinkAttributes holds the mutable fields. A nil MetaJSON stores an empty JSON object.
type TaskLinkAttributes struct {
	SourceExtension string
	Role            TaskLinkRole
	DeliveryState   string // Set only for TaskLinkDelivery.
	Label           string
	URL             string
	MetaJSON        json.RawMessage
}

// TaskLinkRow is a manager's stored association between a task and an external reference.
type TaskLinkRow struct {
	ID          string
	TaskID      string
	Kind        string
	ExternalRef string
	TaskLinkAttributes
	CreatedAt time.Time
	UpdatedAt time.Time
}

// TaskLinkStore persists generic associations. The existing binding stores own external sources and thread routing.
type TaskLinkStore struct {
	queries interface {
		rowQuerier
		QueryRow(context.Context, string, ...any) pgx.Row
	}
}

// TaskLinks uses the manager's existing pool.
func (d *DB) TaskLinks() TaskLinkStore { return TaskLinkStore{queries: d.pool} }

// TaskLinksTx uses the caller's transaction for all operations on the returned store.
func TaskLinksTx(tx pgx.Tx) TaskLinkStore { return TaskLinkStore{queries: tx} }

const (
	TaskLinkInboxItemKind       = "inbox_item"
	TaskLinkExternalBindingKind = "external_binding"
	TaskLinkInboxRefPrefix      = "inbox:"
	TaskLinkBindingRefPrefix    = "binding:"
)

const taskLinkColumns = `id, task_id, kind, external_ref, source_extension, role, delivery_state,
	label, url, meta_json, created_at, updated_at`

// CreateLink inserts a link with an explicit role and returns the stored row.
func (s TaskLinkStore) CreateLink(ctx context.Context, link TaskLinkRow) (TaskLinkRow, error) {
	return s.insertLink(ctx, link, "")
}

// SaveInboxTaskLink keeps the same identity when a manual association is retried.
func (s TaskLinkStore) SaveInboxTaskLink(ctx context.Context, link TaskLinkRow) (TaskLinkRow, error) {
	return s.insertLink(ctx, link, `ON CONFLICT (id) DO UPDATE SET
		kind = EXCLUDED.kind, label = EXCLUDED.label, url = EXCLUDED.url, meta_json = EXCLUDED.meta_json,
		updated_at = CASE WHEN (task_links.kind, task_links.label, task_links.url, task_links.meta_json)
			IS DISTINCT FROM (EXCLUDED.kind, EXCLUDED.label, EXCLUDED.url, EXCLUDED.meta_json)
			THEN EXCLUDED.updated_at ELSE task_links.updated_at END`)
}

func (s TaskLinkStore) insertLink(ctx context.Context, link TaskLinkRow, conflict string) (TaskLinkRow, error) {
	if err := link.Role.validate(); err != nil {
		return TaskLinkRow{}, err
	}
	return scanTaskLink(s.queries.QueryRow(ctx, `INSERT INTO task_links (`+taskLinkColumns+`)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, COALESCE($10, '{}'::jsonb), $11, $12) `+conflict+`
		RETURNING `+taskLinkColumns, link.ID, link.TaskID, link.Kind, link.ExternalRef, link.SourceExtension,
		link.Role.name, link.DeliveryState, link.Label, link.URL, link.MetaJSON, link.CreatedAt, link.UpdatedAt))
}

// GetLink reads a link by ID. A missing link returns pgx.ErrNoRows.
func (s TaskLinkStore) GetLink(ctx context.Context, id string) (TaskLinkRow, error) {
	return scanTaskLink(s.queries.QueryRow(ctx, `SELECT `+taskLinkColumns+` FROM task_links WHERE id = $1`, id))
}

// UpdateLink replaces a link's attributes and update time within its owning task.
// A missing link returns pgx.ErrNoRows.
func (s TaskLinkStore) UpdateLink(ctx context.Context, taskID, id string, attributes TaskLinkAttributes, at time.Time) (TaskLinkRow, error) {
	if err := attributes.Role.validate(); err != nil {
		return TaskLinkRow{}, err
	}
	return scanTaskLink(s.queries.QueryRow(ctx, `UPDATE task_links SET source_extension = $2, role = $3,
		delivery_state = $4, label = $5, url = $6, meta_json = COALESCE($7, '{}'::jsonb), updated_at = $8
		WHERE id = $1 AND task_id = $9 RETURNING `+taskLinkColumns, id, attributes.SourceExtension, attributes.Role.name,
		attributes.DeliveryState, attributes.Label, attributes.URL, attributes.MetaJSON, at, taskID))
}

// DeleteLink removes a link within its owning task. A missing link returns pgx.ErrNoRows.
func (s TaskLinkStore) DeleteLink(ctx context.Context, taskID, id string) error {
	return s.queries.QueryRow(ctx, `DELETE FROM task_links WHERE task_id = $1 AND id = $2 RETURNING id`, taskID, id).Scan(&id)
}

// ListForTask reads a task's links by ID order. A nil role includes every role.
func (s TaskLinkStore) ListForTask(ctx context.Context, taskID string, role *TaskLinkRole) ([]TaskLinkRow, error) {
	return s.listTaskLinks(ctx, role, `task_id = $2`, taskID)
}

// ListForExternalRef reads links to the exact kind and external reference by ID order. A nil role includes every role.
func (s TaskLinkStore) ListForExternalRef(ctx context.Context, kind, externalRef string, role *TaskLinkRole) ([]TaskLinkRow, error) {
	return s.listTaskLinks(ctx, role, `kind = $2 AND external_ref = $3`, kind, externalRef)
}

func (s TaskLinkStore) listTaskLinks(ctx context.Context, role *TaskLinkRole, predicate string, keys ...any) ([]TaskLinkRow, error) {
	var roleName *string
	if role != nil {
		if err := role.validate(); err != nil {
			return nil, err
		}
		roleName = &role.name
	}
	rows, err := s.queries.Query(ctx, `SELECT `+taskLinkColumns+` FROM task_links
		WHERE `+predicate+` AND ($1::text IS NULL OR role = $1) ORDER BY id`, append([]any{roleName}, keys...)...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (TaskLinkRow, error) { return scanTaskLink(row) })
}

func scanTaskLink(row pgx.Row) (TaskLinkRow, error) {
	var link TaskLinkRow
	err := row.Scan(&link.ID, &link.TaskID, &link.Kind, &link.ExternalRef, &link.SourceExtension,
		&link.Role.name, &link.DeliveryState, &link.Label, &link.URL, &link.MetaJSON, &link.CreatedAt, &link.UpdatedAt)
	return link, err
}
