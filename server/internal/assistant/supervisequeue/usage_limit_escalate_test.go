package supervisequeue

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func TestUsageLimitEscalationTimingAndStarting(t *testing.T) {
	base := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	reset := base.Add(3 * time.Hour)
	escalateAfter := 30 * time.Minute
	limitedAt := func(updated time.Time, starting bool) *proto.Session {
		return &proto.Session{
			SessionID:         "lead-1",
			MachineID:         "m1",
			Assistant:         true,
			Status:            proto.StatusIdle,
			Starting:          starting,
			UpdatedAt:         updated,
			TurnError:         "usage limit reached",
			TurnErrorKind:     proto.TurnErrorUsageLimit,
			TurnErrorResetsAt: &reset,
		}
	}

	t.Run("old queue just hit limit waits for full limit duration", func(t *testing.T) {
		var cb HoldCallbacks
		queuedAt := base.Add(-40 * time.Minute)
		row := limitedAt(base.Add(-5*time.Minute), false)
		if cb.CheckUsageLimitEscalation("lead-1", row, queuedAt, base, escalateAfter) {
			t.Fatal("escalated using queue age instead of usage-limit hold duration")
		}
		if cb.CheckUsageLimitEscalation("lead-1", row, queuedAt, base.Add(24*time.Minute+59*time.Second), escalateAfter) {
			t.Fatal("escalated 1s before 30m limit wait boundary")
		}
		if !cb.CheckUsageLimitEscalation("lead-1", row, queuedAt, base.Add(25*time.Minute), escalateAfter) {
			t.Fatal("did not escalate at exact 30m limit wait boundary")
		}
	})

	t.Run("recovery resets timer before next usage limit", func(t *testing.T) {
		var cb HoldCallbacks
		queuedAt := base.Add(-60 * time.Minute)
		first := limitedAt(base.Add(-20*time.Minute), false)
		if cb.CheckUsageLimitEscalation("lead-1", first, queuedAt, base, escalateAfter) {
			t.Fatal("escalated after 20m")
		}
		recovered := &proto.Session{SessionID: "lead-1", MachineID: "m1", Assistant: true, Status: proto.StatusIdle, UpdatedAt: base.Add(time.Minute)}
		if cb.CheckUsageLimitEscalation("lead-1", recovered, queuedAt, base.Add(time.Minute), escalateAfter) {
			t.Fatal("escalated after recovery")
		}
		second := limitedAt(base.Add(2*time.Minute), false)
		if cb.CheckUsageLimitEscalation("lead-1", second, queuedAt, base.Add(20*time.Minute), escalateAfter) {
			t.Fatal("did not reset timer after recovery before second usage limit")
		}
		if !cb.CheckUsageLimitEscalation("lead-1", second, queuedAt, base.Add(32*time.Minute), escalateAfter) {
			t.Fatal("did not escalate 30m after second usage limit")
		}
	})

	t.Run("recovery ignores stale UpdatedAt carried into next usage limit", func(t *testing.T) {
		var cb HoldCallbacks
		queuedAt := base.Add(-90 * time.Minute)
		stale := limitedAt(base.Add(-40*time.Minute), false)
		cb.ObserveUsageLimit("lead-1", stale.UpdatedAt, base)
		cb.ClearUsageLimit("lead-1", base.Add(time.Minute))
		// Same stale UpdatedAt remains on the session row when the next usage limit hits.
		if cb.CheckUsageLimitEscalation("lead-1", stale, queuedAt, base.Add(2*time.Minute), escalateAfter) {
			t.Fatal("reused stale UpdatedAt from before recovery")
		}
		if cb.CheckUsageLimitEscalation("lead-1", stale, queuedAt, base.Add(31*time.Minute), escalateAfter) {
			t.Fatal("escalated before 30m elapsed since re-entering usage limit")
		}
		if !cb.CheckUsageLimitEscalation("lead-1", stale, queuedAt, base.Add(32*time.Minute), escalateAfter) {
			t.Fatal("did not escalate 30m after re-entering usage limit")
		}
	})

	t.Run("zero updated_at resets on recovery and restarts on next hold", func(t *testing.T) {
		var cb HoldCallbacks
		queuedAt := base.Add(-60 * time.Minute)
		row := limitedAt(time.Time{}, false)
		if cb.CheckUsageLimitEscalation("lead-1", row, queuedAt, base, escalateAfter) {
			t.Fatal("escalated on first observation with zero UpdatedAt")
		}
		if !cb.CheckUsageLimitEscalation("lead-1", row, queuedAt, base.Add(30*time.Minute), escalateAfter) {
			t.Fatal("did not escalate 30m after first observation")
		}
		cb.ClearUsageLimit("lead-1", base.Add(30*time.Minute+time.Second))
		if cb.CheckUsageLimitEscalation("lead-1", row, queuedAt, base.Add(31*time.Minute), escalateAfter) {
			t.Fatal("did not reset zero-UpdatedAt timer after ClearUsageLimit")
		}
		// Stale UpdatedAt from before recovery must not trigger immediate escalation.
		staleBeforeRecovery := limitedAt(base.Add(-20*time.Minute), false)
		if cb.CheckUsageLimitEscalation("lead-1", staleBeforeRecovery, queuedAt, base.Add(32*time.Minute), escalateAfter) {
			t.Fatal("reused stale UpdatedAt from before recovery")
		}
	})

	t.Run("zero updated_at starts tracking before queue reaches 30m", func(t *testing.T) {
		var cb HoldCallbacks
		queuedAt := base.Add(-time.Minute)
		row := limitedAt(time.Time{}, false)
		if cb.CheckUsageLimitEscalation("lead-1", row, queuedAt, base, escalateAfter) {
			t.Fatal("escalated on first observation")
		}
		// Queue is 31m old and limit started at base (30m ago): ready immediately, not delayed to 60m.
		if !cb.CheckUsageLimitEscalation("lead-1", row, queuedAt, base.Add(30*time.Minute), escalateAfter) {
			t.Fatal("did not escalate 30m after early zero-UpdatedAt observation")
		}
	})

	t.Run("starting session never escalates and records recovery boundary", func(t *testing.T) {
		var cb HoldCallbacks
		queuedAt := base.Add(-60 * time.Minute)
		row := limitedAt(base.Add(-45*time.Minute), true)
		if cb.CheckUsageLimitEscalation("lead-1", row, queuedAt, base, escalateAfter) {
			t.Fatal("starting session escalated")
		}
		// Immediately entering usage limit with a stale pre-start UpdatedAt must count from now.
		staleAfterStart := limitedAt(base.Add(-45*time.Minute), false)
		if cb.CheckUsageLimitEscalation("lead-1", staleAfterStart, queuedAt, base.Add(time.Minute), escalateAfter) {
			t.Fatal("reused stale pre-start UpdatedAt after observing Starting")
		}
		if !cb.CheckUsageLimitEscalation("lead-1", staleAfterStart, queuedAt, base.Add(31*time.Minute), escalateAfter) {
			t.Fatal("did not escalate 30m after entering usage limit post-Starting")
		}
	})

	t.Run("continuous hold ignores periodic UpdatedAt refreshes", func(t *testing.T) {
		var cb HoldCallbacks
		queuedAt := base.Add(-40 * time.Minute)
		row0 := limitedAt(base, false)
		if cb.CheckUsageLimitEscalation("lead-1", row0, queuedAt, base, escalateAfter) {
			t.Fatal("escalated at 0m")
		}
		row20 := limitedAt(base.Add(20*time.Minute), false)
		if cb.CheckUsageLimitEscalation("lead-1", row20, queuedAt, base.Add(20*time.Minute), escalateAfter) {
			t.Fatal("escalated at 20m")
		}
		row30 := limitedAt(base.Add(29*time.Minute), false)
		if !cb.CheckUsageLimitEscalation("lead-1", row30, queuedAt, base.Add(30*time.Minute), escalateAfter) {
			t.Fatal("UpdatedAt refresh reset continuous usage-limit hold duration")
		}
	})

	t.Run("escalation key hashes raw key when private", func(t *testing.T) {
		pub := EscalationKey("todo_1", "failed", "secret-err-text", false)
		if pub != "supervisor-unreachable@todo_1@failed@secret-err-text" {
			t.Fatalf("public key = %q", pub)
		}
		priv := EscalationKey("todo_1", "failed", "secret-err-text", true)
		if strings.Contains(priv, "secret-err-text") || !strings.HasPrefix(priv, "supervisor-unreachable@todo_1@failed@private-") {
			t.Fatalf("private key leaked or malformed: %q", priv)
		}
		if priv != EscalationKey("todo_1", "failed", "secret-err-text", true) {
			t.Fatal("private key is not deterministic")
		}
	})

	t.Run("exact 30m boundary for decision queued after limit", func(t *testing.T) {
		var cb HoldCallbacks
		limitAt := base.Add(-50 * time.Minute)
		queuedAt := base.Add(-30 * time.Minute)
		row := limitedAt(limitAt, false)
		if cb.CheckUsageLimitEscalation("lead-1", row, queuedAt, base.Add(-time.Second), escalateAfter) {
			t.Fatal("escalated 1s before decision waited 30m under limit")
		}
		if !cb.CheckUsageLimitEscalation("lead-1", row, queuedAt, base, escalateAfter) {
			t.Fatal("did not escalate when decision reached exact 30m under limit")
		}
	})
}

