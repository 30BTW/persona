package db

import (
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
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
