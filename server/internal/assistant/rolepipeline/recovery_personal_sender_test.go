package rolepipeline

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

type senderSettlingHost struct {
	*recoveryFixture
	settle func(key string) error
}

func (h *senderSettlingHost) RedispatchWithKey(ctx context.Context, todoID string, p *assistantwire.RolePipeline, key string, now time.Time) error {
	if err := h.recoveryFixture.RedispatchWithKey(ctx, todoID, p, key, now); err != nil {
		return err
	}
	if h.settle != nil {
		return h.settle(key)
	}
	return nil
}

func personalRecoverySetup(t *testing.T, now time.Time) (*assistantwire.RolePipeline, *senderSettlingHost) {
	t.Helper()
	p := newPersonalStagePipeline(t)
	p.State = assistantwire.RolePipelineNeedsUser
	p.StageSessions = []assistantwire.RolePipelineStageSession{{StageIndex: 0, MachineID: "box", SessionID: "s1", At: now}}
	p.Revision = 0
	base := &recoveryFixture{testCASStore: newTestCASStore(p), lang: "en", facts: TaskFacts{Lang: "en"}}
	return p, &senderSettlingHost{recoveryFixture: base}
}

func mutatePersonalRecovery(h *senderSettlingHost, key string, now time.Time, mutate func(*assistantwire.RolePipelineRecoveryOp)) error {
	cur, err := h.load()
	if err != nil {
		return err
	}
	next := Clone(cur)
	found := false
	for i := range next.RecoveryOps {
		op := &next.RecoveryOps[i]
		if op.EffectKey != key {
			continue
		}
		mutate(op)
		found = true
		break
	}
	if !found {
		return errRecoveryStale
	}
	_, err = h.save(next, cur.Revision, now)
	return err
}

func settlePersonalRecovery(h *senderSettlingHost, key string, now time.Time) error {
	return mutatePersonalRecovery(h, key, now, func(op *assistantwire.RolePipelineRecoveryOp) {
		op.DeliveredAt, op.DeliveredSession = now, "chat"
		op.Pending, op.CompletedAt = false, now
		op.ClaimedAt, op.ClaimUntil = time.Time{}, time.Time{}
	})
}

func TestRecoverAcceptsPersonalSenderSettlement(t *testing.T) {
	for _, action := range []assistantwire.RolePipelineRecoveryAction{
		assistantwire.RolePipelineRecoveryActionRetryStage,
		assistantwire.RolePipelineRecoveryActionUnblock,
	} {
		t.Run(string(action), func(t *testing.T) {
			now := time.Now().UTC()
			_, h := personalRecoverySetup(t, now)
			var settledKey string
			h.settle = func(key string) error {
				settledKey = key
				return settlePersonalRecovery(h, key, now)
			}
			in := assistantwire.RolePipelineRecoverRequest{Action: action, IdempotencyKey: "recover-settled"}
			saved, replayed, err := Recover(t.Context(), h, "todo-personal-lease", in, now)
			if err != nil || replayed || saved == nil {
				t.Fatalf("sync recover after sender settlement: saved=%v replayed=%v err=%v", saved != nil, replayed, err)
			}
			got, _ := h.load()
			idx := findRecoveryOp(got, "recover-settled")
			if idx < 0 {
				t.Fatalf("recovery op missing: %+v", got.RecoveryOps)
			}
			op := got.RecoveryOps[idx]
			if op.Pending || op.Stale || op.CompletedAt.IsZero() || op.DeliveredAt.IsZero() ||
				op.DeliveredSession != "chat" || op.EffectKey != settledKey {
				t.Fatalf("settled recovery op = %+v key=%q", op, settledKey)
			}
			replay, replayed, err := Recover(t.Context(), h, "todo-personal-lease", in, now.Add(time.Second))
			if err != nil || !replayed || replay == nil {
				t.Fatalf("same-key replay: replayed=%v err=%v", replayed, err)
			}
			if redispatch, _, _, _, _ := h.counts(); redispatch != 1 {
				t.Fatalf("redispatch count = %d, want 1", redispatch)
			}
		})
	}
}

