package repositorystore

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistant/task/records"
	"github.com/nwverse/persona/server/internal/assistant/todo/timeline/timelinewire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/db/todohistory"
)

type historyItem map[string]any

func historyJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func historySQL(t *testing.T, d *Store, sql string) {
	t.Helper()
	if err := d.Transaction(t.Context(), func(tx pgx.Tx) error { _, err := tx.Exec(t.Context(), sql); return err }); err != nil {
		t.Fatal(err)
	}
}

func historyLedger(t *testing.T, d *Store) db.TodoSupervisionRow {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := d.CreateTodo(t.Context(), db.TodoRow{ID: "task", Title: "Check the draft", CreatedAt: now, UpdatedAt: now, Origin: "main"}); err != nil {
		t.Fatal(err)
	}
	return db.TodoSupervisionRow{TodoID: "task", Supervisor: "main", UpdatedAt: now, State: "pending_review"}
}

func TestTodoHistoryMixedReviewsAndReplay(t *testing.T) {
	d, ctx := open(t), t.Context()
	row := historyLedger(t, d)
	var hot, all []historyItem
	for i := range 46 {
		item := historyItem{"at": row.UpdatedAt, "verdict": []string{"rework", "parked", "parked", "timed_out", "needs_user"}[i%5], "note": fmt.Sprintf("review %d", i)}
		switch i % 5 {
		case 1:
			item["agent_wait"] = historyItem{"wake_sent_at": row.UpdatedAt}
		case 2:
			item["watch_observation"] = historyItem{"status": "checked"}
		case 4:
			item["note"] = fmt.Sprintf("outward-promise:%d", i)
		}
		if i == 1 {
			item["agent_wait"] = historyItem{"outcome": "timeout"}
		}
		all = append(all, item)
		hot = append(hot, item)
		row.Reviews = historyJSON(t, hot)
		if err := d.PutTodoSupervision(ctx, row); err != nil {
			t.Fatalf("write %d: %v", i, err)
		}
		if i >= 20 {
			if err := d.PutTodoSupervision(ctx, row); err != nil {
				t.Fatalf("replay %d: %v", i, err)
			}
		}
		hot = records.ReviewTail(hot, row.Reviews)
		if len(hot) > 20 {
			t.Fatal("unbounded in-memory tail")
		}
		row.UpdatedAt = row.UpdatedAt.Add(time.Second)
	}
	rows, err := d.ListTodoSupervision(ctx)
	if err != nil || len(rows) != 1 {
		t.Fatal("ledger unavailable", err)
	}
	var stored []historyItem
	if err = json.Unmarshal(rows[0].Reviews, &stored); err != nil || len(stored) != 20 || stored[0]["agent_wait"] == nil {
		t.Fatal("lost pending wait", err)
	}
	var timeline timelinewire.Todo
	if err = records.Timeline(ctx, d, historyJSON(t, map[string]any{"id": "task", "supervision": rows[0]}), &timeline); err != nil {
		t.Fatal(err)
	}
	if len(timeline.Supervision.Reviews) != len(all) {
		t.Fatal("incomplete review history")
	}
	for i, e := range timeline.Supervision.Reviews {
		if e.Note != all[i]["note"] || e.Verdict != all[i]["verdict"] {
			t.Fatalf("review %d missing or duplicated", i)
		}
	}
	historySQL(t, d, `DELETE FROM todo_history_segments WHERE kind='review' AND version=1`)
	if _, err = todohistory.Read(ctx, d, todohistory.Reviews, "task"); err == nil {
		t.Fatal("missing segment accepted")
	}
}

