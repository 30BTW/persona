package clientop

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"pgregory.net/rapid"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
)

// strictConvergeStore implements both the strict read-side predicate (mirroring
// db.DB.ConvergeClientOpFenced) and the older executor fence (mirroring
// db.DB.FinishClientOpFenced) so the test can prove which one Converge selects.
type strictConvergeStore struct {
	op db.ClientOp

	strictCalls int
	fenceCalls  int
	readCalls   int

	readErr   error
	readEmpty bool

	// beforeStrict runs inside the strict write and simulates the concurrent
	// slot-switch recovery or orphan takeover committing first.
	beforeStrict func(expectedState string, expectedUpdatedAt time.Time, expectedRecoveredAt *time.Time)
}

func (s *strictConvergeStore) ClientOp(_ context.Context, id string) (*db.ClientOp, error) {
	s.readCalls++
	if s.readErr != nil {
		return nil, s.readErr
	}
	if s.readEmpty || id != s.op.ID {
		return nil, nil
	}
	cp := s.op
	return &cp, nil
}

// FinishClientOpFenced mirrors the executor method's permissive recovered-unknown branch.
func (s *strictConvergeStore) FinishClientOpFenced(
	_ context.Context, id, state string, result json.RawMessage, expectedUpdatedAt time.Time,
) (bool, error) {
	s.fenceCalls++
	if id != s.op.ID {
		return false, nil
	}
	switch {
	case s.op.State == "pending" && s.op.UpdatedAt.Equal(expectedUpdatedAt):
		s.apply(state, result)
		return true, nil
	case s.op.State == "unknown" && s.op.RecoveredAt != nil && len(s.op.Result) == 0:
		// The executor branch ignores the token: this is the cross-state kill the read side must avoid.
		s.apply(state, result)
		return true, nil
	default:
		return false, nil
	}
}

func (s *strictConvergeStore) ConvergeClientOpFenced(
	_ context.Context, id, state string, result json.RawMessage,
	expectedState string, expectedUpdatedAt time.Time, expectedRecoveredAt *time.Time,
) (bool, error) {
	s.strictCalls++
	if s.beforeStrict != nil {
		s.beforeStrict(expectedState, expectedUpdatedAt, expectedRecoveredAt)
	}
	if id != s.op.ID {
		return false, nil
	}
	switch expectedState {
	case "pending":
		if s.op.State == "pending" && s.op.UpdatedAt.Equal(expectedUpdatedAt) {
			s.apply(state, result)
			return true, nil
		}
	case "unknown":
		if s.op.State == "unknown" && s.op.RecoveredAt != nil &&
			expectedRecoveredAt != nil && s.op.RecoveredAt.Equal(*expectedRecoveredAt) &&
			len(s.op.Result) == 0 {
			s.apply(state, result)
			return true, nil
		}
	}
	return false, nil
}

func (s *strictConvergeStore) apply(state string, result json.RawMessage) {
	s.op.State = state
	s.op.Result = append(json.RawMessage(nil), result...)
	s.op.RecoveredAt = nil
}

func recoveredOp(id string, now time.Time, recoveredAt time.Time) db.ClientOp {
	return db.ClientOp{
		ID:          id,
		Kind:        "message",
		State:       "unknown",
		CreatedAt:   now.Add(-PendingStaleAfter - time.Minute),
		UpdatedAt:   now.Add(-PendingStaleAfter - time.Minute),
		RecoveredAt: &recoveredAt,
	}
}

