package clientop

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/db"
)

// fenceConvergeStore mirrors the two production write statements in
// server/internal/db/client_ops.go: FinishClientOp guards only the state, while
// FinishClientOpFenced additionally requires the pending row's updated_at token
// to still match the snapshot the convergence read.
type fenceConvergeStore struct {
	op db.ClientOp

	finishCalls int
	fenceCalls  int
	readCalls   int

	failFence error
	failRead  error

	// beforeWrite runs inside whichever finish statement Converge selects. It lets a
	// test simulate the orphan takeover committing between the read and the write.
	beforeWrite func()
}

func (s *fenceConvergeStore) ClientOp(_ context.Context, id string) (*db.ClientOp, error) {
	s.readCalls++
	if s.failRead != nil {
		return nil, s.failRead
	}
	if id != s.op.ID {
		return nil, nil
	}
	cp := s.op
	return &cp, nil
}

func (s *fenceConvergeStore) FinishClientOp(_ context.Context, id, state string, result json.RawMessage) error {
	s.finishCalls++
	if s.beforeWrite != nil {
		s.beforeWrite()
	}
	if id != s.op.ID {
		return nil
	}
	unfinished := s.op.State == "pending" ||
		(s.op.State == "unknown" && s.op.RecoveredAt != nil && len(s.op.Result) == 0)
	if !unfinished {
		return nil
	}
	s.op.State = state
	s.op.Result = append(json.RawMessage(nil), result...)
	s.op.RecoveredAt = nil
	return nil
}

func (s *fenceConvergeStore) FinishClientOpFenced(
	_ context.Context, id, state string, result json.RawMessage, expectedUpdatedAt time.Time,
) (bool, error) {
	s.fenceCalls++
	if s.beforeWrite != nil {
		s.beforeWrite()
	}
	if s.failFence != nil {
		return false, s.failFence
	}
	if id != s.op.ID {
		return false, nil
	}
	switch {
	case s.op.State == "pending" && s.op.UpdatedAt.Equal(expectedUpdatedAt):
		s.op.State = state
		s.op.Result = append(json.RawMessage(nil), result...)
		s.op.RecoveredAt = nil
		return true, nil
	case s.op.State == "unknown" && s.op.RecoveredAt != nil && len(s.op.Result) == 0:
		s.op.State = state
		s.op.Result = append(json.RawMessage(nil), result...)
		s.op.RecoveredAt = nil
		return true, nil
	default:
		return false, nil
	}
}

func stalePendingOp(id string, now time.Time, age time.Duration) db.ClientOp {
	at := now.Add(-age)
	return db.ClientOp{
		ID:        id,
		Kind:      "message",
		State:     "pending",
		CreatedAt: at,
		UpdatedAt: at,
	}
}

// TestConvergeFencesPendingWriteAgainstOrphanTakeover pins the race in which a
// stale read converges a pending message receipt while a fresh orphan takeover
// (ClaimOrphanClientOp) has already advanced its updated_at token. The unfenced
// statement would overwrite the live takeover; the fenced one must miss and the
// fresh row must be returned untouched.
func TestConvergeFencesPendingWriteAgainstOrphanTakeover(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111201"
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	stale := stalePendingOp(id, now, PendingStaleAfter+time.Minute)
	takeoverToken := now.Add(-time.Second)

	store := &fenceConvergeStore{op: stale}
	store.beforeWrite = func() {
		// The orphan claim committed first: state stays pending, the token rotates.
		store.op.UpdatedAt = takeoverToken
	}

	got := Converge(context.Background(), store, &stale, now)

	if store.finishCalls != 0 {
		t.Fatalf("unfenced FinishClientOp called %d times, want fenced finish only", store.finishCalls)
	}
	if store.fenceCalls != 1 {
		t.Fatalf("FinishClientOpFenced calls = %d, want 1", store.fenceCalls)
	}
	row := store.op
	if row.State != "pending" || len(row.Result) != 0 || !row.UpdatedAt.Equal(takeoverToken) {
		t.Fatalf("takeover row overwritten: state=%q result=%s updated=%v", row.State, row.Result, row.UpdatedAt)
	}
	if got == nil || got.State != "pending" || len(got.Result) != 0 || !got.UpdatedAt.Equal(takeoverToken) {
		t.Fatalf("Converge returned %+v, want the fresh pending takeover row", got)
	}
}

