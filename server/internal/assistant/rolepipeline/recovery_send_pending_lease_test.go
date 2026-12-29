package rolepipeline

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"pgregory.net/rapid"
)

type sendPendingRaceHost struct {
	*recoveryFixture
	onLoad func(cur *assistantwire.RolePipeline)
}

func (h *sendPendingRaceHost) Load(ctx context.Context, todoID string) (*assistantwire.RolePipeline, error) {
	cur, err := h.recoveryFixture.Load(ctx, todoID)
	if err == nil && cur != nil && h.onLoad != nil {
		h.onLoad(cur)
	}
	return cur, err
}

type keyedSendPendingHost struct {
	*recoveryFixture
	redispatchFn func(ctx context.Context, todoID string, p *assistantwire.RolePipeline, key string, now time.Time) error
}

func (h *keyedSendPendingHost) RedispatchWithKey(ctx context.Context, todoID string, p *assistantwire.RolePipeline, key string, now time.Time) error {
	return h.redispatchFn(ctx, todoID, p, key, now)
}

func newLiveSendPendingRecoveryFixture(t *testing.T, now time.Time) (*testCASStore, *assistantwire.RolePipeline, assistantwire.RolePipelineRecoveryOp) {
	t.Helper()
	p := stoppedStagePipeline(t, now)
	p.State = assistantwire.RolePipelineNeedsUser
	pendingAction(t, p, assistantwire.RolePipelineRecoveryActionRetryStage, TaskFacts{Lang: "en"}, now)
	op := &p.RecoveryOps[0]
	op.ClaimedAt = now
	op.ClaimUntil = now.Add(recoveryClaimLease)

	store := newTestCASStore(p)
	dh := &deliveryFixture{testCASStore: store}
	ss, ok := StageSessionFor(p, p.Current)
	if !ok {
		t.Fatal("expected bound stage session")
	}
	claimed, err := ClaimDeliveryWithKey(t.Context(), dh, p, ss, "", op.EffectKey, now)
	if err != nil {
		t.Fatalf("ClaimDeliveryWithKey: %v", err)
	}
	if claimed.Delivery == nil || !claimed.Delivery.SendPending {
		t.Fatalf("expected SendPending delivery claim, got %+v", claimed.Delivery)
	}
	return store, claimed, claimed.RecoveryOps[0]
}

