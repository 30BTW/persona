package codexq

import (
	"context"
	"encoding/json"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/screen"
)

func strPtr(s string) *string { return &s }

func sampleNativeIx(at time.Time) proto.Interaction {
	return proto.Interaction{
		ID:                    "cxq_1",
		MachineID:             "mac-a",
		SessionID:             "s1",
		Kind:                  proto.IxQuestion,
		Agent:                 "codex",
		ToolName:              "request_user_input_async",
		ToolUseID:             "call-1",
		CanQueueAnswer:        true,
		CanAnswerWorking:      true,
		CanInterruptAnswer:    true,
		NativeQuestionIndices: []int{0},
		Questions:             []proto.Question{{Question: "Color?"}},
		CreatedAt:             at,
		ExpiresAt:             at.Add(time.Hour),
	}
}

func TestEvaluateResultAndInterruptAuthorization(t *testing.T) {
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	ix := sampleNativeIx(at)
	intent := &db.CodexQuestionIntent{
		Resolution: proto.Resolution{Answers: map[string]string{"Color?": "Blue"}},
		By:         "owner",
		At:         at.Add(time.Second),
	}

	// Matching answer attributes to intent.By.
	out, ok := EvaluateResult(ix, intent, []proto.CodexQuestionFact{{
		SessionID: "s1", CallID: "call-1", Index: 0, CreatedAt: at, Answer: strPtr("Blue"),
	}})
	if !ok || out.Status != "resolved" || out.By != "owner" || out.Res.Answers["Color?"] != "Blue" {
		t.Fatalf("matching intent: ok=%v out=%+v", ok, out)
	}

	// Different answer attributes to EndedByTerminal.
	out, ok = EvaluateResult(ix, intent, []proto.CodexQuestionFact{{
		SessionID: "s1", CallID: "call-1", Index: 0, CreatedAt: at, Answer: strPtr("Green"),
	}})
	if !ok || out.Status != "resolved" || out.By != db.EndedByTerminal || out.Res.Answers["Color?"] != "Green" {
		t.Fatalf("different choice: ok=%v out=%+v", ok, out)
	}

	// Turn-aborted withdrawal stays open while interrupt is authorized.
	authIntent := *intent
	authIntent.InterruptAuthorized = true
	abortFact := []proto.CodexQuestionFact{{
		SessionID: "s1", CallID: "call-1", Index: 0, CreatedAt: at, Withdrawn: true,
	}}
	if _, ok := EvaluateResult(ix, &authIntent, abortFact); ok {
		t.Fatal("turn-aborted withdrawal settled an interrupt-authorized native question")
	}
	// Superseded / rejected withdrawal closes even when interrupt is authorized.
	for _, reason := range []string{proto.CodexQuestionSuperseded, proto.CodexQuestionRejected} {
		out, ok := EvaluateResult(ix, &authIntent, []proto.CodexQuestionFact{{
			SessionID: "s1", CallID: "call-1", Index: 0, CreatedAt: at, Withdrawn: true, WithdrawalReason: reason,
		}})
		if !ok || out.Status != "cancelled" || out.By != db.EndedByWithdrawn || out.TurnAborted {
			t.Fatalf("reason %q: ok=%v out=%+v", reason, ok, out)
		}
	}

	// Partial batch stays open until every index has a fact, then preserves answered items on withdrawal.
	batch := ix
	batch.NativeQuestionIndices = []int{0, 2}
	batch.Questions = []proto.Question{{Question: "Color?"}, {Question: "Size?"}}
	if _, ok := EvaluateResult(batch, nil, []proto.CodexQuestionFact{{
		SessionID: "s1", CallID: "call-1", Index: 0, CreatedAt: at, Answer: strPtr("Blue"),
	}}); ok {
		t.Fatal("partial batch settled prematurely")
	}
	out, ok = EvaluateResult(batch, nil, []proto.CodexQuestionFact{
		{SessionID: "s1", CallID: "call-1", Index: 0, CreatedAt: at, Answer: strPtr("Blue")},
		{SessionID: "s1", CallID: "call-1", Index: 2, CreatedAt: at, Withdrawn: true, WithdrawalReason: proto.CodexQuestionSuperseded},
	})
	if !ok || out.Status != "cancelled" || out.Res == nil || out.Res.Answers["Color?"] != "Blue" {
		t.Fatalf("mixed batch: ok=%v out=%+v", ok, out)
	}
}