func TestTodoHistoryBriefRoundReplayAndOrdering(t *testing.T) {
	d, ctx := open(t), t.Context()
	now := time.Now().UTC()
	events := []historyItem{{"kind": "scope", "title_from": "Draft", "title_to": "Final", "approval": historyItem{"conversation": "owner"}}}
	for i := range 90 {
		for _, kind := range []string{"dispatch", "completion"} {
			events = append(events, historyItem{"kind": kind, "todo_id": "task", "round_id": fmt.Sprint(i), "at": now, "change": fmt.Sprint(i)})
		}
	}
	state := historyJSON(t, historyItem{"log": events, "result": historyItem{"verdict": "accepted"}})
	if ok, err := d.CreateTaskBrief(ctx, db.TaskBriefRow{ID: "brief", Brief: json.RawMessage(`{}`), State: state, CreatedAt: now, UpdatedAt: now}); err != nil || !ok {
		t.Fatal("create", err)
	}
	if ok, err := d.PutTaskBriefState(ctx, "brief", state, now); err != nil || !ok {
		t.Fatal("replay", err)
	}
	rows, err := d.TaskBriefsByID(ctx, []string{"brief"})
	if err != nil || len(rows) != 1 {
		t.Fatal("missing brief", err)
	}
	var hot struct {
		Log    []historyItem
		Result map[string]string
	}
	if err = json.Unmarshal(rows[0].State, &hot); err != nil || len(hot.Log) != 128 || hot.Result["verdict"] != "accepted" {
		t.Fatal("bad tail or result", err)
	}
	for _, i := range []int{1, 2} {
		dup := historyJSON(t, historyItem{"log": append(hot.Log, events[i])})
		if ok, err := d.PutTaskBriefState(ctx, "brief", dup, now); ok || !records.RoundRecorded(err) {
			t.Fatal("duplicate round accepted", err)
		}
	}
	var full []historyItem
	if err = records.BriefTimeline(ctx, d, "brief", &full); err != nil {
		t.Fatal(err)
	}
	var expected []historyItem
	if err = json.Unmarshal(historyJSON(t, events), &expected); err != nil || !reflect.DeepEqual(expected, full) {
		t.Fatal("brief history did not round trip", err)
	}
	var timeline timelinewire.Todo
	if err = records.Timeline(ctx, d, []byte(`{"id":"task","brief":{"id":"brief"}}`), &timeline); err != nil || len(timeline.Brief.Log) != len(events) || timeline.Brief.Log[0].Change != "Draft -> Final" {
		t.Fatal("timeline missing rename or rounds", err)
	}
}

func TestTodoHistoryAtomicClose(t *testing.T) {
	d, ctx := open(t), t.Context()
	row := historyLedger(t, d)
	var entries []historyItem
	for i := range 20 {
		entries = append(entries, historyItem{"verdict": "parked", "note": fmt.Sprint(i)})
	}
	row.Reviews = historyJSON(t, entries)
	if err := d.PutTodoSupervision(ctx, row); err != nil {
		t.Fatal(err)
	}
	row.Reviews = historyJSON(t, append(entries, historyItem{"verdict": "accepted"}))
	row.State = "accepted"
	closeTask := func() error {
		_, _, err := d.ReviewTodo(ctx, row.TodoID, "Complete", true, row.UpdatedAt.Add(time.Minute), &row, nil, db.TodoReviewGuard{}, nil)
		return err
	}
	for _, body := range []string{"RETURN NULL;", "RAISE EXCEPTION 'archive unavailable';", "NEW.payload = '{}'; RETURN NEW;"} {
		historySQL(t, d, `CREATE OR REPLACE FUNCTION reject_segment() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN `+body+` END $$;
    CREATE TRIGGER reject_segment BEFORE INSERT ON todo_history_segments FOR EACH ROW EXECUTE FUNCTION reject_segment()`)
		err := closeTask()
		historySQL(t, d, `DROP TRIGGER reject_segment ON todo_history_segments; DROP FUNCTION reject_segment()`)
		if err == nil {
			t.Fatal("archive failure allowed closure")
		}
		todo, err := d.GetTodo(ctx, "task")
		if err != nil || todo.DoneAt != nil {
			t.Fatal("task closed despite rollback", err)
		}
		var same bool
		if err = d.QueryRow(ctx, `SELECT reviews=$1::jsonb AND history_cursor IS NULL AND NOT EXISTS(SELECT FROM todo_history_segments) FROM todo_supervision WHERE todo_id='task'`, historyJSON(t, entries)).Scan(&same); err != nil || !same {
			t.Fatal("partial write", err)
		}
	}
	if err := closeTask(); err != nil {
		t.Fatal(err)
	}
	raw, err := todohistory.Read(ctx, d, todohistory.Reviews, "task")
	var result []historyItem
	if err != nil || json.Unmarshal(raw, &result) != nil || len(result) != 21 || result[20]["verdict"] != "accepted" {
		t.Fatal("closing review not retained", err)
	}
}