func TestReconcilePreservesLiveRecoverySendPendingLease(t *testing.T) {
	t.Run("reconcile_delivery_preserves_live_lease", func(t *testing.T) {
		ctx, now := t.Context(), time.Now().UTC()
		store, claimed, _ := newLiveSendPendingRecoveryFixture(t, now)
		dh := &deliveryFixture{testCASStore: store}
		var sends atomic.Int32
		dh.call = func(method string, _ any, out any) error {
			if method == assistantwire.DeviceSessionSend {
				sends.Add(1)
				if reply, ok := out.(*struct {
					OK     bool `json:"ok"`
					Queued bool `json:"queued"`
					Waits  bool `json:"waits_on_computer"`
				}); ok {
					reply.OK = true
				}
			}
			return nil
		}

		// Periodic sweep runs while the recovery claim lease is still live.
		if err := ReconcileDelivery(ctx, dh, Clone(claimed), now.Add(5*time.Second)); err != nil {
			t.Fatalf("ReconcileDelivery err = %v", err)
		}
		afterSweep, _ := store.load()
		if afterSweep.Delivery == nil || !afterSweep.Delivery.SendPending {
			t.Fatalf("ReconcileDelivery wiped live-leased SendPending delivery: %+v", afterSweep.Delivery)
		}
		if afterSweep.RecoveryOps[0].DeliveryTarget == nil {
			t.Fatalf("ReconcileDelivery cleared live-leased DeliveryTarget: %+v", afterSweep.RecoveryOps[0])
		}

		// The live owner proceeds to SendClaimedStage and must succeed cleanly.
		if err := SendClaimedStage(ctx, dh, claimed.Delivery, "retry prompt", func(error) bool { return false }); err != nil {
			t.Fatalf("SendClaimedStage after live-lease sweep failed: %v", err)
		}
		if sends.Load() != 1 {
			t.Fatalf("sends = %d, want 1", sends.Load())
		}
	})

	t.Run("reconcile_recovery_preserves_live_lease", func(t *testing.T) {
		ctx, now := t.Context(), time.Now().UTC()
		store, _, _ := newLiveSendPendingRecoveryFixture(t, now)
		rh := &recoveryFixture{testCASStore: store, lang: "en", facts: TaskFacts{Lang: "en"}}

		if err := ReconcileRecovery(ctx, rh, "t1", now.Add(5*time.Second)); err != nil {
			t.Fatalf("ReconcileRecovery err = %v", err)
		}
		afterSweep, _ := store.load()
		if afterSweep.Delivery == nil || !afterSweep.Delivery.SendPending {
			t.Fatalf("ReconcileRecovery wiped live-leased SendPending delivery: %+v", afterSweep.Delivery)
		}
		if afterSweep.RecoveryOps[0].DeliveryTarget == nil {
			t.Fatalf("ReconcileRecovery cleared live-leased DeliveryTarget: %+v", afterSweep.RecoveryOps[0])
		}
		if redispatch, _, _, _, _ := rh.counts(); redispatch != 0 {
			t.Fatalf("ReconcileRecovery redispatched during live lease: count=%d", redispatch)
		}
	})

	t.Run("live_recover_survives_concurrent_periodic_sweep_during_send_pending", func(t *testing.T) {
		ctx, now := t.Context(), time.Now().UTC()
		p := stoppedStagePipeline(t, now)
		p.State = assistantwire.RolePipelineNeedsUser
		store := newTestCASStore(p)

		dh := &deliveryFixture{testCASStore: store}
		var sends atomic.Int32
		dh.call = func(method string, _ any, out any) error {
			if method == assistantwire.DeviceSessionSend {
				sends.Add(1)
				if reply, ok := out.(*struct {
					OK     bool `json:"ok"`
					Queued bool `json:"queued"`
					Waits  bool `json:"waits_on_computer"`
				}); ok {
					reply.OK = true
				}
			}
			return nil
		}

		claimedPending := make(chan struct{})
		sweepDone := make(chan struct{})
		rh := &keyedSendPendingHost{
			recoveryFixture: &recoveryFixture{testCASStore: store, lang: "en", facts: TaskFacts{Lang: "en"}},
			redispatchFn: func(rctx context.Context, _ string, cur *assistantwire.RolePipeline, key string, at time.Time) error {
				ss, _ := StageSessionFor(cur, cur.Current)
				claimed, err := ClaimDeliveryWithKey(rctx, dh, cur, ss, "", key, at)
				if err != nil {
					return err
				}
				close(claimedPending)
				<-sweepDone
				return SendClaimedStage(rctx, dh, claimed.Delivery, "retry prompt", func(error) bool { return false })
			},
		}

		var recoverErr error
		var wg sync.WaitGroup
		wg.Go(func() {
			_, _, recoverErr = Recover(ctx, rh, "t1", assistantwire.RolePipelineRecoverRequest{
				Action:         assistantwire.RolePipelineRecoveryActionRetryStage,
				IdempotencyKey: "live-send-pending",
			}, now)
		})

		<-claimedPending
		snap, _ := store.load()
		if err := ReconcileDelivery(ctx, dh, Clone(snap), now.Add(5*time.Second)); err != nil {
			t.Errorf("ReconcileDelivery err = %v", err)
		}
		if err := ReconcileRecovery(ctx, &recoveryFixture{testCASStore: store, lang: "en", facts: TaskFacts{Lang: "en"}}, "t1", now.Add(5*time.Second)); err != nil {
			t.Errorf("ReconcileRecovery err = %v", err)
		}
		close(sweepDone)
		wg.Wait()

		if recoverErr != nil {
			t.Fatalf("live Recover failed after periodic sweep during SendPending: %v", recoverErr)
		}
		if sends.Load() != 1 {
			t.Fatalf("sends = %d, want 1", sends.Load())
		}
		final, _ := store.load()
		if final.Delivery != nil || final.RecoveryOps[0].Pending || final.RecoveryOps[0].DeliveredAt.IsZero() {
			t.Fatalf("unexpected final state: delivery=%+v op=%+v", final.Delivery, final.RecoveryOps[0])
		}
	})

	t.Run("reconcile_recovery_does_not_reclaim_after_concurrent_send_pending_commit", func(t *testing.T) {
		ctx, now := t.Context(), time.Now().UTC()
		store, _, _ := newLiveSendPendingRecoveryFixture(t, now)
		base := &recoveryFixture{testCASStore: store, lang: "en", facts: TaskFacts{Lang: "en"}}

		// First Load returns the SendPending=true snapshot; right before resetUnsubmittedRecoveryDelivery's
		// Load, simulate the original goroutine committing SendPending=false concurrently.
		var loads atomic.Int32
		raced := &sendPendingRaceHost{
			recoveryFixture: base,
			onLoad: func(_ *assistantwire.RolePipeline) {
				if loads.Add(1) == 1 {
					store.mu.Lock()
					store.doc.Delivery.SendPending = false
					store.rev++
					store.doc.Revision = store.rev
					store.mu.Unlock()
				}
			},
		}

		// Lease has expired, so ReconcileRecovery attempts resetUnsubmittedRecoveryDelivery.
		if err := ReconcileRecovery(ctx, raced, "t1", now.Add(recoveryClaimLease+time.Second)); err != nil {
			t.Fatalf("ReconcileRecovery after concurrent SendPending=false commit returned error: %v", err)
		}
		after, _ := store.load()
		if after.Delivery == nil || after.Delivery.SendPending {
			t.Fatalf("committed delivery was lost or mutated: %+v", after.Delivery)
		}
		if !after.RecoveryOps[0].Pending || after.RecoveryOps[0].Stale {
			t.Fatalf("committed recovery op should remain pending until delivery settles: %+v", after.RecoveryOps[0])
		}
		if after.RecoveryOps[0].ClaimedAt.IsZero() {
			t.Fatalf("ReconcileRecovery spuriously cleared recovery op claim after concurrent commit: %+v", after.RecoveryOps[0])
		}
	})

	t.Run("expired_lease_send_pending_still_recovers", func(t *testing.T) {
		ctx, now := t.Context(), time.Now().UTC()
		store, _, _ := newLiveSendPendingRecoveryFixture(t, now)
		rh := &recoveryFixture{testCASStore: store, lang: "en", facts: TaskFacts{Lang: "en"}}

		expiredAt := now.Add(recoveryClaimLease + time.Second)
		if err := ReconcileRecovery(ctx, rh, "t1", expiredAt); err != nil {
			t.Fatalf("ReconcileRecovery on expired lease err = %v", err)
		}
		if redispatch, _, _, _, _ := rh.counts(); redispatch != 1 {
			t.Fatalf("expired SendPending did not redispatch once: count=%d", redispatch)
		}
		done, _ := store.load()
		if done.Delivery != nil || done.RecoveryOps[0].Pending {
			t.Fatalf("expired SendPending did not complete cleanly: delivery=%+v op=%+v", done.Delivery, done.RecoveryOps[0])
		}
	})
}

