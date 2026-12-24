package convswitch

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
)

func testMachineFallbackIntent(id string, now time.Time) Intent {
	source := ConversationSwitchItem{
		Machine:        "server",
		ConversationID: id,
		ExpectedEpoch:  1,
		Before:         models.ConversationExecution{Machine: "server", Launcher: "claude", PermissionMode: "default"},
	}
	evidence := ConversationSwitchMachineFallback{
		SourceMachine: "server",
		OfflineSince:  now.Add(-15 * time.Minute),
		History:       "h-" + id,
		TailSeq:       1,
	}
	return MachineIntent(source, []string{"backup-a"}, now, evidence)
}

func TestMachineFallbackRefusalsFollowOutageNotRateWindow(t *testing.T) {
	now := time.Now().UTC()
	intent := testMachineFallbackIntent("chat", now)
	batch := ConversationSwitchBatch{CreatedAt: now, MachineFallback: intent.machine}
	for _, name := range []string{"claude", "alternate", "transient"} {
		item := ConversationSwitchItem{Machine: "server", ConversationID: "chat", Target: models.ConversationExecution{Machine: "backup-a", Launcher: name}}
		reason := map[string]string{"claude": "preparation refused", "alternate": proto.TurnErrorNotLoggedIn, "transient": "machine failover conditions changed"}[name]
		item.record(HandoffReceipt(&db.ConversationSwitch{Phase: "rejected", Error: reason}, nil, nil))
		batch.Items = append(batch.Items, item)
	}
	state := ConversationSwitchState{Batches: []ConversationSwitchBatch{batch}}
	later := now.Add(8 * 24 * time.Hour)
	since := intent.machine.OfflineSince
	offline := func(string) (time.Time, bool) { return since, true }
	wake := func(string, string) { t.Fatal("refused item woke messages") }
	state.SettleMachineFallbacks(later, offline, wake)
	blocked := intent.RefusedLaunchers(state, "backup-a")
	if len(blocked) != 2 || !blocked["claude"].Equal(now) || !blocked["alternate"].Equal(now) {
		t.Fatalf("wrong exclusions: %v", blocked)
	}
	other := testMachineFallbackIntent("other", now)
	next := testMachineFallbackIntent("chat", later)
	if len(intent.RefusedLaunchers(state, "backup-b"))+len(other.RefusedLaunchers(state, "backup-a"))+len(next.RefusedLaunchers(state, "backup-a")) != 0 {
		t.Fatal("refusal leaked to another target, conversation or outage")
	}
	since = next.machine.OfflineSince
	if !state.SettleMachineFallbacks(later, offline, wake) || len(state.Batches) != 0 {
		t.Fatal("old outage was not pruned")
	}
}

func TestSwitchRejectedNoticeKey(t *testing.T) {
	conv := &db.LogicalConversation{MachineID: "server", SessionID: "chat"}
	outage := testMachineFallbackIntent("chat", time.Now()).machine
	request := LogicalSwitchRequest{MachineID: "backup-a", Launcher: "claude", MachineFallback: outage}
	key := func(operation, reason string) string {
		request.OperationID = operation
		raw, err := json.Marshal(request)
		if err != nil {
			t.Fatal(err)
		}
		return RejectionNoticeKey(conv, &db.ConversationSwitch{OperationID: operation, Request: raw}, reason)
	}
	first := key("first", "signed out")
	if first != key("retry", "signed out") || first == key("retry", "other") {
		t.Fatal("automatic notices must group by reason, not operation")
	}
	outage.OfflineSince = outage.OfflineSince.Add(time.Hour)
	if first == key("new", "signed out") {
		t.Fatal("new outage reused notice")
	}
	request.MachineFallback = nil
	if key("manual", "signed out") != "manual" || key("again", "signed out") != "again" {
		t.Fatal("manual notices must retain their operation IDs")
	}
}