// TestConvergeStrictDoesNotSealANewlyRecoveredPendingSnapshot reproduces the P2 race: an old pending read is used
// after the next hub slot recovered the row. The strict read-side write must miss and leave the new recovery marker
// and empty result untouched; the executor-only FinishClientOpFenced keeps its permissive branch for real executors.
func TestConvergeStrictDoesNotSealANewlyRecoveredPendingSnapshot(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111211"
	now := time.Date(2026, 12, 28, 13, 0, 0, 0, time.UTC)
	stale := stalePendingOp(id, now, PendingStaleAfter+time.Minute)
	recoveredAt := now.Add(-time.Second)

	store := &strictConvergeStore{op: stale}
	store.beforeStrict = func(string, time.Time, *time.Time) {
		// RecoverClientOps committed between the read and the convergence write.
		store.op.State = "unknown"
		store.op.RecoveredAt = &recoveredAt
		store.op.UpdatedAt = recoveredAt
	}

	got := Converge(context.Background(), store, &stale, now)

	if store.strictCalls != 1 || store.fenceCalls != 0 {
		t.Fatalf("calls strict=%d executor-fence=%d, want strict only", store.strictCalls, store.fenceCalls)
	}
	if store.op.State != "unknown" || len(store.op.Result) != 0 ||
		store.op.RecoveredAt == nil || !store.op.RecoveredAt.Equal(recoveredAt) {
		t.Fatalf("newly recovered row was sealed: %+v", store.op)
	}
	if got == nil || got.State != "unknown" || got.RecoveredAt == nil ||
		!got.RecoveredAt.Equal(recoveredAt) || len(got.Result) != 0 {
		t.Fatalf("Converge returned %+v, want the fresh recovered row", got)
	}
}

// TestConvergeStrictRequiresTheExactRecoveryMarker covers a second recovery rotating recovered_at.
func TestConvergeStrictRequiresTheExactRecoveryMarker(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111212"
	now := time.Date(2026, 12, 28, 13, 5, 0, 0, time.UTC)
	oldRecovered := now.Add(-LateFinish - time.Second)
	op := recoveredOp(id, now, oldRecovered)
	newRecovered := now.Add(-time.Second)

	store := &strictConvergeStore{op: op}
	store.beforeStrict = func(string, time.Time, *time.Time) {
		store.op.RecoveredAt = &newRecovered
		store.op.UpdatedAt = newRecovered
	}

	got := Converge(context.Background(), store, &op, now)

	if store.strictCalls != 1 {
		t.Fatalf("strict calls = %d, want 1", store.strictCalls)
	}
	if store.op.RecoveredAt == nil || !store.op.RecoveredAt.Equal(newRecovered) || len(store.op.Result) != 0 {
		t.Fatalf("rotated recovery was overwritten: %+v", store.op)
	}
	if got == nil || got.RecoveredAt == nil || !got.RecoveredAt.Equal(newRecovered) {
		t.Fatalf("Converge returned %+v, want the current recovery", got)
	}
}

// TestConvergeFenceMissWithoutFreshRowStaysNonTerminal covers P3 for both snapshot states.
func TestConvergeFenceMissWithoutFreshRowStaysNonTerminal(t *testing.T) {
	const pendingID = "11111111-1111-4111-8111-111111111213"
	const recoveredID = "11111111-1111-4111-8111-111111111214"
	now := time.Date(2026, 12, 28, 13, 10, 0, 0, time.UTC)

	cases := []struct {
		name string
		op   db.ClientOp
	}{
		{name: "pending", op: stalePendingOp(pendingID, now, PendingStaleAfter+time.Minute)},
		{name: "recovered", op: recoveredOp(recoveredID, now, now.Add(-LateFinish-time.Second))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := &strictConvergeStore{op: tc.op, readEmpty: true}
			// Rotate the token so the strict write misses; the fresh read also comes back empty.
			store.beforeStrict = func(expectedState string, _ time.Time, _ *time.Time) {
				if expectedState == "pending" {
					store.op.UpdatedAt = now
				} else {
					r := now
					store.op.RecoveredAt = &r
				}
			}

			got := Converge(context.Background(), store, &tc.op, now)
			if got == nil {
				t.Fatal("Converge returned nil")
			}
			if IsTerminal(got, now) {
				t.Fatalf("miss fallback must be non-terminal, got %+v", got)
			}
			if len(got.Result) != 0 {
				t.Fatalf("fallback must not invent a result: %s", got.Result)
			}
			view := ReadView(context.Background(), store, &tc.op, i18n.Default, now)
			raw, err := json.Marshal(view)
			if err != nil {
				t.Fatal(err)
			}
			var decoded struct {
				Terminal bool `json:"terminal"`
			}
			if err := json.Unmarshal(raw, &decoded); err != nil {
				t.Fatal(err)
			}
			if decoded.Terminal {
				t.Fatalf("ReadView reports terminal:true for a fence miss: %s", raw)
			}
		})
	}
}