func TestTodoHistoryBriefRollbackAndConflict(t *testing.T) {
	d, ctx := open(t), t.Context()
	now := time.Now().UTC()
	var entries []historyItem
	for i := range 128 {
		entries = append(entries, historyItem{"kind": "memory", "change": fmt.Sprint(i)})
	}
	old := historyJSON(t, historyItem{"log": entries})
	if ok, err := d.CreateTaskBrief(ctx, db.TaskBriefRow{ID: "brief", Brief: json.RawMessage(`{}`), State: old, CreatedAt: now, UpdatedAt: now}); err != nil || !ok {
		t.Fatal("create", err)
	}
	next := historyJSON(t, historyItem{"log": append(entries, historyItem{"kind": "overdue"})})
	verify := func(wantSegments int) {
		t.Helper()
		if ok, err := d.PutTaskBriefState(ctx, "brief", next, now.Add(time.Second)); ok || err == nil {
			t.Fatal("accepted partial archive")
		}
		var same bool
		if err := d.QueryRow(ctx, `SELECT state=$1::jsonb AND history_cursor IS NULL AND
    (SELECT count(*) FROM todo_history_segments)=$2 FROM task_briefs WHERE id='brief'`, old, wantSegments).Scan(&same); err != nil || !same {
			t.Fatal("hot brief or archive changed", err)
		}
	}
	historySQL(t, d, `CREATE FUNCTION skip_brief() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RETURN NULL; END $$;
    CREATE TRIGGER skip_brief BEFORE UPDATE ON task_briefs FOR EACH ROW EXECUTE FUNCTION skip_brief()`)
	verify(0)
	historySQL(t, d, `DROP TRIGGER skip_brief ON task_briefs; DROP FUNCTION skip_brief();
 INSERT INTO todo_history_segments(kind,brief_id,version,seq,position,payload,digest)
 VALUES ('brief','brief',1,0,1,'{}',sha256(convert_to('{}','UTF8')))`)
	verify(1)
}

