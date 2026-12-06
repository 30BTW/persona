package logicalrow

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestApplyIdentityAndSeenFallback(t *testing.T) {
	persisted := time.Date(2026, 12, 4, 18, 30, 0, 0, time.UTC)
	liveTime := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)

	t.Run("offline placeholder inherits persisted UpdatedAt and canonical execution machine", func(t *testing.T) {
		var row proto.Session
		conv := &db.LogicalConversation{
			MachineID: "origin-mac",
			SessionID: "chat-persisted",
			Epoch:     2,
			Revision:  77,
			UpdatedAt: persisted,
		}
		ApplyIdentity(&row, false, conv, "target-alias", "target-box", false)
		if !row.LogicalPlaceholder || row.Status != proto.StatusOffline || !row.Assistant {
			t.Fatalf("unexpected placeholder flags: %+v", row)
		}
		if row.MachineID != "origin-mac" || row.SessionID != "chat-persisted" {
			t.Fatalf("logical identity = %s/%s, want origin-mac/chat-persisted", row.MachineID, row.SessionID)
		}
		if !row.UpdatedAt.Equal(persisted) {
			t.Fatalf("UpdatedAt = %v, want %v", row.UpdatedAt, persisted)
		}
		if row.ExecutionMachineID() != wireids.MachineID("target-box") {
			t.Fatalf("execution_machine_id = %q, want target-box", row.ExecutionMachineID())
		}
		if row.Rev != 77 {
			t.Fatalf("Rev = %d, want 77", row.Rev)
		}
	})

	t.Run("live row with zero UpdatedAt inherits persisted time; non-zero is kept", func(t *testing.T) {
		conv := &db.LogicalConversation{
			MachineID: "origin-mac",
			SessionID: "chat-live",
			Epoch:     1,
			UpdatedAt: persisted,
		}
		zeroRow := proto.Session{Status: proto.StatusIdle, Assistant: true}
		ApplyIdentity(&zeroRow, true, conv, "origin-mac", "origin-mac", true)
		if !zeroRow.UpdatedAt.Equal(persisted) {
			t.Fatalf("live zero UpdatedAt = %v, want %v", zeroRow.UpdatedAt, persisted)
		}
		if zeroRow.ExecutionMachineID() != "" {
			t.Fatalf("same-machine execution_machine_id = %q, want empty", zeroRow.ExecutionMachineID())
		}

		freshRow := proto.Session{Status: proto.StatusWorking, Assistant: true, UpdatedAt: liveTime}
		ApplyIdentity(&freshRow, true, conv, "target-box", "", false)
		if !freshRow.UpdatedAt.Equal(liveTime) {
			t.Fatalf("live UpdatedAt overwritten: %v, want %v", freshRow.UpdatedAt, liveTime)
		}
		if freshRow.ExecutionMachineID() != wireids.MachineID("target-box") {
			t.Fatalf("execution_machine_id = %q, want target-box", freshRow.ExecutionMachineID())
		}
	})

	t.Run("ApplySeenFallback fills missing placeholder UpdatedAt from valid SeenAt only", func(t *testing.T) {
		seen := time.Date(2026, 12, 5, 11, 20, 0, 0, time.UTC)
		row := proto.Session{LogicalPlaceholder: true, Status: proto.StatusOffline, SeenAt: seen}
		ApplySeenFallback(&row)
		if !row.UpdatedAt.Equal(seen) {
			t.Fatalf("UpdatedAt = %v, want %v", row.UpdatedAt, seen)
		}
		if row.Status != proto.StatusOffline {
			t.Fatalf("status mutated: %s", row.Status)
		}

		// Pre-2000 sentinel SeenAt is ignored.
		sentinel := proto.Session{LogicalPlaceholder: true, Status: proto.StatusOffline, SeenAt: time.Unix(0, 0).UTC()}
		ApplySeenFallback(&sentinel)
		if !sentinel.UpdatedAt.IsZero() {
			t.Fatalf("epoch sentinel should be ignored, got %v", sentinel.UpdatedAt)
		}

		// Non-placeholder rows and placeholders that already carry UpdatedAt stay unchanged.
		existing := proto.Session{LogicalPlaceholder: true, UpdatedAt: persisted, SeenAt: seen}
		ApplySeenFallback(&existing)
		if !existing.UpdatedAt.Equal(persisted) {
			t.Fatalf("existing UpdatedAt overwritten: %v", existing.UpdatedAt)
		}
		regular := proto.Session{LogicalPlaceholder: false, SeenAt: seen}
		ApplySeenFallback(&regular)
		if !regular.UpdatedAt.IsZero() {
			t.Fatalf("non-placeholder UpdatedAt should stay zero, got %v", regular.UpdatedAt)
		}
	})
}
