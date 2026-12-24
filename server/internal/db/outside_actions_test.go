package db

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

func TestOutsideActionAtomicConsumption(t *testing.T) {
	database := open(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	target := TodoRow{ID: "todo_sample", Title: "Example", CreatedAt: at, UpdatedAt: at}
	if err := database.CreateTodo(ctx, target); err != nil {
		t.Fatal(err)
	}
	receipt := assistantwire.ActionReceipt{Status: "pending", ExpectedVersion: at.UnixMicro(), CreatedAt: at}
	write := OutsideActionWrite{ID: "decision", Caller: "sample", Key: "key", Create: true, Receipt: &receipt}
	if _, err := database.SaveOutsideAction(ctx, write, struct{}{}, &receipt); err != nil {
		t.Fatal(err)
	}
	write.Create, write.Target, write.Priority = false, target.ID, PriorityLow
	receipt.FinishedAt = time.Now()
	if _, err := database.SaveOutsideAction(ctx, write, make(chan int), &receipt); err == nil {
		t.Fatal("failed encoding must roll back")
	}
	current, err := database.GetTodo(ctx, target.ID)
	if err != nil || current.Priority != "" {
		t.Fatal(current, err)
	}
	results := make(chan error, 8)
	for range cap(results) {
		go func(request OutsideActionWrite, copyReceipt assistantwire.ActionReceipt) {
			request.Receipt = &copyReceipt
			_, err := database.SaveOutsideAction(ctx, request, struct{}{}, &copyReceipt)
			results <- err
		}(write, receipt)
	}
	won := 0
	for range cap(results) {
		if err := <-results; err == nil {
			won++
		} else if !errors.Is(err, ErrActionConsumed) {
			t.Fatal(err)
		}
	}
	current, err = database.GetTodo(ctx, target.ID)
	if err != nil || won != 1 || current.Priority != PriorityLow {
		t.Fatal(won, current, err)
	}
}

func TestRestoreOutsideActionUnconsumesClaim(t *testing.T) {
	database := open(t)
	ctx := t.Context()
	at := time.Now().UTC().Truncate(time.Microsecond)
	pending := assistantwire.ActionReceipt{Status: "pending", ExpectedVersion: at.UnixMicro(), CreatedAt: at}
	write := OutsideActionWrite{ID: "decision-rb", Caller: "sample", Key: "key-rb", Create: true, Receipt: &pending}
	if _, err := database.SaveOutsideAction(ctx, write, map[string]any{"state": "pending"}, &pending); err != nil {
		t.Fatalf("create claim: %v", err)
	}

	// Stage revocation (consumes claim).
	revoked := pending
	revoked.Status = "revoked"
	revoked.FinishedAt = at.Add(time.Second)
	write.Create, write.Receipt = false, &revoked
	if _, err := database.SaveOutsideAction(ctx, write, map[string]any{"state": "withdrawn"}, &revoked); err != nil {
		t.Fatalf("consume claim: %v", err)
	}
	// Consumed claim cannot be consumed again while consumed=true.
	if _, err := database.SaveOutsideAction(ctx, write, map[string]any{"state": "again"}, &revoked); !errors.Is(err, ErrActionConsumed) {
		t.Fatalf("second consume while consumed: got %v, want ErrActionConsumed", err)
	}

	// Roll back the uncommitted consumption and restore pending settings.
	if err := database.RestoreOutsideAction(ctx, OutsideActionWrite{ID: write.ID, Caller: write.Caller, Key: write.Key}, map[string]any{"state": "pending"}, &pending); err != nil {
		t.Fatalf("RestoreOutsideAction: %v", err)
	}
	// Restoring an already unconsumed claim fails closed with ErrActionConsumed.
	if err := database.RestoreOutsideAction(ctx, OutsideActionWrite{ID: write.ID, Caller: write.Caller, Key: write.Key}, map[string]any{"state": "pending"}, &pending); !errors.Is(err, ErrActionConsumed) {
		t.Fatalf("second restore: got %v, want ErrActionConsumed", err)
	}

	// Now a subsequent finalization (e.g. approval/revocation after retry) succeeds.
	if _, err := database.SaveOutsideAction(ctx, write, map[string]any{"state": "withdrawn-retry"}, &revoked); err != nil {
		t.Fatalf("consume claim after restore: %v", err)
	}
}

func TestOutsideActionClaimLifecycleProperty(t *testing.T) {
	database := open(t)
	ctx := t.Context()
	seq := 0

	rapid.Check(t, func(rt *rapid.T) {
		seq++
		decisionID := fmt.Sprintf("prop-decision-%d", seq)
		caller := "prop-caller"
		key := fmt.Sprintf("prop-key-%d", seq)
		targetID := fmt.Sprintf("prop-todo-%d", seq)
		baseAt := time.Now().UTC().Truncate(time.Microsecond)
		if err := database.CreateTodo(ctx, TodoRow{
			ID: targetID, Title: "Property target", CreatedAt: baseAt, UpdatedAt: baseAt,
		}); err != nil {
			rt.Fatalf("CreateTodo: %v", err)
		}

		// Model state: 0=absent, 1=pending (consumed=false), 2=consumed (consumed=true).
		const (
			stateAbsent   = 0
			statePending  = 1
			stateConsumed = 2
		)
		state := stateAbsent
		targetPriority := ""
		targetVersion := baseAt.UnixMicro()

		steps := rapid.IntRange(1, 14).Draw(rt, "steps")
		for step := range steps {
			op := rapid.IntRange(0, 5).Draw(rt, fmt.Sprintf("op-%d", step))
			at := baseAt.Add(time.Duration(step+1) * time.Millisecond)

			switch op {
			case 0: // Create claim
				receipt := assistantwire.ActionReceipt{Status: "pending", ExpectedVersion: targetVersion, CreatedAt: at}
				_, err := database.SaveOutsideAction(ctx, OutsideActionWrite{
					ID: decisionID, Caller: caller, Key: key, Create: true, Receipt: &receipt,
				}, map[string]any{"step": step}, &receipt)
				if state == stateAbsent {
					if err != nil {
						rt.Fatalf("step %d create on absent failed: %v", step, err)
					}
					state = statePending
				} else if !errors.Is(err, ErrActionConsumed) {
					rt.Fatalf("step %d duplicate create (state=%d): got %v, want ErrActionConsumed", step, state, err)
				}

			case 1: // Finalize without target mutation (revoke/decline)
				status := rapid.SampledFrom([]assistantwire.ActionStatus{"revoked", "declined"}).Draw(rt, fmt.Sprintf("status-%d", step))
				receipt := assistantwire.ActionReceipt{Status: status, ExpectedVersion: targetVersion, CreatedAt: baseAt, FinishedAt: at}
				_, err := database.SaveOutsideAction(ctx, OutsideActionWrite{
					ID: decisionID, Caller: caller, Key: key, Create: false, Receipt: &receipt,
				}, map[string]any{"step": step}, &receipt)
				if state == statePending {
					if err != nil {
						rt.Fatalf("step %d finalize on pending failed: %v", step, err)
					}
					state = stateConsumed
				} else if !errors.Is(err, ErrActionConsumed) {
					rt.Fatalf("step %d finalize (state=%d): got %v, want ErrActionConsumed", step, state, err)
				}

			case 2: // Finalize with target priority update (matching or stale expected_version)
				prio := rapid.SampledFrom([]string{PriorityHigh, PriorityLow, "normal"}).Draw(rt, fmt.Sprintf("prio-%d", step))
				matchVersion := rapid.Bool().Draw(rt, fmt.Sprintf("matchVersion-%d", step))
				expected := targetVersion
				if !matchVersion {
					expected = targetVersion - 1
				}
				receipt := assistantwire.ActionReceipt{Status: "pending", ExpectedVersion: expected, CreatedAt: baseAt, FinishedAt: at}
				row, err := database.SaveOutsideAction(ctx, OutsideActionWrite{
					ID: decisionID, Caller: caller, Key: key, Create: false, Target: targetID, Priority: prio, Receipt: &receipt,
				}, map[string]any{"step": step}, &receipt)
				if state == statePending {
					if err != nil {
						rt.Fatalf("step %d apply-priority on pending failed: %v", step, err)
					}
					state = stateConsumed
					if matchVersion {
						if receipt.Status != "executed" || row == nil {
							rt.Fatalf("step %d matching version expected executed/row, got status=%q row=%v", step, receipt.Status, row)
						}
						if prio == "normal" {
							targetPriority = ""
						} else {
							targetPriority = prio
						}
						targetVersion = row.UpdatedAt.UnixMicro()
					} else if receipt.Status != "version_conflict" || row != nil {
						rt.Fatalf("step %d stale version expected version_conflict/nil, got status=%q row=%v", step, receipt.Status, row)
					}
				} else if !errors.Is(err, ErrActionConsumed) {
					rt.Fatalf("step %d apply-priority (state=%d): got %v, want ErrActionConsumed", step, state, err)
				}

			case 3: // Restore claim with matching credentials
				err := database.RestoreOutsideAction(ctx, OutsideActionWrite{
					ID: decisionID, Caller: caller, Key: key,
				}, map[string]any{"step": step, "restored": true}, map[string]any{"restored": true})
				if state == stateConsumed {
					if err != nil {
						rt.Fatalf("step %d restore on consumed failed: %v", step, err)
					}
					state = statePending
				} else if !errors.Is(err, ErrActionConsumed) {
					rt.Fatalf("step %d restore (state=%d): got %v, want ErrActionConsumed", step, state, err)
				}

			case 4: // Restore with mismatched caller or key must always fail closed
				badCaller := caller
				badKey := key
				if rapid.Bool().Draw(rt, fmt.Sprintf("badCaller-%d", step)) {
					badCaller = "other-caller"
				} else {
					badKey = "other-key"
				}
				err := database.RestoreOutsideAction(ctx, OutsideActionWrite{
					ID: decisionID, Caller: badCaller, Key: badKey,
				}, map[string]any{"step": step}, map[string]any{})
				if !errors.Is(err, ErrActionConsumed) {
					rt.Fatalf("step %d mismatched restore: got %v, want ErrActionConsumed", step, err)
				}

			case 5: // Encoding failure rolls back the SQL transaction cleanly without mutating claim or todo
				receipt := assistantwire.ActionReceipt{Status: "revoked", ExpectedVersion: targetVersion, CreatedAt: baseAt, FinishedAt: at}
				_, err := database.SaveOutsideAction(ctx, OutsideActionWrite{
					ID: decisionID, Caller: caller, Key: key, Create: state == stateAbsent, Receipt: &receipt,
				}, make(chan int), &receipt)
				if err == nil {
					rt.Fatalf("step %d invalid encoding unexpectedly succeeded", step)
				}
			}

			// Verify Postgres assistant_action_claims row matches the model exactly after every step.
			var consumed bool
			err := database.QueryRow(ctx, `SELECT consumed FROM assistant_action_claims WHERE decision_id=$1 AND caller=$2 AND key_digest=$3`,
				decisionID, caller, key).Scan(&consumed)
			switch state {
			case stateAbsent:
				if !errors.Is(err, pgx.ErrNoRows) {
					rt.Fatalf("step %d expected absent claim, got err=%v consumed=%v", step, err, consumed)
				}
			case statePending:
				if err != nil || consumed {
					rt.Fatalf("step %d expected pending claim (consumed=false), got err=%v consumed=%v", step, err, consumed)
				}
			case stateConsumed:
				if err != nil || !consumed {
					rt.Fatalf("step %d expected consumed claim (consumed=true), got err=%v consumed=%v", step, err, consumed)
				}
			}

			// Verify target todo priority matches the model after every step.
			gotTodo, err := database.GetTodo(ctx, targetID)
			if err != nil {
				rt.Fatalf("step %d GetTodo: %v", step, err)
			}
			if gotTodo.Priority != targetPriority {
				rt.Fatalf("step %d todo priority = %q, want %q", step, gotTodo.Priority, targetPriority)
			}
		}
	})
}