func TestCompleteRecoveryOpDoesNotSwallowStaleOrReplacedConflicts(t *testing.T) {
	for _, action := range []assistantwire.RolePipelineRecoveryAction{
		assistantwire.RolePipelineRecoveryActionRetryStage,
		assistantwire.RolePipelineRecoveryActionUnblock,
	} {
		cases := []struct {
			name   string
			mutate func(*assistantwire.RolePipelineRecoveryOp, time.Time)
		}{
			{"stale", func(op *assistantwire.RolePipelineRecoveryOp, now time.Time) {
				op.DeliveredAt, op.DeliveredSession = now, "chat"
				op.Pending, op.Stale, op.CompletedAt = false, true, now
				op.ClaimedAt, op.ClaimUntil = time.Time{}, time.Time{}
			}},
			{"unconfirmed", func(op *assistantwire.RolePipelineRecoveryOp, now time.Time) {
				op.Pending, op.CompletedAt = false, now
				op.ClaimedAt, op.ClaimUntil = time.Time{}, time.Time{}
			}},
			{"replaced", func(op *assistantwire.RolePipelineRecoveryOp, now time.Time) {
				op.DeliveredAt, op.DeliveredSession = now, "chat"
				op.Pending, op.CompletedAt = false, now
				op.At = op.At.Add(time.Second)
				op.ClaimedAt, op.ClaimUntil = time.Time{}, time.Time{}
			}},
			{"reclaimed", func(op *assistantwire.RolePipelineRecoveryOp, now time.Time) {
				op.ClaimedAt, op.ClaimUntil = now.Add(time.Minute), now.Add(2*time.Minute)
			}},
		}
		for _, tc := range cases {
			t.Run(string(action)+"/"+tc.name, func(t *testing.T) {
				now := time.Now().UTC()
				_, h := personalRecoverySetup(t, now)
				h.settle = func(key string) error {
					return mutatePersonalRecovery(h, key, now, func(op *assistantwire.RolePipelineRecoveryOp) {
						tc.mutate(op, now)
					})
				}
				_, _, err := Recover(t.Context(), h, "todo-personal-lease", assistantwire.RolePipelineRecoverRequest{
					Action: action, IdempotencyKey: "conflict-" + tc.name,
				}, now)
				if !errors.Is(err, ErrConflict) {
					t.Fatalf("%s sender settlement was swallowed: err=%v", tc.name, err)
				}
			})
		}
	}
}

func TestRecoverConcurrentWithPersonalSenderSettlement(t *testing.T) {
	ctx, now := context.Background(), time.Now().UTC()
	_, h := personalRecoverySetup(t, now)
	var once sync.Once
	h.settle = func(key string) error {
		var err error
		once.Do(func() { err = settlePersonalRecovery(h, key, now) })
		return err
	}
	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Go(func() {
			_, _, errs[i] = Recover(ctx, h, "todo-personal-lease", assistantwire.RolePipelineRecoverRequest{
				Action: assistantwire.RolePipelineRecoveryActionRetryStage, IdempotencyKey: "concurrent-settled",
			}, now)
		})
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Fatalf("caller %d: %v", i, err)
		}
	}
	if redispatch, _, _, _, _ := h.counts(); redispatch != 1 {
		t.Fatalf("redispatch count = %d, want 1", redispatch)
	}
	got, _ := h.load()
	idx := findRecoveryOp(got, "concurrent-settled")
	if idx < 0 || got.RecoveryOps[idx].Pending || got.RecoveryOps[idx].Stale || got.RecoveryOps[idx].CompletedAt.IsZero() {
		t.Fatalf("final recovery op = %+v", got.RecoveryOps)
	}
}