func TestTodoHistoryOverflowTerminalAndRollbackRestore(t *testing.T) {
	for _, verdict := range []string{"accepted", "cancelled"} {
		t.Run(verdict, func(t *testing.T) {
			d, ctx := open(t), t.Context()
			row := historyLedger(t, d)
			var entries []historyItem
			for i := range 26 {
				entries = append(entries, historyItem{"verdict": "parked", "at": row.UpdatedAt.Add(time.Duration(i) * time.Second), "agent_wait": historyItem{"id": fmt.Sprint(i)}, "reason": strings.Repeat("e", 16000)})
			}
			// Simulate the pre-archive writer, including a non-canonical timestamp.
			entries[0]["at"] = "2026-01-01T08:00:00.500+08:00"
			if err := d.PutTodoSupervision(ctx, row); err != nil {
				t.Fatal(err)
			}
			if err := d.Transaction(ctx, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `UPDATE todo_supervision SET reviews=$1 WHERE todo_id='task'`, historyJSON(t, entries))
				return err
			}); err != nil {
				t.Fatal(err)
			}
			entries[0]["at"] = "2026-01-01T00:00:00.5Z"
			entries = append(entries, historyItem{"verdict": verdict, "note": strings.Repeat("z", 300000)})
			row.Reviews = historyJSON(t, entries)
			row.State = verdict
			if _, ok, err := d.ReviewTodo(ctx, row.TodoID, "Finished", verdict == "accepted", row.UpdatedAt.Add(time.Minute), &row, nil, db.TodoReviewGuard{}, nil); err != nil || !ok {
				t.Fatal("closure blocked", err)
			}
			rows, err := d.ListTodoSupervision(ctx)
			if err != nil || len(rows) != 1 {
				t.Fatal("read", err)
			}
			var hot []historyItem
			if json.Unmarshal(rows[0].Reviews, &hot) != nil || len(hot) == 0 || len(hot) > 20 || len(historyJSON(t, hot)) > 256<<10 || hot[len(hot)-1]["verdict"] != verdict {
				t.Fatal("terminal tail invalid")
			}
			for range 2 {
				if err := todohistory.RestoreForRollback(ctx, d, todohistory.Reviews, row.TodoID); err != nil {
					t.Fatal("restore", err)
				}
			}
			var same bool
			if err := d.QueryRow(ctx, `SELECT reviews=$1::jsonb AND history_cursor IS NULL AND NOT EXISTS(SELECT FROM todo_history_segments) FROM todo_supervision WHERE todo_id='task'`, row.Reviews).Scan(&same); err != nil || !same {
				t.Fatal("incomplete restoration", err)
			}
		})
	}
}

func TestTodoHistoryOverflowBriefResultAndScopeSummary(t *testing.T) {
	d, ctx := open(t), t.Context()
	now := time.Now().UTC()
	var log []historyItem
	for i := range 100 {
		log = append(log, historyItem{"kind": []string{"scope", "estimate"}[i%2], "at": now.Add(time.Duration(i) * time.Minute), "change": strings.Repeat("v", 30000), "approval": historyItem{"conversation": "approval-" + fmt.Sprint(i)}})
	}
	if ok, err := d.CreateTaskBrief(ctx, db.TaskBriefRow{ID: "brief", Brief: json.RawMessage(`{}`), CreatedAt: now, UpdatedAt: now}); !ok || err != nil {
		t.Fatal("create", err)
	}
	state := historyJSON(t, historyItem{"log": log, "result": historyItem{"verdict": "accepted"}})
	if ok, err := d.PutTaskBriefState(ctx, "brief", state, now); !ok || err != nil {
		t.Fatal("result blocked", err)
	}
	rows, err := d.TaskBriefsByID(ctx, []string{"brief"})
	if err != nil || len(rows) != 1 {
		t.Fatal("brief read", err)
	}
	var hot struct {
		Log    []historyItem
		Result map[string]string
	}
	if json.Unmarshal(rows[0].State, &hot) != nil || hot.Result["verdict"] != "accepted" || len(historyJSON(t, hot.Log)) > 1<<20 {
		t.Fatal("result or tail invalid")
	}
	summary := rows[0].History
	if summary.Scopes == 0 || !slices.Contains(summary.Conversations, "approval-0") || summary.Scopes+records.ScopeChanges(hot.Log, func(e historyItem) string { return e["kind"].(string) }) != 100 {
		t.Fatal("scope budget or approval lost")
	}
	if ok, err := d.PutTaskBriefState(ctx, "brief", rows[0].State, now); !ok || err != nil {
		t.Fatal("update", err)
	}
	full, _, _, err := d.TaskBriefWindow(ctx, time.Time{})
	if err != nil || len(full) != 1 || full[0].History.Scopes != summary.Scopes {
		t.Fatal("restart lost count", err)
	}
	if err := todohistory.RestoreForRollback(ctx, d, todohistory.Brief, "brief"); err != nil {
		t.Fatal(err)
	}
	var same bool
	if err := d.QueryRow(ctx, `SELECT state=$1::jsonb AND history_cursor IS NULL AND NOT EXISTS(SELECT FROM todo_history_segments) FROM task_briefs WHERE id='brief'`, state).Scan(&same); err != nil || !same {
		t.Fatal("result or history changed", err)
	}
}