func TestSupervisorRowsMatchesAuthoritativeMachine(t *testing.T) {
	now := time.Date(2026, 12, 30, 10, 0, 0, 0, time.UTC)
	reset := now.Add(2 * time.Hour)
	canonical := func(m string) string {
		if m == "node-b-alias" {
			return "node-b"
		}
		return m
	}

	t.Run("primary normal does not shadow remote usage limit", func(t *testing.T) {
		inventories := map[string][]proto.Session{
			"node-a": {{SessionID: "lead-x", MachineID: "node-a", Status: proto.StatusIdle}},
			"node-b": {
				{SessionID: "lead-x", MachineID: "node-a", Status: proto.StatusIdle}, // wrong machine ID inside list must be ignored
				{SessionID: "lead-x", MachineID: "node-b", Status: proto.StatusIdle, TurnError: "limit", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &reset},
			},
		}
		_, missing, rows := SupervisorRows(
			context.Background(),
			"node-a",
			[]string{"node-a", "node-b"},
			[]string{"lead-x"},
			func(_ context.Context, m string) ([]proto.Session, error) { return inventories[canonical(m)], nil },
			canonical,
			func(string) (string, string) { return "node-b-alias", "node-b-alias" },
		)
		if missing["lead-x"] {
			t.Fatal("remote row reported missing")
		}
		got := rows["lead-x"]
		if got.MachineID != "node-b" || got.TurnErrorKind != proto.TurnErrorUsageLimit {
			t.Fatalf("got %+v, want remote node-b usage-limit row", got)
		}
	})

	t.Run("primary usage limit does not shadow remote healthy execution", func(t *testing.T) {
		inventories := map[string][]proto.Session{
			"node-a": {{SessionID: "lead-x", MachineID: "node-a", Status: proto.StatusIdle, TurnError: "limit", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &reset}},
			"node-b": {{SessionID: "lead-x", MachineID: "node-b", Status: proto.StatusIdle}},
			"node-c": {{SessionID: "lead-x", MachineID: "node-c", Status: proto.StatusIdle, TurnError: "migrated-limit", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &reset}},
		}
		_, missing, rows := SupervisorRows(
			context.Background(),
			"node-a",
			[]string{"node-a", "node-b"},
			[]string{"lead-x"},
			func(_ context.Context, m string) ([]proto.Session, error) { return inventories[canonical(m)], nil },
			canonical,
			func(string) (string, string) { return "node-b", "node-c" },
		)
		if missing["lead-x"] {
			t.Fatal("migrated execution row reported missing")
		}
		got := rows["lead-x"]
		if got.MachineID != "node-c" || got.TurnError != "migrated-limit" {
			t.Fatalf("got %+v, want migrated execution node-c row", got)
		}
	})

	t.Run("home logical projection beats unrelated healthy row on execution machine", func(t *testing.T) {
		projected := proto.Session{SessionID: "lead-x", MachineID: "node-b", Status: proto.StatusIdle, TurnError: "projected-limit", TurnErrorKind: proto.TurnErrorUsageLimit, TurnErrorResetsAt: &reset}
		projected.SetExecutionMachineID(wireids.MachineID("node-c"))
		inventories := map[string][]proto.Session{
			"node-a": {{SessionID: "lead-x", MachineID: "node-a", Status: proto.StatusIdle}},
			"node-b": {projected},
			"node-c": {{SessionID: "lead-x", MachineID: "node-c", Status: proto.StatusIdle}}, // unrelated healthy same-ID session
		}
		_, missing, rows := SupervisorRows(
			context.Background(),
			"node-a",
			[]string{"node-a", "node-b"},
			[]string{"lead-x"},
			func(_ context.Context, m string) ([]proto.Session, error) { return inventories[canonical(m)], nil },
			canonical,
			func(string) (string, string) { return "node-b", "node-c" },
		)
		if missing["lead-x"] {
			t.Fatal("projected row reported missing")
		}
		got := rows["lead-x"]
		if got.MachineID != "node-b" || got.TurnError != "projected-limit" || got.ExecutionMachineID() != "node-c" {
			t.Fatalf("got %+v, want authoritative home projection on node-b", got)
		}
	})
}
