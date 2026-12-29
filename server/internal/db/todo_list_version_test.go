package db

import (
	"context"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgproto3"
)

func TestTodoListSourceVersionSingleRowQuery(t *testing.T) {
	var seq atomic.Int64
	seq.Store(7)
	var seenQueries []string
	d := openWriteTestDB(t, false, func(b *pgproto3.Backend) {
		for q := readWriteTestQuery(b); q != ""; q = readWriteTestQuery(b) {
			seenQueries = append(seenQueries, q)
			if strings.Contains(strings.ToUpper(q), "UNION ALL") {
				t.Errorf("TodoListSourceVersion must not run UNION ALL: %q", q)
				return
			}
			if !strings.Contains(q, "FROM todo_list_seq WHERE singleton = 1") {
				t.Errorf("unexpected query %q", q)
				return
			}
			b.Send(&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{{Name: []byte("seq"), DataTypeOID: 20, DataTypeSize: 8}}})
			b.Send(&pgproto3.DataRow{Values: [][]byte{[]byte(strconv.FormatInt(seq.Load(), 10))}})
			b.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT 1")})
			b.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
			if b.Flush() != nil {
				return
			}
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	v1, err := d.TodoListSourceVersion(ctx)
	if err != nil || v1 != "7" {
		t.Fatalf("TodoListSourceVersion = %q, %v; want \"7\"", v1, err)
	}
	seq.Store(8)
	v2, err := d.TodoListSourceVersion(ctx)
	if err != nil || v2 != "8" {
		t.Fatalf("TodoListSourceVersion after bump = %q, %v; want \"8\"", v2, err)
	}
	if len(seenQueries) != 2 {
		t.Fatalf("got %d queries, want 2", len(seenQueries))
	}
}

func TestInstallTodoListSeqTriggersFastPathAndInstall(t *testing.T) {
	t.Run("fast path skips DDL when already installed", func(t *testing.T) {
		var ddlCalls atomic.Int32
		d := openWriteTestDB(t, false, func(b *pgproto3.Backend) {
			for q := readWriteTestQuery(b); q != ""; q = readWriteTestQuery(b) {
				if strings.Contains(q, "CREATE CONSTRAINT TRIGGER") || strings.Contains(q, "DROP TRIGGER") || q == "begin" {
					ddlCalls.Add(1)
				}
				b.Send(&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{
					{Name: []byte("has_table"), DataTypeOID: 16, DataTypeSize: 1},
					{Name: []byte("installed"), DataTypeOID: 23, DataTypeSize: 4},
				}})
				b.Send(&pgproto3.DataRow{Values: [][]byte{[]byte("t"), []byte(strconv.Itoa(len(todoListSeqTriggers)))}})
				b.Send(&pgproto3.CommandComplete{CommandTag: []byte("SELECT 1")})
				b.Send(&pgproto3.ReadyForQuery{TxStatus: 'I'})
				if b.Flush() != nil {
					return
				}
			}
		})
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := d.installTodoListSeqTriggers(ctx); err != nil {
			t.Fatalf("installTodoListSeqTriggers fast path: %v", err)
		}
		if ddlCalls.Load() != 0 {
			t.Fatalf("fast path ran %d DDL/tx statements, want 0", ddlCalls.Load())
		}
	})

	t.Run("installs deferred constraint triggers for every source table", func(t *testing.T) {
		var created []string
		var locked atomic.Bool
		d := openWriteTestDB(t, false, func(b *pgproto3.Backend) {
			status := byte('I')
			for q := readWriteTestQuery(b); q != ""; q = readWriteTestQuery(b) {
				tag := "SELECT 1"
				switch {
				case q == "begin":
					status = 'T'
					tag = "BEGIN"
				case q == "commit":
					status = 'I'
					tag = "COMMIT"
				case strings.Contains(q, "SELECT to_regclass('todo_list_seq') IS NOT NULL"):
					b.Send(&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{
						{Name: []byte("has_table"), DataTypeOID: 16, DataTypeSize: 1},
						{Name: []byte("installed"), DataTypeOID: 23, DataTypeSize: 4},
					}})
					b.Send(&pgproto3.DataRow{Values: [][]byte{[]byte("t"), []byte("0")}})
				case strings.Contains(q, "pg_advisory_xact_lock"):
					locked.Store(true)
				case strings.HasPrefix(q, "SELECT to_regclass("):
					b.Send(&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{{Name: []byte("exists"), DataTypeOID: 16, DataTypeSize: 1}}})
					b.Send(&pgproto3.DataRow{Values: [][]byte{[]byte("t")}})
				case strings.Contains(q, "SELECT EXISTS"):
					b.Send(&pgproto3.RowDescription{Fields: []pgproto3.FieldDescription{{Name: []byte("present"), DataTypeOID: 16, DataTypeSize: 1}}})
					b.Send(&pgproto3.DataRow{Values: [][]byte{[]byte("f")}})
				case strings.HasPrefix(q, "DROP TRIGGER IF EXISTS "):
					tag = "DROP TRIGGER"
				case strings.HasPrefix(q, "CREATE CONSTRAINT TRIGGER "):
					created = append(created, q)
					tag = "CREATE TRIGGER"
				default:
					t.Errorf("unexpected query %q", q)
					return
				}
				b.Send(&pgproto3.CommandComplete{CommandTag: []byte(tag)})
				b.Send(&pgproto3.ReadyForQuery{TxStatus: status})
				if b.Flush() != nil {
					return
				}
			}
		})
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		if err := d.installTodoListSeqTriggers(ctx); err != nil {
			t.Fatalf("installTodoListSeqTriggers: %v", err)
		}
		if !locked.Load() {
			t.Fatal("expected advisory xact lock during trigger installation")
		}
		if len(created) != len(todoListSeqTriggers) {
			t.Fatalf("created %d triggers, want %d: %v", len(created), len(todoListSeqTriggers), created)
		}
		for i, spec := range todoListSeqTriggers {
			wantSubstr := "CREATE CONSTRAINT TRIGGER " + spec.trigger + " AFTER INSERT OR UPDATE OR DELETE ON " + spec.table + " DEFERRABLE INITIALLY DEFERRED FOR EACH ROW EXECUTE FUNCTION " + spec.fn + "()"
			if created[i] != wantSubstr {
				t.Errorf("trigger %d = %q, want %q", i, created[i], wantSubstr)
			}
		}
	})
}

