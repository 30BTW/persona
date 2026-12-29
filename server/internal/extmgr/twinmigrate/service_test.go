package twinmigrate

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

const (
	twinSource = "source"
	twinTarget = "target"
	twinOther  = "other"
)

var errTestMachine = errors.New("fixture invalid machine")

type fakeTwin struct {
	state       Current
	concurrency int
	writes      int
	writeErr    error
}

func newFakeTwin() *fakeTwin {
	return &fakeTwin{
		state:       NewCurrent(twinSource, twinSource, false, true),
		concurrency: 2,
	}
}

func (f *fakeTwin) service() *Service {
	return New(
		func(context.Context) (Current, error) { return f.state, nil },
		func(ctx context.Context, target string, check Check) (Current, error) {
			// The real root setter performs this validation before invoking check.
			if target == "missing" {
				return Current{}, errTestMachine
			}
			decision, err := check(f.state)
			if err != nil || decision.Skip() {
				return f.state, err
			}
			if f.writeErr != nil {
				return Current{}, f.writeErr
			}
			f.writes++
			if decision.Clear() {
				f.state.machine = f.state.configuredMachine
				f.state.overridden = false
			} else {
				f.state.machine = target
				f.state.overridden = true
			}
			return f.state, nil
		},
		func() string { return "Inbox AI twin" },
	)
}

func TestMigrationInboxTwinInspect(t *testing.T) {
	f := newFakeTwin()
	s := f.service()
	item, err := s.MigrationInspect(t.Context(), twinSource)
	if err != nil {
		t.Fatal(err)
	}
	if item.ID != "inbox_twin" || item.Kind != assistantwire.AssistantMigrationInboxTwin ||
		item.Status != assistantwire.AssistantMigrationReady || !item.Selected || item.Path != machineKey {
		t.Fatalf("unexpected ready item: %+v", item)
	}

	f.state.machine = twinOther
	item, err = s.MigrationInspect(t.Context(), twinSource)
	if err != nil {
		t.Fatal(err)
	}
	if item.Status != assistantwire.AssistantMigrationSkipped || item.Selected || item.ReasonCode != "inbox_twin_not_on_source" {
		t.Fatalf("unexpected off-source item: %+v", item)
	}

	item, err = s.MigrationInspect(t.Context(), "")
	if err != nil {
		t.Fatal(err)
	}
	if item.Status != assistantwire.AssistantMigrationBlocked || item.ReasonCode != "source_machine_unknown" {
		t.Fatalf("unexpected unknown-source item: %+v", item)
	}

	f.state.machine = twinSource
	f.state.writable = false
	item, err = s.MigrationInspect(t.Context(), twinSource)
	if err != nil {
		t.Fatal(err)
	}
	if item.Status != assistantwire.AssistantMigrationBlocked || item.ReasonCode != "inbox_twin_read_only" {
		t.Fatalf("unexpected read-only item: %+v", item)
	}
}

func TestMigrationInboxTwinRebindValidationAndIdempotence(t *testing.T) {
	ctx := t.Context()
	f := newFakeTwin()
	s := f.service()
	before, err := s.MigrationCapture(ctx)
	if err != nil {
		t.Fatal(err)
	}
	decodedBefore, err := decodeSnapshot(before)
	if err != nil {
		t.Fatal(err)
	}
	if decodedBefore.Machine != twinSource || decodedBefore.MachineOverridden == nil || *decodedBefore.MachineOverridden {
		t.Fatalf("capture did not preserve config provenance: %+v", decodedBefore)
	}

	if _, err := s.MigrationRebind(ctx, "missing", before); !errors.Is(err, errTestMachine) {
		t.Fatalf("unknown target error = %v, want %v", err, errTestMachine)
	}
	if _, err := s.MigrationRebind(ctx, twinTarget, json.RawMessage(`{}`)); err == nil {
		t.Fatal("accepted a snapshot without a machine")
	}
	if f.state.machine != twinSource || f.writes != 0 {
		t.Fatalf("invalid rebind changed state %+v after %d writes", f.state, f.writes)
	}

	after, err := s.MigrationRebind(ctx, twinTarget, before)
	if err != nil {
		t.Fatal(err)
	}
	if f.state.machine != twinTarget || !f.state.overridden || f.concurrency != 2 || f.writes != 1 {
		t.Fatalf("rebind changed more than the machine: %+v, writes %d", f.state, f.writes)
	}
	afterRetry, err := s.MigrationRebind(ctx, twinTarget, before)
	if err != nil {
		t.Fatalf("idempotent retry: %v", err)
	}
	if string(afterRetry) != string(after) {
		t.Fatalf("retry snapshot = %s, want %s", afterRetry, after)
	}
	if f.writes != 1 {
		t.Fatalf("idempotent retry wrote again: %d writes", f.writes)
	}
}

func TestMigrationInboxTwinRebindConflictPreservesWriteError(t *testing.T) {
	ctx := t.Context()
	f := newFakeTwin()
	s := f.service()
	before, err := s.MigrationCapture(ctx)
	if err != nil {
		t.Fatal(err)
	}
	f.state.machine = twinOther
	f.state.overridden = true
	if _, err := s.MigrationRebind(ctx, twinTarget, before); !errors.Is(err, ErrInboxTwinMigrationConflict) {
		t.Fatalf("concurrent change error = %v, want migration conflict", err)
	}
	if f.state.machine != twinOther || f.writes != 0 {
		t.Fatalf("conflict overwrote machine %q after %d writes", f.state.machine, f.writes)
	}

	writeErr := errors.New("fixture uncertain write")
	f.state.machine = twinSource
	f.state.overridden = false
	f.writeErr = writeErr
	if _, err := s.MigrationRebind(ctx, twinTarget, before); !errors.Is(err, writeErr) ||
		errors.Is(err, ErrInboxTwinMigrationConflict) {
		t.Fatalf("write error = %v, want original %v", err, writeErr)
	}
}

func TestMigrationInboxTwinRestoreConflictAndIdempotence(t *testing.T) {
	ctx := t.Context()
	f := newFakeTwin()
	s := f.service()
	before, err := s.MigrationCapture(ctx)
	if err != nil {
		t.Fatal(err)
	}
	after, err := s.MigrationRebind(ctx, twinTarget, before)
	if err != nil {
		t.Fatal(err)
	}

	f.state.machine = twinOther
	if err := s.MigrationRestore(ctx, before, after); !errors.Is(err, ErrInboxTwinMigrationConflict) {
		t.Fatalf("restore conflict error = %v, want migration conflict", err)
	}
	if f.state.machine != twinOther {
		t.Fatalf("restore conflict overwrote machine with %q", f.state.machine)
	}

	f.state.machine = twinTarget
	if err := s.MigrationRestore(ctx, before, after); err != nil {
		t.Fatalf("restore after returning to the after-binding: %v", err)
	}
	if f.state.machine != twinSource || f.state.overridden || f.concurrency != 2 {
		t.Fatalf("restore did not preserve machine provenance and unrelated settings: %+v", f.state)
	}
	restored, err := s.MigrationCapture(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if string(restored) != string(before) {
		t.Fatalf("restored snapshot = %s, want original %s", restored, before)
	}
	writes := f.writes
	if err := s.MigrationRestore(ctx, before, after); err != nil {
		t.Fatalf("idempotent restore: %v", err)
	}
	if f.state.machine != twinSource || f.writes != writes {
		t.Fatalf("idempotent restore changed machine to %q after %d writes", f.state.machine, f.writes)
	}
}