func TestResolveCollisionsScopesClonedMachineIDs(t *testing.T) {
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	ixB := sampleNativeIx(at)
	ixB.MachineID = "mac-b"
	listed := map[string]proto.Interaction{ixB.ID: ixB}

	// Collision with live card on mac-a re-keys mac-b card and preserves NodeQuestionID.
	ResolveCollisions("mac-b", listed, func(id string) (string, bool) {
		if id == "cxq_1" {
			return "mac-a", true
		}
		return "", false
	}, func(string) (*db.InteractionRecord, error) { return nil, nil })
	wantID := MachineScopedID("cxq_1", "mac-b")
	got, ok := listed[wantID]
	if !ok || got.NodeQuestionID != "cxq_1" || len(listed) != 1 {
		t.Fatalf("scoped listed = %+v, want key %q", listed, wantID)
	}

	// Lookup error drops card fail-closed rather than hijacking another machine's ID.
	listedErr := map[string]proto.Interaction{ixB.ID: ixB}
	ResolveCollisions("mac-b", listedErr, func(string) (string, bool) { return "", false },
		func(string) (*db.InteractionRecord, error) { return nil, errors.New("db timeout") })
	if len(listedErr) != 0 {
		t.Fatalf("lookup error kept card: %+v", listedErr)
	}
}

func TestHandleQueuedResolveAndInterrupt(t *testing.T) {
	at := time.Now().UTC()
	ix := sampleNativeIx(at)
	var delivery proto.AnswerDelivery
	var intent *db.CodexQuestionIntent
	var waitReason string
	var intCh chan struct{}
	var intReq bool
	var stopped bool
	st := PendingState{
		Ix: ix, Codex: true, Delivery: &delivery, Intent: &intent,
		WaitReason: &waitReason, InterruptCh: &intCh, InterruptRequested: &intReq,
		SourceUnknown: true, StopReminder: func() { stopped = true },
	}
	persist := func(_ context.Context, _ proto.Interaction, in *db.CodexQuestionIntent) error { return nil }

	// Source unknown returns localized ErrUnavailable.
	dec := HandleQueuedResolve(context.Background(), st, proto.Resolution{Answers: map[string]string{"Color?": "Blue"}}, "owner", false, persist)
	if !dec.Handled || !errors.Is(dec.Err, ErrUnavailable) {
		t.Fatalf("source unknown: %+v", dec)
	}
	st.SourceUnknown = false

	// Initial interrupt_and_deliver before queuing is rejected.
	dec = HandleQueuedResolve(context.Background(), st, proto.Resolution{Action: "interrupt_and_deliver"}, "owner", false, persist)
	if !dec.Handled || !errors.Is(dec.Err, ErrInvalidAnswer) {
		t.Fatalf("initial interrupt: %+v", dec)
	}

	// Valid answer queues and persists intent.
	dec = HandleQueuedResolve(context.Background(), st, proto.Resolution{Answers: map[string]string{"Color?": "Blue"}}, "owner", false, persist)
	if !dec.Handled || !dec.StartDelivery || !errors.Is(dec.Err, ErrQueued) || !stopped || intent == nil || intent.InterruptAuthorized {
		t.Fatalf("queue: dec=%+v stopped=%v intent=%+v", dec, stopped, intent)
	}

	// Subsequent interrupt_and_deliver marks InterruptAuthorized and wakes channel.
	dec = HandleQueuedResolve(context.Background(), st, proto.Resolution{Action: "interrupt_and_deliver"}, "owner", false, persist)
	if !dec.Handled || dec.StartDelivery || !errors.Is(dec.Err, ErrQueued) || !intent.InterruptAuthorized || !intReq {
		t.Fatalf("interrupt: dec=%+v intent=%+v intReq=%v", dec, intent, intReq)
	}
	select {
	case <-intCh:
	default:
		t.Fatal("interrupt channel was not signaled")
	}
}

