package db

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"
)

// InboxTodoLink is a to-do's direct backlink or a task link with Inbox metadata.
type InboxTodoLink struct {
	InboxItem  string
	Todo       string
	LinkID     string // task_links.id when backed by task_links; empty for todos.inbox_item backlinks
	Backlink   bool
	Captured   bool // membership in pt_items, available for backlinks
	State      string
	SourceKind string
	Confidence string
	RejectedAt *time.Time
}

// InboxTodoLinks reads both sources of item-level associations for a page, including rejected tombstones
// so callers can suppress stale todos.inbox_item backlinks for rejected (task_id, inbox_item_id) pairs.
func (d *DB) InboxTodoLinks(ctx context.Context, ids []string) ([]InboxTodoLink, error) {
	rows, err := d.pool.Query(ctx, `
		SELECT t.inbox_item, t.id, ''::text, true, p.todo_id IS NOT NULL,
		       'confirmed'::text, 'plan'::text, ''::text, NULL::timestamptz
		FROM todos t LEFT JOIN pt_items p ON p.todo_id = t.id
		WHERE t.inbox_item <> '' AND t.inbox_item = ANY($1)
		UNION ALL
		SELECT meta_json->>'inbox_item_id', task_id, id, false, false,
		       state, source_kind, confidence, rejected_at
		FROM task_links
		WHERE jsonb_typeof(meta_json->'inbox_item_id') = 'string' AND meta_json->>'inbox_item_id' = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (InboxTodoLink, error) {
		var link InboxTodoLink
		err := row.Scan(&link.InboxItem, &link.Todo, &link.LinkID, &link.Backlink, &link.Captured,
			&link.State, &link.SourceKind, &link.Confidence, &link.RejectedAt)
		return link, err
	})
}