func TestTodoHistoryAutoReworkRollback(t *testing.T) {
	for _, n := range []int{3, 20, 25} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			d, ctx := open(t), t.Context()
			row := historyLedger(t, d)
			var before []historyItem
			for i := range n {
				before = append(before, historyItem{"at": row.UpdatedAt.Add(time.Duration(i) * time.Second), "verdict": "parked"})
			}
			row.State = "rework"
			row.Round = 1
			row.AutoReview = json.RawMessage(`{"id":"review-run","state":"blocking"}`)
			row.Reviews = historyJSON(t, append(before, historyItem{"at": row.UpdatedAt.Add(time.Minute), "by": "reviewer", "verdict": "rework", "round": 1}))
			if err := d.PutTodoSupervision(ctx, row); err != nil {
				t.Fatal(err)
			}
			rows, err := d.ListTodoSupervision(ctx)
			if err != nil || len(rows) != 1 {
				t.Fatal(err)
			}
			var hot []historyItem
			if err := json.Unmarshal(rows[0].Reviews, &hot); err != nil {
				t.Fatal(err)
			}
			row.Reviews = historyJSON(t, hot[:len(hot)-1])
			row.State = "pending_review"
			row.Round = 0
			row.AutoReview = json.RawMessage(`{"id":"other-run","state":"blocking"}`)
			if err := d.PutTodoSupervision(ctx, row); err == nil {
				t.Fatal("unrelated rollback accepted")
			}
			row.AutoReview = json.RawMessage(`{"id":"review-run","state":"blocking","error":"dispatch skipped"}`)
			if err := d.PutTodoSupervision(ctx, row); err != nil {
				t.Fatal("rework rollback failed", err)
			}
			if err := todohistory.RestoreForRollback(ctx, d, todohistory.Reviews, row.TodoID); err != nil {
				t.Fatal(err)
			}
			var ok bool
			if err := d.QueryRow(ctx, `SELECT reviews=$1::jsonb AND state='pending_review' AND round=0 FROM todo_supervision WHERE todo_id='task'`, historyJSON(t, before)).Scan(&ok); err != nil || !ok {
				t.Fatal("rollback changed earlier history", err)
			}
		})
	}
}

func TestTodoHistoryDetectsLegacyTruncation(t *testing.T) {
	d, ctx := open(t), t.Context()
	row := historyLedger(t, d)
	var entries []historyItem
	for i := range 21 {
		entries = append(entries, historyItem{"at": row.UpdatedAt.Add(time.Duration(i) * time.Second), "verdict": "parked"})
	}
	row.Reviews = historyJSON(t, entries)
	if err := d.PutTodoSupervision(ctx, row); err != nil {
		t.Fatal(err)
	}
	historySQL(t, d, `UPDATE todo_supervision SET reviews=(reviews - 0) || '[{"verdict":"accepted"}]'::jsonb WHERE todo_id='task'`)
	if _, err := todohistory.Read(ctx, d, todohistory.Reviews, row.TodoID); err == nil {
		t.Fatal("misaligned tail served")
	}
	if err := d.PutTodoSupervision(ctx, row); err == nil {
		t.Fatal("misaligned tail overwritten")
	}
	if err := todohistory.RestoreForRollback(ctx, d, todohistory.Reviews, row.TodoID); err == nil {
		t.Fatal("misaligned tail restored")
	}
}

