package rolepipeline

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type asyncDeliveryHost struct {
	*recoveryFixture
	store *testCASStore
	now   time.Time
}

func (h *asyncDeliveryHost) RedispatchWithKey(ctx context.Context, _ string, _ *assistantwire.RolePipeline, key string, _ time.Time) error {
	h.mu.Lock()
	h.redispatch++
	h.redispatchKeys = append(h.redispatchKeys, key)
	h.mu.Unlock()
	cur, _ := h.store.load()
	next := Clone(cur)
	next.State = assistantwire.RolePipelineRunning
	next.Delivery = &assistantwire.RoleStageDelivery{
		PriorState: assistantwire.RolePipelineRunning,
		Key:        proto.StartIdempotencyKey(key),
		Target:     assistantwire.RolePipelineStageSession{StageIndex: next.Current, MachineID: "box"},
	}
	_, err := h.store.save(next, cur.Revision, h.now)
	return err
}

func TestRecoverAsyncDeliveryReturnsOKWithout409(t *testing.T) {
	ctx, now := t.Context(), time.Now().UTC().Add(time.Minute)
	p := stoppedStagePipeline(t, now)
	p.State = assistantwire.RolePipelineNeedsUser

	store := newTestCASStore(p)
	h := &asyncDeliveryHost{
		recoveryFixture: &recoveryFixture{
			testCASStore: store,
			lang:         "en",
			facts:        TaskFacts{Lang: "en"},
		},
		store: store,
		now:   now,
	}

	in := assistantwire.RolePipelineRecoverRequest{
		Action:         assistantwire.RolePipelineRecoveryActionRetryStage,
		IdempotencyKey: "async-start-1",
	}
	saved, replayed, err := Recover(ctx, h, "t1", in, now)
	if err != nil {
		t.Fatalf("async StartWorkerAsync dispatch returned error (want 200 OK): %v", err)
	}
	if replayed {
		t.Fatal("first async dispatch reported replayed=true")
	}
	if saved == nil || saved.Delivery == nil || string(saved.Delivery.Key) == "" {
		t.Fatalf("expected active Delivery claim in returned doc, got %+v", saved)
	}
	if !saved.RecoveryOps[0].Pending || !saved.RecoveryOps[0].ClaimedAt.IsZero() {
		t.Fatalf("expected pending recovery op with released lease awaiting FinishDelivery, got %+v", saved.RecoveryOps[0])
	}

	// Simulate FinishDelivery completion followed by ReconcileRecovery settlement.
	cur, _ := store.load()
	done := Clone(cur)
	done.RecoveryOps[0].DeliveredAt = now.Add(time.Second)
	done.RecoveryOps[0].DeliveredSession = "s_new"
	done.Delivery = nil
	BindStageSession(done, assistantwire.RolePipelineStageSession{StageIndex: done.Current, MachineID: "box", SessionID: "s_new", At: now.Add(time.Second)}, now.Add(time.Second))
	if _, err := store.save(done, cur.Revision, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := ReconcileRecovery(ctx, h, "t1", now.Add(2*time.Second)); err != nil {
		t.Fatalf("ReconcileRecovery after FinishDelivery: %v", err)
	}
	final, _ := store.load()
	if HasPendingRecovery(final) {
		t.Fatalf("expected recovery op settled after FinishDelivery+ReconcileRecovery, got %+v", final.RecoveryOps)
	}
}

func TestRecoverUnblockTakesBackPendingAndActiveSupervisorHandoff(t *testing.T) {
	ctx, now := t.Context(), time.Now().UTC().Add(time.Minute)
	for _, notified := range []bool{false, true} {
		p := stoppedStagePipeline(t, now)
		p.State = assistantwire.RolePipelineRunning
		p.HandedOffToSupervisor = true
		p.Supervisor = "sup-1"
		p.HandoffNote = "waiting supervisor"
		if notified {
			p.HandoffNotifiedAt = now.Add(-time.Minute)
		}
		p.RecoveryOps = []assistantwire.RolePipelineRecoveryOp{{
			Key:          "manual-handoff-1",
			Action:       assistantwire.RolePipelineRecoveryActionHandoffSupervisor,
			DocCreatedAt: p.CreatedAt,
			Pending:      true,
			Supervisor:   "sup-1",
			EffectKey:    "eff-handoff-1",
		}}
		action := assistantwire.RolePipelineRecoveryActionRetryStage
		if !notified {
			action = assistantwire.RolePipelineRecoveryActionUnblock
		}
		h := &recoveryFixture{
			testCASStore: newTestCASStore(p),
			lang:         "en",
			facts:        TaskFacts{Lang: "en", SupervisorSession: "sup-1"},
		}
		saved, _, err := Recover(ctx, h, "t1", assistantwire.RolePipelineRecoverRequest{
			Action:         action,
			IdempotencyKey: "takeback-1",
		}, now)
		if err != nil {
			t.Fatalf("notified=%v action=%s failed: %v", notified, action, err)
		}
		if saved.HandedOffToSupervisor || saved.Supervisor != "" || !saved.HandoffNotifiedAt.IsZero() {
			t.Fatalf("notified=%v did not clear supervisor handoff: %+v", notified, saved)
		}
		if saved.RecoveryOps[0].Pending {
			t.Fatalf("notified=%v left pending handoff op: %+v", notified, saved.RecoveryOps[0])
		}
		if redispatch, _, _, _, _ := h.counts(); redispatch != 1 {
			t.Fatalf("notified=%v redispatch=%d, want 1", notified, redispatch)
		}
	}
}

func TestRecoverManualHandoffNotifyFailureRollsBackHalfHandedOffState(t *testing.T) {
	ctx, now := t.Context(), time.Now().UTC().Add(time.Minute)
	p := stoppedStagePipeline(t, now)
	p.State = assistantwire.RolePipelineRunning
	h := &recoveryFixture{
		testCASStore: newTestCASStore(p),
		lang:         "en",
		facts:        TaskFacts{Lang: "en", SupervisorSession: "sup-1"},
		notifyErr:    ErrSupervisorNotify,
	}
	_, _, err := Recover(ctx, h, "t1", assistantwire.RolePipelineRecoverRequest{
		Action:         assistantwire.RolePipelineRecoveryActionHandoffSupervisor,
		IdempotencyKey: "manual-fail-1",
	}, now)
	if err == nil {
		t.Fatal("expected supervisor notify failure")
	}
	cur, _ := h.load()
	if cur.HandedOffToSupervisor || cur.Supervisor != "" {
		t.Fatalf("manual notify failure left pipeline stranded handed off: %+v", cur)
	}
	if len(cur.RecoveryOps) != 1 || cur.RecoveryOps[0].Pending || !cur.RecoveryOps[0].Stale {
		t.Fatalf("expected failed manual handoff op retired as stale, got %+v", cur.RecoveryOps)
	}
}

func TestRecoverUnblockAdvancesExhaustedReworkBudget(t *testing.T) {
	ctx, now := t.Context(), time.Now().UTC().Add(time.Minute)
	p := testPipeline(t, 1)
	head := "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	p.Current = 2
	p.ReworkRounds = 1
	p.StageHeads = []string{"", head}
	p.Attempts = []assistantwire.RolePipelineAttempt{
		{StageIndex: 1, Kind: assistantwire.RoleReceiptDone, Accepted: true, Head: head, Round: 1},
		{StageIndex: 2, Kind: assistantwire.RoleReceiptDone, Accepted: true, Verdict: assistantwire.RoleVerdictChanges, Findings: []string{"fix null check"}, Head: head, Reason: "rework budget exhausted", Round: 2},
	}
	p.State = assistantwire.RolePipelineNeedsUser

	h := &recoveryFixture{testCASStore: newTestCASStore(p), lang: "en", facts: TaskFacts{Lang: "en"}}
	saved, _, err := Recover(ctx, h, "t1", assistantwire.RolePipelineRecoverRequest{
		Action:         assistantwire.RolePipelineRecoveryActionUnblock,
		IdempotencyKey: "resume-rework-1",
	}, now)
	if err != nil {
		t.Fatalf("unblock on exhausted rework budget failed: %v", err)
	}
	if saved.Current != 1 || saved.State != assistantwire.RolePipelineStateRework || saved.ReworkRounds != 2 || saved.MaxReworkRounds != 2 {
		t.Fatalf("unexpected pipeline after rework unblock: current=%d state=%s rounds=%d/%d", saved.Current, saved.State, saved.ReworkRounds, saved.MaxReworkRounds)
	}
}

func TestPollPendingTodoIsolatesFactsOfAndTriggersRecoveryOnClosedTodo(t *testing.T) {
	ctx, now := t.Context(), time.Now().UTC().Add(time.Minute)
	openDoc := stoppedStagePipeline(t, now)
	closedDoc := stoppedStagePipeline(t, now)
	closedDoc.TodoID = "t_closed"
	closedDoc.State = assistantwire.RolePipelineRunning

	pending := Outstanding(map[string]*assistantwire.RolePipeline{
		"t1":       openDoc,
		"t_closed": closedDoc,
	})
	var inBatch atomic.Bool
	inBatch.Store(true)
	var closedRecovered atomic.Bool
	var factsCalls atomic.Int32

	PollPendingTodo(ctx, nil, pending, now,
		func(id string) (string, bool) { return id, true },
		func(id string) TaskFacts {
			factsCalls.Add(1)
			if !inBatch.Load() {
				t.Errorf("factsOf(%s) ran synchronously outside poll worker", id)
			}
			if id == "t_closed" {
				return TaskFacts{Closed: true}
			}
			return TaskFacts{}
		},
		func(context.Context, string, string, *assistantwire.RolePipeline, time.Time) error { return nil },
		func(_ context.Context, id string, _ time.Time) error {
			if id == "t_closed" {
				closedRecovered.Store(true)
			}
			return nil
		},
		func(string, ...any) {})
	inBatch.Store(false)

	if factsCalls.Load() != 2 {
		t.Fatalf("factsCalls=%d, want 2", factsCalls.Load())
	}
	if !closedRecovered.Load() {
		t.Fatal("expected reconcileRecovery to run for non-terminal pipeline whose todo is closed")
	}
	_ = slices.Contains([]string{}, "")
}