// TestConvergeStrictMissWithReadErrorStaysNonTerminal ensures a store read error takes the same projection fallback.
func TestConvergeStrictMissWithReadErrorStaysNonTerminal(t *testing.T) {
	const id = "11111111-1111-4111-8111-111111111215"
	now := time.Date(2026, 12, 28, 13, 15, 0, 0, time.UTC)
	op := stalePendingOp(id, now, PendingStaleAfter+time.Minute)
	store := &strictConvergeStore{op: op, readErr: context.DeadlineExceeded}
	store.beforeStrict = func(string, time.Time, *time.Time) { store.op.UpdatedAt = now }

	got := Converge(context.Background(), store, &op, now)
	if got == nil || IsTerminal(got, now) {
		t.Fatalf("read-error fallback must be non-terminal: %+v", got)
	}
}

type strictScenario int

const (
	strictUnchangedPending strictScenario = iota
	strictPendingCrossRecovered
	strictRecoveredExact
	strictRecoveredRotated
	strictMissNoRow
	strictMissReadError
	strictMissFreshTerminal
)

func TestRapidConvergeStrictFence(t *testing.T) {
	required := []string{
		"pending_applied", "pending_cross_recovered_preserved", "recovered_applied",
		"recovered_rotated_preserved", "miss_no_row_nonterminal", "miss_read_error_nonterminal",
		"miss_fresh_terminal_returned",
	}
	hits := map[string]int{}

	rapid.Check(t, func(rt *rapid.T) {
		now := time.Date(2026, 12, 28, 13, 20, 0, 0, time.UTC).
			Add(time.Duration(rapid.IntRange(-500, 500).Draw(rt, "shift_seconds")) * time.Second)
		staleAge := PendingStaleAfter + time.Duration(rapid.IntRange(1, 300).Draw(rt, "stale_extra"))*time.Second
		graceAge := LateFinish + time.Duration(rapid.IntRange(1, 300).Draw(rt, "grace_extra"))*time.Second

		for scenario := strictScenario(0); scenario <= strictMissFreshTerminal; scenario++ {
			id := strictIDs[scenario]
			switch scenario {
			case strictUnchangedPending:
				op := stalePendingOp(id, now, staleAge)
				s := &strictConvergeStore{op: op}
				got := Converge(context.Background(), s, &op, now)
				if s.strictCalls != 1 || s.fenceCalls != 0 || s.op.State != "unknown" || len(s.op.Result) == 0 || got == nil {
					rt.Fatalf("unchanged pending not converged: store=%+v got=%+v", s.op, got)
				}
				hits["pending_applied"]++

			case strictPendingCrossRecovered:
				op := stalePendingOp(id, now, staleAge)
				rec := now.Add(-time.Second)
				s := &strictConvergeStore{op: op}
				s.beforeStrict = func(string, time.Time, *time.Time) {
					s.op.State = "unknown"
					s.op.RecoveredAt = &rec
				}
				got := Converge(context.Background(), s, &op, now)
				if s.op.RecoveredAt == nil || !s.op.RecoveredAt.Equal(rec) || len(s.op.Result) != 0 {
					rt.Fatalf("cross-recovered row sealed: %+v", s.op)
				}
				if got == nil || got.RecoveredAt == nil || !got.RecoveredAt.Equal(rec) {
					rt.Fatalf("want fresh recovered row, got %+v", got)
				}
				hits["pending_cross_recovered_preserved"]++

			case strictRecoveredExact:
				rec := now.Add(-graceAge)
				op := recoveredOp(id, now, rec)
				s := &strictConvergeStore{op: op}
				got := Converge(context.Background(), s, &op, now)
				if s.strictCalls != 1 || len(s.op.Result) == 0 || s.op.RecoveredAt != nil || got == nil || len(got.Result) == 0 {
					rt.Fatalf("exact recovery not converged: store=%+v got=%+v", s.op, got)
				}
				hits["recovered_applied"]++

			case strictRecoveredRotated:
				oldRec := now.Add(-graceAge)
				newRec := now.Add(-time.Second)
				op := recoveredOp(id, now, oldRec)
				s := &strictConvergeStore{op: op}
				s.beforeStrict = func(string, time.Time, *time.Time) { s.op.RecoveredAt = &newRec }
				got := Converge(context.Background(), s, &op, now)
				if s.op.RecoveredAt == nil || !s.op.RecoveredAt.Equal(newRec) || len(s.op.Result) != 0 {
					rt.Fatalf("rotated recovery overwritten: %+v", s.op)
				}
				if got == nil || got.RecoveredAt == nil || !got.RecoveredAt.Equal(newRec) {
					rt.Fatalf("want current recovery, got %+v", got)
				}
				hits["recovered_rotated_preserved"]++

			case strictMissNoRow:
				op := stalePendingOp(id, now, staleAge)
				s := &strictConvergeStore{op: op, readEmpty: true}
				s.beforeStrict = func(string, time.Time, *time.Time) { s.op.UpdatedAt = now }
				got := Converge(context.Background(), s, &op, now)
				if got == nil || IsTerminal(got, now) || len(got.Result) != 0 {
					rt.Fatalf("no-row fallback terminal/invented: %+v", got)
				}
				hits["miss_no_row_nonterminal"]++

			case strictMissReadError:
				op := recoveredOp(id, now, now.Add(-graceAge))
				s := &strictConvergeStore{op: op, readErr: context.DeadlineExceeded}
				s.beforeStrict = func(string, time.Time, *time.Time) {
					r := now
					s.op.RecoveredAt = &r
				}
				got := Converge(context.Background(), s, &op, now)
				if got == nil || IsTerminal(got, now) {
					rt.Fatalf("read-error fallback terminal: %+v", got)
				}
				hits["miss_read_error_nonterminal"]++

			case strictMissFreshTerminal:
				op := stalePendingOp(id, now, staleAge)
				done := json.RawMessage(`{"status":200,"body":"e30="}`)
				s := &strictConvergeStore{op: op}
				s.beforeStrict = func(string, time.Time, *time.Time) {
					s.op.State = "done"
					s.op.Result = append(json.RawMessage(nil), done...)
				}
				got := Converge(context.Background(), s, &op, now)
				if got == nil || got.State != "done" || !jsonEqual(got.Result, done) {
					rt.Fatalf("want fresh terminal row, got %+v", got)
				}
				hits["miss_fresh_terminal_returned"]++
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
		t.Fatalf("strict fence branches never executed: %v (hits=%v)", missing, hits)
	}
}

var strictIDs = map[strictScenario]string{
	strictUnchangedPending:      "11111111-1111-4111-8111-111111111301",
	strictPendingCrossRecovered: "11111111-1111-4111-8111-111111111302",
	strictRecoveredExact:        "11111111-1111-4111-8111-111111111303",
	strictRecoveredRotated:      "11111111-1111-4111-8111-111111111304",
	strictMissNoRow:             "11111111-1111-4111-8111-111111111305",
	strictMissReadError:         "11111111-1111-4111-8111-111111111306",
	strictMissFreshTerminal:     "11111111-1111-4111-8111-111111111307",
}
