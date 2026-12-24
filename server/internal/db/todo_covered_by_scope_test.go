package db

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"
)

// seedCoveredByPair creates an open source task and an open covering target with a current done_when criterion and
// one active agent. It returns the precheck scope fingerprint the assistant would bind to the review guard.
func seedCoveredByPair(t *testing.T, d *DB, now time.Time) (sourceID, targetID, fingerprint string) {
	t.Helper()
	ctx := context.Background()
	sourceID, targetID = "cov-src", "cov-tgt"
	if err := d.CreateTodo(ctx, TodoRow{ID: sourceID, Title: "Acceptance task", Origin: "conv1", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if err := d.CreateTodo(ctx, TodoRow{ID: targetID, Title: "Run production smoke tests", Notes: "Carry the release validation.", Origin: "conv1", CreatedAt: now, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	doneWhen := []string{"Run production smoke tests"}
	if err := d.PutTodoSupervision(ctx, TodoSupervisionRow{
		TodoID: targetID, Supervisor: "conv1", State: "pending_review", DoneWhen: doneWhen, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := d.LinkTodoAgentWithSource(ctx, targetID, "box", "worker-b", "Worker B", "/code/app", "codex", "", "manual", "", now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	return sourceID, targetID, CoveredByScopeFingerprint("Run production smoke tests", "Carry the release validation.", doneWhen)
}

func reviewWithCoveredByGuard(t *testing.T, d *DB, sourceID, targetID, fingerprint string) (*TodoRow, bool, error) {
	t.Helper()
	now := time.Now().UTC().Truncate(time.Microsecond)
	guard := TodoReviewGuard{
		CoveredBy:      targetID,
		CoveredByScope: &CoveredByScopeGuard{Fingerprint: fingerprint, RequireActiveAgent: true},
	}
	return d.ReviewTodo(t.Context(), sourceID, "accepted with cover", true, now, nil, nil, guard, nil)
}

func TestReviewTodoCoveredByScopeDriftRollsBack(t *testing.T) {
	d, ctx := open(t), t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	sourceID, targetID, fp := seedCoveredByPair(t, d, now)

	// The precheck snapshot is stale: after the precheck the target's scope is rewritten to unrelated work.
	if _, err := d.pool.Exec(ctx, `UPDATE todos SET title = $2, notes = $3, updated_at = $4 WHERE id = $1`,
		targetID, "Delete unrelated backups", "Cancellation cleanup.", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	row, closed, err := reviewWithCoveredByGuard(t, d, sourceID, targetID, fp)
	if !errors.Is(err, ErrTodoCoveredByChanged) {
		t.Fatalf("scope drift must roll back with ErrTodoCoveredByChanged, got err=%v row=%+v closed=%v", err, row, closed)
	}
	if row != nil || closed {
		t.Fatalf("drifted review must not close the source: row=%+v closed=%v", row, closed)
	}
	stored, err := d.GetTodo(ctx, sourceID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.DoneAt != nil {
		t.Fatal("source task closed despite scope drift")
	}
	if stored.CoveredBy != "" {
		t.Fatalf("covered_by edge committed despite drift: %q", stored.CoveredBy)
	}
}

func TestReviewTodoCoveredByAgentReleaseRollsBack(t *testing.T) {
	d, ctx := open(t), t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	sourceID, targetID, fp := seedCoveredByPair(t, d, now)

	// After precheck the target's last active agent is released.
	if err := d.ReleaseTodoAgent(ctx, targetID, "box", "worker-b", now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	row, closed, err := reviewWithCoveredByGuard(t, d, sourceID, targetID, fp)
	if !errors.Is(err, ErrTodoCoveredByChanged) {
		t.Fatalf("agent release must roll back with ErrTodoCoveredByChanged, got err=%v row=%+v closed=%v", err, row, closed)
	}
	if row != nil || closed {
		t.Fatalf("agent-released review must not close the source: row=%+v closed=%v", row, closed)
	}
	stored, err := d.GetTodo(ctx, sourceID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.DoneAt != nil || stored.CoveredBy != "" {
		t.Fatalf("closure/edge escaped rollback after agent release: done=%v covered_by=%q", stored.DoneAt, stored.CoveredBy)
	}
}

func TestReviewTodoCoveredByUnchangedScopeCommits(t *testing.T) {
	d, ctx := open(t), t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	sourceID, targetID, fp := seedCoveredByPair(t, d, now)

	row, closed, err := reviewWithCoveredByGuard(t, d, sourceID, targetID, fp)
	if err != nil || !closed || row == nil || row.DoneAt == nil {
		t.Fatalf("unchanged scope with active agent must commit: row=%+v closed=%v err=%v", row, closed, err)
	}
	stored, err := d.GetTodo(ctx, sourceID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.CoveredBy != targetID {
		t.Fatalf("covered_by edge not written: %q", stored.CoveredBy)
	}
	target, err := d.GetTodo(ctx, targetID)
	if err != nil {
		t.Fatal(err)
	}
	if target.DoneAt != nil {
		t.Fatal("covering target must remain open")
	}
}

func TestSetTodoCoveredByGuardedDriftRollsBack(t *testing.T) {
	d, ctx := open(t), t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	sourceID, targetID, fp := seedCoveredByPair(t, d, now)
	if _, err := d.pool.Exec(ctx, `UPDATE todos SET title = $2 WHERE id = $1`, targetID, "Completely different work"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.SetTodoCoveredByGuarded(ctx, sourceID, targetID, now.Add(time.Second), fp, true); !errors.Is(err, ErrTodoCoveredByChanged) {
		t.Fatalf("guarded edge write must reject drift, got %v", err)
	}
	stored, err := d.GetTodo(ctx, sourceID)
	if err != nil {
		t.Fatal(err)
	}
	if stored.CoveredBy != "" {
		t.Fatalf("edge written after drift: %q", stored.CoveredBy)
	}
	// Restore the original scope; a matching fingerprint then writes the edge.
	if _, err := d.pool.Exec(ctx, `UPDATE todos SET title = $2 WHERE id = $1`, targetID, "Run production smoke tests"); err != nil {
		t.Fatal(err)
	}
	if _, err := d.SetTodoCoveredByGuarded(ctx, sourceID, targetID, now.Add(2*time.Second), fp, true); err != nil {
		t.Fatalf("matching fingerprint must write edge: %v", err)
	}
}

// TestPutTodoSupervisionCoveredByAtomicRollback verifies the parked/non-closing ledger and the covered_by edge
// commit in one transaction: target scope drift or agent release rolls the ledger AND edge back together.
func TestPutTodoSupervisionCoveredByAtomicRollback(t *testing.T) {
	d, ctx := open(t), t.Context()
	now := time.Now().UTC().Truncate(time.Microsecond)
	sourceID, targetID, fp := seedCoveredByPair(t, d, now)

	row := TodoSupervisionRow{
		TodoID: sourceID, Supervisor: "conv1", State: "parked",
		Reviews: json.RawMessage(`[{"verdict":"parked"}]`), UpdatedAt: now,
	}
	row.StateGuard = TodoSupervisionGuard{CoveredByTarget: targetID, CoveredByScope: &CoveredByScopeGuard{Fingerprint: fp, RequireActiveAgent: true}}
	if err := d.PutTodoSupervision(ctx, row); err != nil {
		t.Fatalf("matching scope should commit ledger+edge: %v", err)
	}
	if got, _ := d.GetTodo(ctx, sourceID); got.CoveredBy != targetID {
		t.Fatalf("edge missing after atomic commit: %q", got.CoveredBy)
	}
	rows, err := d.ListTodoSupervision(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var sup TodoSupervisionRow
	for _, r := range rows {
		if r.TodoID == sourceID {
			sup = r
		}
	}
	if sup.State != "parked" {
		t.Fatalf("parked ledger missing: state=%q", sup.State)
	}

	// Drift the target scope after the fingerprint was issued; a second ledger write with the stale guard must
	// roll back so neither the new ledger state nor a covered_by edge is visible.
	if _, err := d.pool.Exec(ctx, `UPDATE todos SET title=$2 WHERE id=$1`, targetID, "Unrelated docs"); err != nil {
		t.Fatal(err)
	}
	row2 := TodoSupervisionRow{
		TodoID: sourceID, Supervisor: "conv1", State: "parked",
		Reviews: json.RawMessage(`[{"verdict":"parked","note":"second"}]`), UpdatedAt: now.Add(time.Minute),
	}
	row2.StateGuard = TodoSupervisionGuard{CoveredByTarget: targetID, CoveredByScope: &CoveredByScopeGuard{Fingerprint: fp, RequireActiveAgent: true}}
	if err := d.PutTodoSupervision(ctx, row2); !errors.Is(err, ErrTodoCoveredByChanged) {
		t.Fatalf("drifted scope must roll back with ErrTodoCoveredByChanged, got %v", err)
	}
	rows2, _ := d.ListTodoSupervision(ctx)
	var sup2 TodoSupervisionRow
	for _, r := range rows2 {
		if r.TodoID == sourceID {
			sup2 = r
		}
	}
	if strings.Contains(string(sup2.Reviews), "second") {
		t.Fatalf("ledger changed despite rollback: %s", sup2.Reviews)
	}

	// Restore scope, then release the last active agent: must roll back too.
	if _, err := d.pool.Exec(ctx, `UPDATE todos SET title=$2 WHERE id=$1`, targetID, "Run production smoke tests"); err != nil {
		t.Fatal(err)
	}
	if err := d.ReleaseTodoAgent(ctx, targetID, "box", "worker-b", now.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	row3 := TodoSupervisionRow{
		TodoID: sourceID, Supervisor: "conv1", State: "parked",
		Reviews: json.RawMessage(`[{"verdict":"parked","note":"third"}]`), UpdatedAt: now.Add(2 * time.Minute),
	}
	row3.StateGuard = TodoSupervisionGuard{CoveredByTarget: targetID, CoveredByScope: &CoveredByScopeGuard{Fingerprint: fp, RequireActiveAgent: true}}
	if err := d.PutTodoSupervision(ctx, row3); !errors.Is(err, ErrTodoCoveredByChanged) {
		t.Fatalf("agent release must roll back with ErrTodoCoveredByChanged, got %v", err)
	}
}
