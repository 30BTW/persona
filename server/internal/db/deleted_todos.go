package db

import "context"

// deleted_request_gates keeps two kinds of rows, and nothing of a deleted to-do but its id:
//   - the id alone, for good: a request whose pieces wait for accepted results, what the table was made for
//   - UntoldTodo of the id: a to-do the extensions are not to be told of, for good unless TellDeletedTodos lets it go
//
// No to-do has an id like the second, so what looks for a request never finds it, in an older version either.

// UntoldTodo is the row that keeps the deleted to-do id from the extensions.
func UntoldTodo(id string) string { return "untold:" + id }

// DeletedTodos are the rows of deleted_request_gates.
func (d *DB) DeletedTodos(ctx context.Context) (map[string]bool, error) {
	rows, err := d.pool.Query(ctx, `SELECT id FROM deleted_request_gates`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	deleted := make(map[string]bool)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		deleted[id] = true
	}
	return deleted, rows.Err()
}

// TellDeletedTodos has the extensions told of the deleted to-dos ids: DeleteTodo keeps each from them until it is known that
// they were shown it.
func (d *DB) TellDeletedTodos(ctx context.Context, ids []string) error {
	untold := make([]string, len(ids))
	for i, id := range ids {
		untold[i] = UntoldTodo(id)
	}
	_, err := d.pool.Exec(ctx, `DELETE FROM deleted_request_gates WHERE id = ANY($1)`, untold)
	return err
}