func TestTodoHistoryLegacyTimeClose(t *testing.T) {
	type review struct {
		At      time.Time `json:"at"`
		Verdict string    `json:"verdict"`
		Note    string    `json:"note"`
	}
	for _, legacy := range []string{"missing", "null"} {
		t.Run(legacy, func(t *testing.T) {
			d, ctx := open(t), t.Context()
			row := historyLedger(t, d)
			var items []historyItem
			for i := range 20 {
				item := historyItem{"verdict": "parked", "note": fmt.Sprint(i)}
				if legacy == "null" {
					item["at"] = nil
				}
				items = append(items, item)
			}
			row.Reviews = historyJSON(t, items)
			if err := d.PutTodoSupervision(ctx, row); err != nil {
				t.Fatal(err)
			}
			rows, err := d.ListTodoSupervision(ctx)
			if err != nil || len(rows) != 1 {
				t.Fatal("read legacy reviews", err)
			}
			var typed []review
			if err := json.Unmarshal(rows[0].Reviews, &typed); err != nil {
				t.Fatal(err)
			}
			typed = append(typed, review{At: row.UpdatedAt, Verdict: "accepted", Note: "Complete"})
			row.State = "accepted"
			row.Reviews = historyJSON(t, typed)
			if _, closed, err := d.ReviewTodo(ctx, row.TodoID, "Complete", true, row.UpdatedAt.Add(time.Minute), &row, nil, db.TodoReviewGuard{}, nil); err != nil || !closed {
				t.Fatal("legacy close blocked", err)
			}
			full, err := todohistory.Read(ctx, d, todohistory.Reviews, row.TodoID)
			var got []review
			if err != nil || json.Unmarshal(full, &got) != nil || !slices.Equal(got, typed) {
				t.Fatal("legacy reviews changed during archival", err)
			}
		})
	}
}

func TestTodoHistoryPreviewRollbackRefused(t *testing.T) {
	d, ctx := open(t), t.Context()
	now := time.Now().UTC()
	events := []historyItem{{"kind": "scope", "change": strings.Repeat("a", 1<<20)}}
	state := historyJSON(t, historyItem{"log": events})
	if ok, err := d.CreateTaskBrief(ctx, db.TaskBriefRow{ID: "brief", Brief: json.RawMessage(`{}`), State: state, CreatedAt: now, UpdatedAt: now}); err != nil || !ok {
		t.Fatal("create preview", err)
	}
	if ok, err := d.PutTaskBriefState(ctx, "brief", json.RawMessage(`{"log":[]}`), now.Add(time.Minute)); err == nil || ok {
		t.Fatal("mirrored rollback succeeded")
	}
	full, err := todohistory.Read(ctx, d, todohistory.Brief, "brief")
	var got []historyItem
	if err != nil || json.Unmarshal(full, &got) != nil || !reflect.DeepEqual(events, got) {
		t.Fatal("failed rollback changed the original", err)
	}
	if err := todohistory.RestoreForRollback(ctx, d, todohistory.Brief, "brief"); err != nil {
		t.Fatal(err)
	}
	var same bool
	if err := d.QueryRow(ctx, `SELECT state=$1::jsonb AND history_cursor IS NULL FROM task_briefs WHERE id='brief'`, state).Scan(&same); err != nil || !same {
		t.Fatal("restoration changed the unretracted scope", err)
	}
}