func TestTodoListSourceVersionTriggers(t *testing.T) {
	d := open(t)
	other := connectTestDB(t)
	ctx := t.Context()

	readSeq := func(conn *DB) int64 {
		t.Helper()
		raw, err := conn.TodoListSourceVersion(ctx)
		if err != nil {
			t.Fatalf("TodoListSourceVersion: %v", err)
		}
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			t.Fatalf("parse seq %q: %v", raw, err)
		}
		return n
	}

	assertBumped := func(name string, prev int64) int64 {
		t.Helper()
		cur := readSeq(d)
		if cur <= prev {
			t.Fatalf("%s: seq=%d did not advance past %d", name, cur, prev)
		}
		if otherCur := readSeq(other); otherCur != cur {
			t.Fatalf("%s: cross-connection seq=%d, want %d", name, otherCur, cur)
		}
		return cur
	}

	assertUnchanged := func(name string, prev int64) {
		t.Helper()
		if cur := readSeq(d); cur != prev {
			t.Fatalf("%s: seq=%d changed unexpectedly from %d", name, cur, prev)
		}
	}

	seq := readSeq(d)
	if seq < 1 {
		t.Fatalf("initial seq=%d, want >= 1", seq)
	}

	at := time.Now().UTC().Truncate(time.Microsecond)
	const todoID = "todo_seq_test_1"
	const todoID2 = "todo_seq_test_2"

	// 1. todos (insert, update, cross-connection write, delete)
	createTodoState(t, d, todoID, at)
	seq = assertBumped("todos insert", seq)

	if _, err := other.pool.Exec(ctx, `UPDATE `+todosTable+` SET title = 'updated' WHERE id = $1`, todoID); err != nil {
		t.Fatal(err)
	}
	seq = assertBumped("todos cross-connection update", seq)

	// 2. todo_supervision (insert, update, delete)
	if _, err := d.pool.Exec(ctx, `INSERT INTO todo_supervision (todo_id, supervisor) VALUES ($1, 'sup-1')`, todoID); err != nil {
		t.Fatal(err)
	}
	seq = assertBumped("todo_supervision insert", seq)
	if _, err := d.pool.Exec(ctx, `UPDATE todo_supervision SET round = 1 WHERE todo_id = $1`, todoID); err != nil {
		t.Fatal(err)
	}
	seq = assertBumped("todo_supervision update", seq)
	if _, err := d.pool.Exec(ctx, `DELETE FROM todo_supervision WHERE todo_id = $1`, todoID); err != nil {
		t.Fatal(err)
	}
	seq = assertBumped("todo_supervision delete", seq)

	// 3. todo_blockers (insert, update, delete)
	if _, err := d.pool.Exec(ctx, `INSERT INTO todo_blockers (id, todo_id, kind, target_ref) VALUES ('blk_1', $1, 'manual_wait', 'ref')`, todoID); err != nil {
		t.Fatal(err)
	}
	seq = assertBumped("todo_blockers insert", seq)
	if _, err := d.pool.Exec(ctx, `UPDATE todo_blockers SET attempts = 1 WHERE id = 'blk_1'`); err != nil {
		t.Fatal(err)
	}
	seq = assertBumped("todo_blockers update", seq)
	if _, err := d.pool.Exec(ctx, `DELETE FROM todo_blockers WHERE id = 'blk_1'`); err != nil {
		t.Fatal(err)
	}
	seq = assertBumped("todo_blockers delete", seq)

	// 4. todo_repository_sets (insert, update, delete)
	if _, err := d.pool.Exec(ctx, `INSERT INTO todo_repository_sets (todo_id, revision, repositories) VALUES ($1, 1, '[]'::jsonb)`, todoID); err != nil {
		t.Fatal(err)
	}
	seq = assertBumped("todo_repository_sets insert", seq)
	if _, err := d.pool.Exec(ctx, `UPDATE todo_repository_sets SET revision = 2 WHERE todo_id = $1`, todoID); err != nil {
		t.Fatal(err)
	}
	seq = assertBumped("todo_repository_sets update", seq)
	if _, err := d.pool.Exec(ctx, `DELETE FROM todo_repository_sets WHERE todo_id = $1`, todoID); err != nil {
		t.Fatal(err)
	}
	seq = assertBumped("todo_repository_sets delete", seq)

	// 5. task_plans (insert, update, delete)
	if _, err := d.pool.Exec(ctx, `INSERT INTO task_plans (id, conversation, tasks) VALUES ('plan_1', 'conv_1', '[]'::jsonb)`); err != nil {
		t.Fatal(err)
	}
	seq = assertBumped("task_plans insert", seq)
	if _, err := d.pool.Exec(ctx, `UPDATE task_plans SET state = 'done' WHERE id = 'plan_1'`); err != nil {
		t.Fatal(err)
	}
	seq = assertBumped("task_plans update", seq)
	if _, err := d.pool.Exec(ctx, `DELETE FROM task_plans WHERE id = 'plan_1'`); err != nil {
		t.Fatal(err)
	}
	seq = assertBumped("task_plans delete", seq)

	// 6. task_briefs & 7. task_brief_todos (insert, update, delete)
	if _, err := d.pool.Exec(ctx, `INSERT INTO task_briefs (id, brief) VALUES ('brief_1', '{}'::jsonb)`); err != nil {
		t.Fatal(err)
	}
	seq = assertBumped("task_briefs insert", seq)
	if _, err := d.pool.Exec(ctx, `UPDATE task_briefs SET state = '{"ok":true}'::jsonb WHERE id = 'brief_1'`); err != nil {
		t.Fatal(err)
	}
	seq = assertBumped("task_briefs update", seq)
	if _, err := d.pool.Exec(ctx, `INSERT INTO task_brief_todos (todo_id, brief_id) VALUES ($1, 'brief_1')`, todoID); err != nil {
		t.Fatal(err)
	}
	seq = assertBumped("task_brief_todos insert", seq)
	if _, err := d.pool.Exec(ctx, `UPDATE task_brief_todos SET reason = 'continue' WHERE todo_id = $1`, todoID); err != nil {
		t.Fatal(err)
	}
	seq = assertBumped("task_brief_todos update", seq)
	if _, err := d.pool.Exec(ctx, `DELETE FROM task_brief_todos WHERE todo_id = $1`, todoID); err != nil {
		t.Fatal(err)
	}
	seq = assertBumped("task_brief_todos delete", seq)
	if _, err := d.pool.Exec(ctx, `DELETE FROM task_briefs WHERE id = 'brief_1'`); err != nil {
		t.Fatal(err)
	}
	seq = assertBumped("task_briefs delete", seq)

	// 8. todo_category_assignments (insert, update, delete)
	if _, err := d.pool.Exec(ctx, `INSERT INTO todo_category_assignments (todo_id, category_source) VALUES ($1, 'manual')`, todoID); err != nil {
		t.Fatal(err)
	}
	seq = assertBumped("todo_category_assignments insert", seq)
	if _, err := d.pool.Exec(ctx, `UPDATE todo_category_assignments SET category_source = 'auto_ai', ai_attempt = 'a1' WHERE todo_id = $1`, todoID); err != nil {
		t.Fatal(err)
	}
	seq = assertBumped("todo_category_assignments update", seq)
	if _, err := d.pool.Exec(ctx, `DELETE FROM todo_category_assignments WHERE todo_id = $1`, todoID); err != nil {
		t.Fatal(err)
	}
	seq = assertBumped("todo_category_assignments delete", seq)

	// 9. settings keys assistant.acceptance and assistant.task_review_dismissals (plus unrelated key check)
	for _, key := range []string{"assistant.acceptance", "assistant.task_review_dismissals"} {
		if _, err := d.pool.Exec(ctx, `INSERT INTO settings (key, value) VALUES ($1, '{}'::jsonb)`, key); err != nil {
			t.Fatal(err)
		}
		seq = assertBumped("settings insert "+key, seq)
		if _, err := d.pool.Exec(ctx, `UPDATE settings SET value = '{"a":1}'::jsonb WHERE key = $1`, key); err != nil {
			t.Fatal(err)
		}
		seq = assertBumped("settings update "+key, seq)
		if _, err := d.pool.Exec(ctx, `DELETE FROM settings WHERE key = $1`, key); err != nil {
			t.Fatal(err)
		}
		seq = assertBumped("settings delete "+key, seq)
	}

	if _, err := d.pool.Exec(ctx, `INSERT INTO settings (key, value) VALUES ('unrelated.seq.test', '"v1"'::jsonb)`); err != nil {
		t.Fatal(err)
	}
	assertUnchanged("unrelated settings insert", seq)
	if _, err := d.pool.Exec(ctx, `UPDATE settings SET value = '"v2"'::jsonb WHERE key = 'unrelated.seq.test'`); err != nil {
		t.Fatal(err)
	}
	assertUnchanged("unrelated settings update", seq)
	if _, err := d.pool.Exec(ctx, `DELETE FROM settings WHERE key = 'unrelated.seq.test'`); err != nil {
		t.Fatal(err)
	}
	assertUnchanged("unrelated settings delete", seq)

	// 10. setting_map_entries for assistant.acceptance (and unrelated setting_key)
	if _, err := d.pool.Exec(ctx, `INSERT INTO setting_map_entries (setting_key, member, payload) VALUES ('assistant.acceptance', 'm1', '{"ok":true}'::jsonb)`); err != nil {
		t.Fatal(err)
	}
	seq = assertBumped("setting_map_entries insert", seq)
	if _, err := d.pool.Exec(ctx, `UPDATE setting_map_entries SET payload = '{"ok":false}'::jsonb WHERE setting_key = 'assistant.acceptance' AND member = 'm1'`); err != nil {
		t.Fatal(err)
	}
	seq = assertBumped("setting_map_entries update", seq)
	if _, err := d.pool.Exec(ctx, `DELETE FROM setting_map_entries WHERE setting_key = 'assistant.acceptance' AND member = 'm1'`); err != nil {
		t.Fatal(err)
	}
	seq = assertBumped("setting_map_entries delete", seq)

	if _, err := d.pool.Exec(ctx, `INSERT INTO setting_map_entries (setting_key, member, payload) VALUES ('sessions.archived', 's1', '{}'::jsonb)`); err != nil {
		t.Fatal(err)
	}
	assertUnchanged("unrelated setting_map_entries insert", seq)

	// Rolled-back transaction must not advance seq.
	tx, err := d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE `+todosTable+` SET title = 'rolled back' WHERE id = $1`, todoID); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	assertUnchanged("rolled back transaction", seq)

	// Multi-row transaction bumps seq exactly once.
	createTodoState(t, d, todoID2, at)
	seq = assertBumped("second todo insert", seq)
	tx, err = d.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE `+todosTable+` SET title = 'batch' WHERE id IN ($1, $2)`, todoID, todoID2); err != nil {
		_ = tx.Rollback(ctx)
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if cur := readSeq(d); cur != seq+1 {
		t.Fatalf("multi-row tx bumped seq from %d to %d, want %d", seq, cur, seq+1)
	}
	seq++

	// Deleting todos bumps seq.
	if _, err := d.pool.Exec(ctx, `DELETE FROM `+todosTable+` WHERE id = $1`, todoID); err != nil {
		t.Fatal(err)
	}
	assertBumped("todos delete", seq)
}
