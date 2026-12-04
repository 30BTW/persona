package db

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// InboxTodoLink is a to-do's direct backlink or a task link with Inbox metadata.
type InboxTodoLink struct {
	InboxItem string
	Todo      string
	Backlink  bool
	Captured  bool // membership in pt_items, available for backlinks
}

// InboxTodoLinks reads both sources of item-level associations for a page.
func (d *DB) InboxTodoLinks(ctx context.Context, ids []string) ([]InboxTodoLink, error) {
	rows, err := d.pool.Query(ctx, `
		SELECT t.inbox_item, t.id, true, p.todo_id IS NOT NULL
		FROM todos t LEFT JOIN pt_items p ON p.todo_id = t.id
		WHERE t.inbox_item <> '' AND t.inbox_item = ANY($1)
		UNION ALL
		SELECT meta_json->>'inbox_item_id', task_id, false, false
		FROM task_links
		WHERE jsonb_typeof(meta_json->'inbox_item_id') = 'string' AND meta_json->>'inbox_item_id' = ANY($1)`, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (InboxTodoLink, error) {
		var link InboxTodoLink
		err := row.Scan(&link.InboxItem, &link.Todo, &link.Backlink, &link.Captured)
		return link, err
	})
}