// TestConvergeFencedWriteStillAppliesWhenTokenUnchanged ensures the fence does
// not block the ordinary stale-pending convergence.
func TestConvergeFencedWriteStillAppliesWhenTokenUnchanged(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111202"
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	stale := stalePendingOp(id, now, PendingStaleAfter+time.Minute)
	store := &fenceConvergeStore{op: stale}

	got := Converge(context.Background(), store, &stale, now)

	if store.finishCalls != 0 || store.fenceCalls != 1 {
		t.Fatalf("finish calls unfenced=%d fenced=%d, want 0/1", store.finishCalls, store.fenceCalls)
	}
	if store.op.State != "unknown" || len(store.op.Result) == 0 || store.op.RecoveredAt != nil {
		t.Fatalf("persisted row = %+v, want sealed unknown timeout", store.op)
	}
	if got == nil || got.State != "unknown" || len(got.Result) == 0 {
		t.Fatalf("Converge returned %+v, want unknown timeout", got)
	}
}

// TestConvergeFencedWriteAppliesToRecoveredUnknownRegardlessOfToken covers the
// restart-recovered branch of the fenced statement, which is matched by the
// recovered_at marker rather than the updated_at token.
func TestConvergeFencedWriteAppliesToRecoveredUnknownRegardlessOfToken(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111203"
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	recoveredAt := now.Add(-LateFinish - time.Second)
	op := db.ClientOp{
		ID:          id,
		Kind:        "message",
		State:       "unknown",
		CreatedAt:   now.Add(-PendingStaleAfter - time.Minute),
		UpdatedAt:   now.Add(-PendingStaleAfter - time.Minute),
		RecoveredAt: &recoveredAt,
	}
	// A later update rotated the token without adding a result; the recovered branch still owns the row.
	store := &fenceConvergeStore{op: op}
	store.op.UpdatedAt = now.Add(-time.Minute)

	got := Converge(context.Background(), store, &op, now)

	if store.fenceCalls != 1 {
		t.Fatalf("fenced calls = %d, want 1", store.fenceCalls)
	}
	if store.op.State != "unknown" || len(store.op.Result) == 0 {
		t.Fatalf("recovered row not sealed: %+v", store.op)
	}
	if got == nil || len(got.Result) == 0 {
		t.Fatalf("Converge returned %+v, want sealed result", got)
	}
}

// TestConvergeFencedMissReturnsFreshTerminalRow ensures a concurrent real
// completion wins: the fence misses, Converge reads the committed outcome and
// must not synthesize a timeout over it.
func TestConvergeFencedMissReturnsFreshTerminalRow(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111204"
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	stale := stalePendingOp(id, now, PendingStaleAfter+time.Minute)
	doneResult := json.RawMessage(`{"status":200,"body":"e30="}`)
	store := &fenceConvergeStore{op: stale}
	store.beforeWrite = func() {
		store.op.State = "done"
		store.op.Result = append(json.RawMessage(nil), doneResult...)
	}

	got := Converge(context.Background(), store, &stale, now)

	if store.op.State != "done" || !jsonEqual(store.op.Result, doneResult) {
		t.Fatalf("terminal row overwritten: %+v", store.op)
	}
	if got == nil || got.State != "done" || !jsonEqual(got.Result, doneResult) {
		t.Fatalf("Converge returned %+v, want the committed done row", got)
	}
}

func jsonEqual(a, b json.RawMessage) bool {
	var va, vb any
	if err := json.Unmarshal(a, &va); err != nil {
		return string(a) == string(b)
	}
	if err := json.Unmarshal(b, &vb); err != nil {
		return false
	}
	ab, _ := json.Marshal(va)
	bb, _ := json.Marshal(vb)
	return string(ab) == string(bb)
}

// rapidFenceScenario names one canonical interleaving. The Check body runs every
// scenario once per iteration with randomized timestamps, so coverage is never
// left to a Draw-derived branch and the unconditional witness assertion cannot
// flake under -short -count=50.
type rapidFenceScenario int

const (
	rapidFenceUnchangedPending rapidFenceScenario = iota
	rapidFenceOrphanTakeover
	rapidFenceRecovered
	rapidFenceTerminalComplete
)

