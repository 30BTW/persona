package db

import (
	"context"
	"fmt"
	"strconv"

	"github.com/jackc/pgx/v5"
)

type todoListSeqTriggerSpec struct {
	table         string
	fallbackTable string
	trigger       string
	fn            string
}

var todoListSeqTriggers = []todoListSeqTriggerSpec{
	{table: todosTable, fallbackTable: "tasks", trigger: "todo_list_seq_" + todosTable, fn: "bump_todo_list_seq"},
	{table: "todo_supervision", trigger: "todo_list_seq_todo_supervision", fn: "bump_todo_list_seq"},
	{table: "todo_blockers", trigger: "todo_list_seq_todo_blockers", fn: "bump_todo_list_seq"},
	{table: "todo_repository_sets", trigger: "todo_list_seq_todo_repository_sets", fn: "bump_todo_list_seq"},
	{table: "task_plans", trigger: "todo_list_seq_task_plans", fn: "bump_todo_list_seq"},
	{table: "task_briefs", trigger: "todo_list_seq_task_briefs", fn: "bump_todo_list_seq"},
	{table: "task_brief_todos", trigger: "todo_list_seq_task_brief_todos", fn: "bump_todo_list_seq"},
	{table: "todo_category_assignments", trigger: "todo_list_seq_todo_category_assignments", fn: "bump_todo_list_seq"},
	{table: "settings", trigger: "todo_list_seq_settings", fn: "bump_todo_list_seq_settings"},
	{table: "setting_map_entries", trigger: "todo_list_seq_setting_map_entries", fn: "bump_todo_list_seq_setting_map_entries"},
}

// TodoListSourceVersion returns the monotonic committed sequence number maintained by deferred
// constraint triggers across every table behind the to-do list's database reads. A single-row PK
// lookup observes commits from all connections and writers in the same MVCC snapshot.
func (d *DB) TodoListSourceVersion(ctx context.Context) (string, error) {
	var seq int64
	err := d.pool.QueryRow(ctx, `SELECT COALESCE((SELECT seq FROM todo_list_seq WHERE singleton = 1), 0)`).Scan(&seq)
	if err != nil {
		return "", err
	}
	return strconv.FormatInt(seq, 10), nil
}

// installTodoListSeqTriggers ensures all deferred constraint triggers feeding todo_list_seq are
// installed on the manager schema. Triggers live here rather than in the forward migration so
// N-1 rolling upgrades keep trigger creation off existing tables during migration apply.
func (d *DB) installTodoListSeqTriggers(ctx context.Context) error {
	names := make([]string, len(todoListSeqTriggers))
	for i, spec := range todoListSeqTriggers {
		names[i] = spec.trigger
	}
	var hasSeqTable bool
	var installed int
	err := d.pool.QueryRow(ctx, `SELECT to_regclass('todo_list_seq') IS NOT NULL,
		COALESCE((
			SELECT count(*) FROM pg_trigger g
			JOIN pg_class c ON c.oid = g.tgrelid
			JOIN pg_namespace n ON n.oid = c.relnamespace
			JOIN pg_proc p ON p.oid = g.tgfoid
			WHERE n.nspname = current_schema()
				AND NOT g.tgisinternal
				AND g.tgenabled = 'O'
				AND g.tgdeferrable
				AND g.tginitdeferred
				AND g.tgname = ANY($1::text[])
				AND p.proname IN ('bump_todo_list_seq', 'bump_todo_list_seq_settings', 'bump_todo_list_seq_setting_map_entries')
		), 0)`, names).Scan(&hasSeqTable, &installed)
	if err != nil {
		return fmt.Errorf("check todo_list_seq triggers: %w", err)
	}
	if !hasSeqTable || installed == len(todoListSeqTriggers) {
		return nil
	}
	return pgx.BeginFunc(ctx, d.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('todo_list_seq_triggers', 0))`); err != nil {
			return fmt.Errorf("lock todo_list_seq triggers: %w", err)
		}
		for _, spec := range todoListSeqTriggers {
			table, err := resolveTodoListSeqTable(ctx, tx, spec)
			if err != nil {
				return err
			}
			if table == "" {
				continue
			}
			var present bool
			err = tx.QueryRow(ctx, `SELECT EXISTS (
				SELECT 1 FROM pg_trigger g
				JOIN pg_class c ON c.oid = g.tgrelid
				JOIN pg_namespace n ON n.oid = c.relnamespace
				JOIN pg_proc p ON p.oid = g.tgfoid
				WHERE n.nspname = current_schema()
					AND c.relname = $1
					AND NOT g.tgisinternal
					AND g.tgname = $2
					AND g.tgenabled = 'O'
					AND g.tgdeferrable
					AND g.tginitdeferred
					AND p.proname = $3
			)`, table, spec.trigger, spec.fn).Scan(&present)
			if err != nil {
				return fmt.Errorf("inspect trigger %s on %s: %w", spec.trigger, table, err)
			}
			if present {
				continue
			}
			if _, err := tx.Exec(ctx, `DROP TRIGGER IF EXISTS `+spec.trigger+` ON `+table); err != nil {
				return fmt.Errorf("drop trigger %s on %s: %w", spec.trigger, table, err)
			}
			create := `CREATE CONSTRAINT TRIGGER ` + spec.trigger +
				` AFTER INSERT OR UPDATE OR DELETE ON ` + table +
				` DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION ` + spec.fn + `()`
			if _, err := tx.Exec(ctx, create); err != nil {
				return fmt.Errorf("create trigger %s on %s: %w", spec.trigger, table, err)
			}
		}
		return nil
	})
}

func resolveTodoListSeqTable(ctx context.Context, tx pgx.Tx, spec todoListSeqTriggerSpec) (string, error) {
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, spec.table).Scan(&exists); err != nil {
		return "", fmt.Errorf("check table %s: %w", spec.table, err)
	}
	if exists {
		return spec.table, nil
	}
	if spec.fallbackTable == "" {
		return "", nil
	}
	if err := tx.QueryRow(ctx, `SELECT to_regclass($1) IS NOT NULL`, spec.fallbackTable).Scan(&exists); err != nil {
		return "", fmt.Errorf("check table %s: %w", spec.fallbackTable, err)
	}
	if exists {
		return spec.fallbackTable, nil
	}
	return "", nil
}