func TestDeliverRetryInterruptAndNativeGone(t *testing.T) {
	at := time.Now().UTC()
	ix := sampleNativeIx(at)
	intCh := make(chan struct{}, 1)
	var calls atomic.Int32
	var sawInterrupt atomic.Bool
	var markedGone atomic.Bool
	var lastWait string

	Deliver(context.Background(), ix, proto.Resolution{Answers: map[string]string{"Color?": "Blue"}}, "owner", time.Hour, time.Second, intCh, DeliveryHooks{
		IsCurrent: func() bool { return true },
		Show:      func() {},
		CallNode: func(_ context.Context, params map[string]any) error {
			n := calls.Add(1)
			if n == 1 {
				intCh <- struct{}{}
				return &rpc.Error{Code: proto.CodexAnswerBusy, Data: json.RawMessage(`{"reason":"draft"}`)}
			}
			if res, ok := params["resolution"].(proto.Resolution); ok && res.Action == "interrupt_and_deliver" {
				sawInterrupt.Store(true)
			}
			return &rpc.Error{Code: proto.CodexAnswerGone}
		},
		SetWait:     func(r string) bool { lastWait = r; return true },
		LogWait:     func(string) {},
		MarkGone:    func() { markedGone.Store(true) },
		MarkFailure: func(context.Context, string) { t.Fatal("unexpected failure") },
		Finish:      func(proto.Resolution, string, string) { t.Fatal("native gone should wait for rollout fact") },
	})
	if lastWait != "draft" || !sawInterrupt.Load() || !markedGone.Load() {
		t.Fatalf("wait=%q sawInterrupt=%v markedGone=%v", lastWait, sawInterrupt.Load(), markedGone.Load())
	}

	// Verify InputDraft stays distinguishable from non-preflight errors.
	var gotCode string
	Deliver(context.Background(), ix, proto.Resolution{Answers: map[string]string{"Color?": "Blue"}}, "owner", time.Millisecond, time.Second, nil, DeliveryHooks{
		IsCurrent:   func() bool { return true },
		Show:        func() {},
		CallNode:    func(context.Context, map[string]any) error { return &rpc.Error{Code: screen.InputDraft} },
		SetWait:     func(string) bool { return false },
		LogWait:     func(string) {},
		MarkGone:    func() {},
		MarkFailure: func(_ context.Context, code string) { gotCode = code },
		Finish:      func(proto.Resolution, string, string) {},
	})
	if gotCode != screen.InputDraft {
		t.Fatalf("gotCode = %q, want %q", gotCode, screen.InputDraft)
	}
}

func TestReconcileExistingNativeRecovery(t *testing.T) {
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	ix := sampleNativeIx(at)
	existing := []ExistingCard{{ID: ix.ID, Ix: ix, Codex: true}}
	same := func(a, b proto.Interaction) bool { return a.ID == b.ID && a.CreatedAt.Equal(b.CreatedAt) }

	// Missing from snapshot without terminal facts marks source unknown rather than dropping.
	d1 := ReconcileExisting("mac-a", true, nil, existing, map[string]proto.Interaction{}, same)
	if len(d1.Gone) != 0 || len(d1.Changed) != 1 || !d1.Changed[0].SourceUnknown {
		t.Fatalf("transient missing: %+v", d1)
	}

	// Reappearing with TerminalOnly updates both flags.
	existing[0].NativeSourceUnknown = true
	next := ix
	next.TerminalOnly = true
	listed := map[string]proto.Interaction{ix.ID: next}
	d2 := ReconcileExisting("mac-a", true, nil, existing, listed, same)
	if len(d2.Changed) != 1 || d2.Changed[0].SourceUnknown || !d2.Changed[0].SetTerminal || !d2.Changed[0].TerminalOnly || len(listed) != 0 {
		t.Fatalf("recovery: %+v listed=%+v", d2, listed)
	}
}