func TestRapidConvergeFenceOwnership(t *testing.T) {
	required := []string{
		"pending_converged",
		"orphan_protected",
		"recovered_converged",
		"terminal_preserved",
	}
	hits := map[string]int{}

	rapid.Check(t, func(rt *rapid.T) {
		base := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC).
			Add(time.Duration(rapid.IntRange(-1000, 1000).Draw(rt, "base_shift_seconds")) * time.Second)
		staleAge := PendingStaleAfter + time.Duration(rapid.IntRange(1, 600).Draw(rt, "stale_extra_seconds"))*time.Second
		graceAge := LateFinish + time.Duration(rapid.IntRange(1, 600).Draw(rt, "grace_extra_seconds"))*time.Second
		tokenShift := time.Duration(rapid.IntRange(1, 30).Draw(rt, "token_seconds")) * time.Second

		for scenario := rapidFenceScenario(0); scenario <= rapidFenceTerminalComplete; scenario++ {
			id := rapidFenceIDs[scenario]
			switch scenario {
			case rapidFenceUnchangedPending:
				op := stalePendingOp(id, base, staleAge)
				store := &fenceConvergeStore{op: op}
				got := Converge(context.Background(), store, &op, base)
				if store.fenceCalls != 1 || store.finishCalls != 0 {
					rt.Fatalf("pending unchanged: calls fence=%d plain=%d", store.fenceCalls, store.finishCalls)
				}
				if store.op.State != "unknown" || len(store.op.Result) == 0 || got == nil || got.State != "unknown" {
					rt.Fatalf("pending unchanged not converged: store=%+v got=%+v", store.op, got)
				}
				hits["pending_converged"]++

			case rapidFenceOrphanTakeover:
				op := stalePendingOp(id, base, staleAge)
				token := base.Add(-tokenShift)
				store := &fenceConvergeStore{op: op}
				store.beforeWrite = func() { store.op.UpdatedAt = token }
				got := Converge(context.Background(), store, &op, base)
				if store.fenceCalls != 1 || store.finishCalls != 0 {
					rt.Fatalf("orphan: calls fence=%d plain=%d", store.fenceCalls, store.finishCalls)
				}
				if store.op.State != "pending" || len(store.op.Result) != 0 || !store.op.UpdatedAt.Equal(token) {
					rt.Fatalf("orphan row clobbered: %+v", store.op)
				}
				if got == nil || got.State != "pending" || !got.UpdatedAt.Equal(token) {
					rt.Fatalf("orphan Converge returned %+v", got)
				}
				hits["orphan_protected"]++

			case rapidFenceRecovered:
				recoveredAt := base.Add(-graceAge)
				op := db.ClientOp{
					ID: id, Kind: "message", State: "unknown",
					CreatedAt: base.Add(-staleAge), UpdatedAt: base.Add(-staleAge),
					RecoveredAt: &recoveredAt,
				}
				store := &fenceConvergeStore{op: op}
				// Rotate the token after recovery; the recovered branch must still apply.
				store.op.UpdatedAt = base.Add(-tokenShift)
				got := Converge(context.Background(), store, &op, base)
				if store.fenceCalls != 1 {
					rt.Fatalf("recovered fenceCalls=%d", store.fenceCalls)
				}
				if store.op.State != "unknown" || len(store.op.Result) == 0 || got == nil || len(got.Result) == 0 {
					rt.Fatalf("recovered not sealed: store=%+v got=%+v", store.op, got)
				}
				hits["recovered_converged"]++

			case rapidFenceTerminalComplete:
				op := stalePendingOp(id, base, staleAge)
				doneResult := json.RawMessage(`{"status":200,"body":"e30="}`)
				store := &fenceConvergeStore{op: op}
				store.beforeWrite = func() {
					store.op.State = "done"
					store.op.Result = append(json.RawMessage(nil), doneResult...)
				}
				got := Converge(context.Background(), store, &op, base)
				if store.op.State != "done" || got == nil || got.State != "done" || !jsonEqual(got.Result, doneResult) {
					rt.Fatalf("terminal outcome not preserved: store=%+v got=%+v", store.op, got)
				}
				hits["terminal_preserved"]++
			}
		}
	})

	var missing []string
	for _, name := range required {
		if hits[name] == 0 {
			missing = append(missing, name)
		}
	}
	if len(missing) != 0 {
		t.Fatalf("fence property branches never executed: %v (hits=%v)", missing, hits)
	}
}

var rapidFenceIDs = map[rapidFenceScenario]string{
	rapidFenceUnchangedPending: "11111111-1111-4111-8111-111111111301",
	rapidFenceOrphanTakeover:   "11111111-1111-4111-8111-111111111302",
	rapidFenceRecovered:        "11111111-1111-4111-8111-111111111303",
	rapidFenceTerminalComplete: "11111111-1111-4111-8111-111111111304",
}