func TestTodoHistoryReplayEvictedPreview(t *testing.T) {
	d, ctx := open(t), t.Context()
	row := historyLedger(t, d)
	first := historyItem{"verdict": "parked", "note": strings.Repeat("a", 300000)}
	row.Reviews = historyJSON(t, []historyItem{first})
	if err := d.PutTodoSupervision(ctx, row); err != nil {
		t.Fatal(err)
	}
	rows, err := d.ListTodoSupervision(ctx)
	if err != nil || len(rows) != 1 {
		t.Fatal(err)
	}
	var input []historyItem
	if err := json.Unmarshal(rows[0].Reviews, &input); err != nil || len(input) != 1 || input[0]["note"] != nil {
		t.Fatal("missing preview", err)
	}
	for i := range 21 {
		input = append(input, historyItem{"verdict": "timed_out", "note": fmt.Sprint(i)})
	}
	row.Reviews = historyJSON(t, input)
	for range 2 {
		if err := d.PutTodoSupervision(ctx, row); err != nil {
			t.Fatal("write or replay", err)
		}
	}
	var counts bool
	if err := d.QueryRow(ctx, `SELECT count(*)=2 AND count(*) FILTER (WHERE version=2 AND position=2)=1 FROM todo_history_segments WHERE todo_id='task'`).Scan(&counts); err != nil || !counts {
		t.Fatal("duplicate archived preview", err)
	}
	full, err := todohistory.Read(ctx, d, todohistory.Reviews, row.TodoID)
	var got []historyItem
	input[0] = first
	if err != nil || json.Unmarshal(full, &got) != nil || !reflect.DeepEqual(got, input) {
		t.Fatal("replayed history lost order or content", err)
	}
	historySQL(t, d, `DELETE FROM todo_history_segments WHERE version=2 AND todo_id='task'`)
	if err := d.PutTodoSupervision(ctx, row); err == nil {
		t.Fatal("replay accepted a missing current batch")
	}
}

func TestTodoHistoryEmptyAutoReview(t *testing.T) {
	d, ctx := open(t), t.Context()
	row := historyLedger(t, d)
	row.AutoReview = json.RawMessage{}
	if err := d.PutTodoSupervision(ctx, row); err != nil {
		t.Fatal(err)
	}
	if err := d.PutTodoSupervision(ctx, row); err != nil {
		t.Fatal("empty slice was cast to JSON", err)
	}
	row.State, row.Round = "rework", 1
	row.Reviews = json.RawMessage(`[{"verdict":"rework","by":"reviewer","round":1}]`)
	row.AutoReview = json.RawMessage(`{"state":"blocking","id":""}`)
	if err := d.PutTodoSupervision(ctx, row); err != nil {
		t.Fatal(err)
	}
	row.State, row.Round, row.Reviews = "pending_review", 0, json.RawMessage(`[]`)
	if err := d.PutTodoSupervision(ctx, row); err == nil {
		t.Fatal("empty run ids authorized a rollback")
	}
}

func TestReworkRetryLoadsOversizedChecksFromArchive(t *testing.T) {
	d, ctx := open(t), t.Context()
	row := historyLedger(t, d)
	row.State, row.Round = "rework", 1
	at := row.UpdatedAt
	checks := []string{strings.Repeat("x", 270000), "last check"}
	row.Reviews = historyJSON(t, []historyItem{{"at": at, "verdict": "rework", "round": 1, "quality_defect": true, "rework_kind": "substantive_new", "rework_delivery": historyItem{"state": "not_sent", "attempt": "initial"}, "note": "Repair totals", "checks": checks}})
	if err := d.PutTodoSupervision(ctx, row); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"initial", "retry"} {
		rows, err := d.ListTodoSupervision(ctx)
		if err != nil || len(rows) != 1 {
			t.Fatal(err)
		}
		var hot []historyItem
		if json.Unmarshal(rows[0].Reviews, &hot) != nil || len(hot) != 1 || hot[0]["note"] != nil || hot[0]["checks"] != nil || hot[0]["quality_defect"] != true {
			t.Fatal("invalid preview")
		}
		receipt, ok := hot[0]["rework_delivery"].(map[string]any)
		if !ok || receipt["attempt"] != key {
			t.Fatal(receipt)
		}
		note, got, err := records.ReworkInstructions[string](ctx, d, row.TodoID, at, 1, "", nil)
		if err != nil || note != "Repair totals" || !slices.Equal(got, checks) {
			t.Fatal("missing archived instructions", err)
		}
		if key == "initial" {
			receipt["attempt"] = "retry"
			row.Reviews = historyJSON(t, hot)
			row.UpdatedAt = at.Add(time.Second)
			if err := d.PutTodoSupervision(ctx, row); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, _, err := records.ReworkInstructions[string](ctx, d, row.TodoID, at, 2, "", nil); err == nil {
		t.Fatal("used the wrong review")
	}
}
