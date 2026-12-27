package db

import (
	"context"
	"encoding/json"
	"testing"
	"time"
)

// TestConvergeClientOpFencedReadSidePredicate pins the read-side convergence contract: a stale pending snapshot
// must not seal a row a slot switch just recovered, and an unknown snapshot must name the exact recovered_at. The
// executor-only FinishClientOpFenced keeps its permissive recovered-unknown branch for real executors.
func TestConvergeClientOpFencedReadSidePredicate(t *testing.T) {
	d, ctx := open(t), context.Background()
	timeoutResult := json.RawMessage(`{"status":504,"body":"e30="}`)

	begin := func(id string) *ClientOp {
		t.Helper()
		op, claimed, err := d.BeginClientOp(ctx, ClientOp{
			ID: id, Kind: "message", Target: json.RawMessage(`{}`), Digest: "d",
		})
		if err != nil || !claimed {
			t.Fatalf("begin %s: claimed=%v err=%v", id, claimed, err)
		}
		return op
	}
	load := func(id string) *ClientOp {
		t.Helper()
		op, err := d.ClientOp(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if op == nil {
			t.Fatalf("%s missing", id)
		}
		return op
	}

	const (
		pendingStale = "00000000-0000-4000-8000-0000000000b1"
		executor     = "00000000-0000-4000-8000-0000000000b2"
		recovered    = "00000000-0000-4000-8000-0000000000b3"
		freshPending = "00000000-0000-4000-8000-0000000000b4"
	)
	stalePending := begin(pendingStale)
	executorOp := begin(executor)
	recoveredOp := begin(recovered)

	// A new hub slot recovers every pending receipt.
	if err := d.RecoverClientOps(ctx); err != nil {
		t.Fatal(err)
	}

	// P2: the read side still holds the old pending snapshot. It must not match the recovered-unknown row.
	applied, err := d.ConvergeClientOpFenced(ctx, pendingStale, "unknown", timeoutResult,
		"pending", stalePending.UpdatedAt, nil)
	if err != nil {
		t.Fatal(err)
	}
	if applied {
		t.Fatal("pending snapshot sealed a newly recovered row")
	}
	if op := load(pendingStale); op.State != "unknown" || op.RecoveredAt == nil || len(op.Result) != 0 {
		t.Fatalf("recovered row changed by a stale pending convergence: %+v", op)
	}

	// The exact recovered marker from the read snapshot does converge it.
	marker := load(pendingStale).RecoveredAt
	applied, err = d.ConvergeClientOpFenced(ctx, pendingStale, "unknown", timeoutResult,
		"unknown", time.Time{}, marker)
	if err != nil {
		t.Fatal(err)
	}
	if !applied {
		t.Fatal("exact recovered marker did not converge")
	}
	if op := load(pendingStale); op.State != "unknown" || len(op.Result) == 0 || op.RecoveredAt != nil {
		t.Fatalf("converged row not sealed: %+v", op)
	}

	// A wrong recovered marker misses and leaves the recovery intact.
	wrong := recoveredOp.RecoveredAt
	if wrong == nil {
		wrong = load(recovered).RecoveredAt
	}
	future := wrong.Add(time.Hour)
	applied, err = d.ConvergeClientOpFenced(ctx, recovered, "unknown", timeoutResult,
		"unknown", time.Time{}, &future)
	if err != nil {
		t.Fatal(err)
	}
	if applied {
		t.Fatal("a non-matching recovered marker converged the row")
	}
	if op := load(recovered); op.RecoveredAt == nil || !op.RecoveredAt.Equal(*wrong) || len(op.Result) != 0 {
		t.Fatalf("recovery marker overwritten by a wrong token: %+v", op)
	}

	// The executor fence keeps its state-only recovery branch and may seal with the old pending token.
	applied, err = d.FinishClientOpFenced(ctx, executor, "unknown", timeoutResult, executorOp.UpdatedAt)
	if err != nil {
		t.Fatal(err)
	}
	if !applied {
		t.Fatal("executor FinishClientOpFenced lost its recovered-unknown branch")
	}
	if op := load(executor); len(op.Result) == 0 || op.RecoveredAt != nil {
		t.Fatalf("executor fence did not finish the recovered row: %+v", op)
	}

	// A fresh pending row only converges on its own updated_at token.
	fresh := begin(freshPending)
	applied, err = d.ConvergeClientOpFenced(ctx, freshPending, "unknown", timeoutResult,
		"pending", fresh.UpdatedAt.Add(time.Hour), nil)
	if err != nil {
		t.Fatal(err)
	}
	if applied {
		t.Fatal("pending convergence matched a stale updated_at token")
	}
	if op := load(freshPending); op.State != "pending" || len(op.Result) != 0 {
		t.Fatalf("fresh pending row changed on a token mismatch: %+v", op)
	}
}