func TestMachineFallbackRateLimitEnforceObserveAndWindowExpiry(t *testing.T) {
	ctx := t.Context()
	baseNow := time.Date(2026, 12, 19, 15, 0, 0, 0, time.UTC)

	newComp := func(t *testing.T) *Component {
		t.Helper()
		observer := batchObserver{observe: func(k OperationKey) Receipt {
			return k.Accepted(proto.SwitchHandoff)
		}}
		return New(chatHost{fakeHost{platformtest.NewBase(t)}, observer})
	}

	resolveOK := func(to *models.ConversationExecution) error {
		to.Launcher = "claude"
		return nil
	}

	// 1. Default (enforce) allows 3 failovers in a 10m window and rejects the 4th.
	t.Run("enforce default caps at 3 per 10m and recovers after window", func(t *testing.T) {
		t.Setenv(EnvMachineFallbackRateMode, "enforce")
		c := newComp(t)
		var state ConversationSwitchState
		for i := 1; i <= DefaultMachineFallbackMaxPerWindow; i++ {
			intent := testMachineFallbackIntent(fmt.Sprintf("conv-%d", i), baseNow.Add(time.Duration(i)*time.Second))
			if err := c.SubmitIntent(ctx, &state, intent, resolveOK); err != nil {
				t.Fatalf("failover #%d unexpectedly failed: %v", i, err)
			}
		}
		// 4th failover within the same 10m window must be rate-limited.
		err := c.SubmitIntent(ctx, &state, testMachineFallbackIntent("conv-4", baseNow.Add(2*time.Minute)), resolveOK)
		if !errors.Is(err, ErrMachineFallbackRateLimited) {
			t.Fatalf("4th failover err = %v, want ErrMachineFallbackRateLimited", err)
		}
		// Failed candidate resolution must not consume quota; once the 10m window passes, a new failover succeeds.
		afterWindow := baseNow.Add(DefaultMachineFallbackWindow + time.Minute)
		if err := c.SubmitIntent(ctx, &state, testMachineFallbackIntent("conv-5", afterWindow), resolveOK); err != nil {
			t.Fatalf("failover after window expiry failed: %v", err)
		}
	})

	// 2. Observe mode logs but allows failovers beyond the cap.
	t.Run("observe mode logs and allows above cap", func(t *testing.T) {
		t.Setenv(EnvMachineFallbackRateMode, "observe")
		c := newComp(t)
		var state ConversationSwitchState
		for i := 1; i <= DefaultMachineFallbackMaxPerWindow+2; i++ {
			intent := testMachineFallbackIntent(fmt.Sprintf("obs-%d", i), baseNow.Add(time.Duration(i)*time.Second))
			if err := c.SubmitIntent(ctx, &state, intent, resolveOK); err != nil {
				t.Fatalf("observe failover #%d failed: %v", i, err)
			}
		}
	})

	// 3. Concurrent storm: inflight reservation enforces cap across parallel SubmitIntent callers.
	t.Run("concurrent storm inflight cap", func(t *testing.T) {
		t.Setenv(EnvMachineFallbackRateMode, "enforce")
		c := newComp(t)
		entered := make(chan struct{}, 8)
		release := make(chan struct{})

		var admitted, limited atomic.Int32
		var wg sync.WaitGroup
		for i := 1; i <= 6; i++ {
			wg.Add(1)
			go func(idx int) {
				defer wg.Done()
				var state ConversationSwitchState
				err := c.SubmitIntent(ctx, &state, testMachineFallbackIntent(fmt.Sprintf("conc-%d", idx), baseNow), func(to *models.ConversationExecution) error {
					entered <- struct{}{}
					<-release
					to.Launcher = "claude"
					return nil
				})
				if errors.Is(err, ErrMachineFallbackRateLimited) {
					limited.Add(1)
				} else if err == nil {
					admitted.Add(1)
				} else {
					t.Errorf("conc-%d unexpected err: %v", idx, err)
				}
			}(i)
		}

		for range DefaultMachineFallbackMaxPerWindow {
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("expected 3 concurrent failovers to enter resolver")
			}
		}
		close(release)
		wg.Wait()

		if admitted.Load() != DefaultMachineFallbackMaxPerWindow || limited.Load() != 3 {
			t.Fatalf("concurrent storm admitted=%d limited=%d, want 3/3", admitted.Load(), limited.Load())
		}
	})

	// 4. [P2-4] Stale snapshot race at Submit: two callers sharing a stale snapshot at (limit-1)
	// must NOT both commit; c.update re-checks persisted state under the settings lock.
	t.Run("stale snapshot Submit rechecks under update lock", func(t *testing.T) {
		t.Setenv(EnvMachineFallbackRateMode, "enforce")
		c := newComp(t)
		var state ConversationSwitchState
		for i := 1; i < DefaultMachineFallbackMaxPerWindow; i++ {
			if err := c.SubmitIntent(ctx, &state, testMachineFallbackIntent(fmt.Sprintf("seed-%d", i), baseNow.Add(time.Duration(i)*time.Second)), resolveOK); err != nil {
				t.Fatalf("seed #%d: %v", i, err)
			}
		}
		staleA := state
		staleB := state
		makeBatch := func(id string) ConversationSwitchBatch {
			return ConversationSwitchBatch{
				ID:        id,
				CreatedAt: baseNow.Add(time.Minute),
				Items: []ConversationSwitchItem{{
					Machine: "server", ConversationID: id, ExpectedEpoch: 1,
					Before:      models.ConversationExecution{Machine: "server", Launcher: "claude"},
					Target:      models.ConversationExecution{Machine: "backup-a", Launcher: "claude"},
					OperationID: "op-" + id, Outcome: Queued,
				}},
				MachineFallback: &ConversationSwitchMachineFallback{SourceMachine: "server", TargetMachine: "backup-a"},
			}
		}
		if err := c.Submit(ctx, &staleA, makeBatch("batch-a")); err != nil {
			t.Fatalf("batch-a at limit-1 should succeed: %v", err)
		}
		if err := c.Submit(ctx, &staleB, makeBatch("batch-b")); !errors.Is(err, ErrMachineFallbackRateLimited) {
			t.Fatalf("stale-snapshot batch-b err = %v, want ErrMachineFallbackRateLimited", err)
		}
	})
}