func TestRapidRecoverySendPendingLeaseProperty(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		ctx := t.Context()
		now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
		leaseAgeSec := rapid.IntRange(0, 90).Draw(rt, "lease_age_sec")
		sweepAt := now.Add(time.Duration(leaseAgeSec) * time.Second)
		settledState := rapid.Bool().Draw(rt, "settled")
		useDeliverySweep := rapid.Bool().Draw(rt, "use_delivery_sweep")
		concurrentCommit := rapid.Bool().Draw(rt, "concurrent_commit")

		p := stoppedStagePipeline(t, now)
		p.State = assistantwire.RolePipelineNeedsUser
		pendingAction(t, p, assistantwire.RolePipelineRecoveryActionRetryStage, TaskFacts{Lang: "en"}, now)
		op := &p.RecoveryOps[0]
		op.ClaimedAt = now
		op.ClaimUntil = now.Add(recoveryClaimLease)

		store := newTestCASStore(p)
		dh := &deliveryFixture{testCASStore: store}
		ss, _ := StageSessionFor(p, p.Current)
		claimed, err := ClaimDeliveryWithKey(ctx, dh, p, ss, "", op.EffectKey, now)
		if err != nil {
			rt.Fatalf("ClaimDeliveryWithKey: %v", err)
		}
		if settledState {
			store.mu.Lock()
			store.doc.State = assistantwire.RolePipelineCancelled
			store.doc.ClosedReason = assistantwire.RolePipelineClosedTaskCancelled
			store.rev++
			store.doc.Revision = store.rev
			claimed = Clone(&store.doc)
			store.mu.Unlock()
		}

		leaseLive := sweepAt.Before(op.ClaimUntil)

		if useDeliverySweep {
			if err := ReconcileDelivery(ctx, dh, Clone(claimed), sweepAt); err != nil {
				rt.Fatalf("ReconcileDelivery err = %v", err)
			}
			after, _ := store.load()
			if leaseLive && !settledState {
				if after.Delivery == nil || !after.Delivery.SendPending || after.RecoveryOps[0].DeliveryTarget == nil {
					rt.Fatalf("ReconcileDelivery stripped active live-leased SendPending (age=%ds): delivery=%+v op=%+v",
						leaseAgeSec, after.Delivery, after.RecoveryOps[0])
				}
			} else {
				if after.Delivery != nil || after.RecoveryOps[0].DeliveryTarget != nil {
					rt.Fatalf("ReconcileDelivery failed to reset expired/settled SendPending (age=%ds settled=%v): delivery=%+v",
						leaseAgeSec, settledState, after.Delivery)
				}
			}
			return
		}

		if settledState {
			return
		}
		base := &recoveryFixture{testCASStore: store, lang: "en", facts: TaskFacts{Lang: "en"}}
		var host RecoverHost = base
		if concurrentCommit {
			var loads atomic.Int32
			host = &sendPendingRaceHost{
				recoveryFixture: base,
				onLoad: func(_ *assistantwire.RolePipeline) {
					if loads.Add(1) == 1 {
						store.mu.Lock()
						if store.doc.Delivery != nil {
							store.doc.Delivery.SendPending = false
							store.rev++
							store.doc.Revision = store.rev
						}
						store.mu.Unlock()
					}
				},
			}
		}
		err = ReconcileRecovery(ctx, host, "t1", sweepAt)
		after, _ := store.load()
		if leaseLive {
			if err != nil {
				rt.Fatalf("ReconcileRecovery err during live lease (age=%ds): %v", leaseAgeSec, err)
			}
			if after.Delivery == nil {
				rt.Fatalf("ReconcileRecovery stripped live-leased delivery (age=%ds)", leaseAgeSec)
			}
			if redispatch, _, _, _, _ := base.counts(); redispatch != 0 {
				rt.Fatalf("ReconcileRecovery redispatched during live lease (age=%ds): %d", leaseAgeSec, redispatch)
			}
		} else if concurrentCommit {
			if err != nil {
				rt.Fatalf("ReconcileRecovery err after concurrent SendPending=false commit: %v", err)
			}
			if after.Delivery == nil || after.Delivery.SendPending {
				rt.Fatalf("concurrent committed delivery altered: %+v", after.Delivery)
			}
			if redispatch, _, _, _, _ := base.counts(); redispatch != 0 {
				rt.Fatalf("ReconcileRecovery redispatched after concurrent commit: %d", redispatch)
			}
		} else {
			if err != nil {
				rt.Fatalf("ReconcileRecovery err on expired lease (age=%ds): %v", leaseAgeSec, err)
			}
			if after.Delivery != nil || after.RecoveryOps[0].Pending {
				rt.Fatalf("expired lease not recovered cleanly: delivery=%+v op=%+v", after.Delivery, after.RecoveryOps[0])
			}
		}
	})
}
