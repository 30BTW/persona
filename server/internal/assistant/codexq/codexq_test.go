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
	if !ok || out.Status() != "resolved" || out.By() != "owner" || out.Resolution().Answers["Color?"] != "Blue" {
		t.Fatalf("matching intent: ok=%v out=%+v", ok, out)
	}

	// Different answer attributes to EndedByTerminal.
	out, ok = EvaluateResult(ix, intent, []proto.CodexQuestionFact{{
		SessionID: "s1", CallID: "call-1", Index: 0, CreatedAt: at, Answer: strPtr("Green"),
	}})
	if !ok || out.Status() != "resolved" || out.By() != db.EndedByTerminal || out.Resolution().Answers["Color?"] != "Green" {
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
		if !ok || out.Status() != "cancelled" || out.By() != db.EndedByWithdrawn || out.TurnAborted() {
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
	if !ok || out.Status() != "cancelled" || out.Resolution() == nil || out.Resolution().Answers["Color?"] != "Blue" {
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
	st := NewPendingState(ix, true, true, func() { stopped = true },
		&delivery, &intent, &waitReason, &intCh, &intReq)
	persist := func(_ context.Context, _ proto.Interaction, in *db.CodexQuestionIntent) error { return nil }

	// Source unknown returns localized ErrUnavailable.
	handled, deliver, err := HandleQueuedResolve(context.Background(), st, proto.Resolution{Answers: map[string]string{"Color?": "Blue"}}, "owner", false, persist)
	if !handled || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("source unknown: handled=%v deliver=%v err=%v", handled, deliver, err)
	}
	st.sourceUnknown = false

	// Initial interrupt_and_deliver before queuing is rejected.
	handled, deliver, err = HandleQueuedResolve(context.Background(), st, proto.Resolution{Action: "interrupt_and_deliver"}, "owner", false, persist)
	if !handled || !errors.Is(err, ErrInvalidAnswer) {
		t.Fatalf("initial interrupt: handled=%v deliver=%v err=%v", handled, deliver, err)
	}

	// Valid answer queues and persists intent.
	handled, deliver, err = HandleQueuedResolve(context.Background(), st, proto.Resolution{Answers: map[string]string{"Color?": "Blue"}}, "owner", false, persist)
	if !handled || !deliver || !errors.Is(err, ErrQueued) || !stopped || intent == nil || intent.InterruptAuthorized {
		t.Fatalf("queue: handled=%v deliver=%v err=%v stopped=%v intent=%+v", handled, deliver, err, stopped, intent)
	}

	// Subsequent interrupt_and_deliver marks InterruptAuthorized and wakes channel.
	handled, deliver, err = HandleQueuedResolve(context.Background(), st, proto.Resolution{Action: "interrupt_and_deliver"}, "owner", false, persist)
	if !handled || deliver || !errors.Is(err, ErrQueued) || !intent.InterruptAuthorized || !intReq {
		t.Fatalf("interrupt: handled=%v deliver=%v err=%v intent=%+v intReq=%v", handled, deliver, err, intent, intReq)
	}
	select {
	case <-intCh:
	default:
		t.Fatal("interrupt channel was not signaled")
	}
}

// NewPendingState keeps its two flags apart: a source-unknown card that is not a Codex card is refused as
// unavailable, and a card that is neither is left to the caller.
func TestNewPendingStateKeepsCodexAndSourceApart(t *testing.T) {
	ix := sampleNativeIx(time.Now().UTC())
	var delivery proto.AnswerDelivery
	var intent *db.CodexQuestionIntent
	var waitReason string
	var intCh chan struct{}
	var intReq bool
	persist := func(context.Context, proto.Interaction, *db.CodexQuestionIntent) error { return nil }
	answer := proto.Resolution{Answers: map[string]string{"Color?": "Blue"}}

	unknown := NewPendingState(ix, false, true, func() {}, &delivery, &intent, &waitReason, &intCh, &intReq)
	if handled, deliver, err := HandleQueuedResolve(context.Background(), unknown, answer, "owner", false, persist); !handled || deliver || !errors.Is(err, ErrUnavailable) {
		t.Fatalf("source unknown, not Codex: handled=%v deliver=%v err=%v", handled, deliver, err)
	}
	plain := NewPendingState(ix, false, false, func() { t.Fatal("a card that is not Codex stopped its reminder") },
		&delivery, &intent, &waitReason, &intCh, &intReq)
	if handled, deliver, err := HandleQueuedResolve(context.Background(), plain, answer, "owner", false, persist); handled || deliver || err != nil {
		t.Fatalf("not Codex: handled=%v deliver=%v err=%v", handled, deliver, err)
	}
}

// deliveryFuncs is a DeliveryHooks made of functions.
type deliveryFuncs struct {
	IsCurrentF   func() bool
	ShowF        func()
	CallNodeF    func(ctx context.Context, params map[string]any) error
	SetWaitF     func(reason string) bool
	LogWaitF     func(reason string)
	MarkGoneF    func()
	MarkFailureF func(ctx context.Context, code string)
	FinishF      func(r proto.Resolution, by, failure string)
}

func (d deliveryFuncs) IsCurrent() bool { return d.IsCurrentF() }
func (d deliveryFuncs) Show()           { d.ShowF() }
func (d deliveryFuncs) CallNode(ctx context.Context, params map[string]any) error {
	return d.CallNodeF(ctx, params)
}
func (d deliveryFuncs) SetWait(reason string) bool                   { return d.SetWaitF(reason) }
func (d deliveryFuncs) LogWait(reason string)                        { d.LogWaitF(reason) }
func (d deliveryFuncs) MarkGone()                                    { d.MarkGoneF() }
func (d deliveryFuncs) MarkFailure(ctx context.Context, code string) { d.MarkFailureF(ctx, code) }
func (d deliveryFuncs) Finish(r proto.Resolution, by, failure string) {
	d.FinishF(r, by, failure)
}

func TestDeliverRetryInterruptAndNativeGone(t *testing.T) {
	at := time.Now().UTC()
	ix := sampleNativeIx(at)
	intCh := make(chan struct{}, 1)
	var calls atomic.Int32
	var sawInterrupt atomic.Bool
	var markedGone atomic.Bool
	var lastWait string

	Deliver(context.Background(), ix, proto.Resolution{Answers: map[string]string{"Color?": "Blue"}}, "owner", time.Hour, time.Second, intCh, deliveryFuncs{
		IsCurrentF: func() bool { return true },
		ShowF:      func() {},
		CallNodeF: func(_ context.Context, params map[string]any) error {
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
		SetWaitF:     func(r string) bool { lastWait = r; return true },
		LogWaitF:     func(string) {},
		MarkGoneF:    func() { markedGone.Store(true) },
		MarkFailureF: func(context.Context, string) { t.Fatal("unexpected failure") },
		FinishF:      func(proto.Resolution, string, string) { t.Fatal("native gone should wait for rollout fact") },
	})
	if lastWait != "draft" || !sawInterrupt.Load() || !markedGone.Load() {
		t.Fatalf("wait=%q sawInterrupt=%v markedGone=%v", lastWait, sawInterrupt.Load(), markedGone.Load())
	}

	// Verify InputDraft stays distinguishable from non-preflight errors.
	var gotCode string
	Deliver(context.Background(), ix, proto.Resolution{Answers: map[string]string{"Color?": "Blue"}}, "owner", time.Millisecond, time.Second, nil, deliveryFuncs{
		IsCurrentF:   func() bool { return true },
		ShowF:        func() {},
		CallNodeF:    func(context.Context, map[string]any) error { return &rpc.Error{Code: screen.InputDraft} },
		SetWaitF:     func(string) bool { return false },
		LogWaitF:     func(string) {},
		MarkGoneF:    func() {},
		MarkFailureF: func(_ context.Context, code string) { gotCode = code },
		FinishF:      func(proto.Resolution, string, string) {},
	})
	if gotCode != screen.InputDraft {
		t.Fatalf("gotCode = %q, want %q", gotCode, screen.InputDraft)
	}
}

func TestReconcileExistingNativeRecovery(t *testing.T) {
	at := time.Date(2026, 12, 8, 12, 0, 0, 0, time.UTC)
	ix := sampleNativeIx(at)
	existing := []ExistingCard{NewExistingCard(ix.ID, ix, true, nil, proto.AnswerDelivery{}, false, false)}
	same := func(a, b proto.Interaction) bool { return a.ID == b.ID && a.CreatedAt.Equal(b.CreatedAt) }

	// Missing from snapshot without terminal facts marks source unknown rather than dropping.
	d1 := ReconcileExisting("mac-a", true, nil, existing, map[string]proto.Interaction{}, same)
	if c1 := changesOf(d1); len(d1.Gone()) != 0 || len(c1) != 1 || !c1[0].sourceUnknown {
		t.Fatalf("transient missing: %+v", d1)
	}

	// Reappearing with TerminalOnly updates both flags.
	existing[0] = NewExistingCard(ix.ID, ix, true, nil, proto.AnswerDelivery{}, true, false)
	next := ix
	next.TerminalOnly = true
	listed := map[string]proto.Interaction{ix.ID: next}
	d2 := ReconcileExisting("mac-a", true, nil, existing, listed, same)
	if c2 := changesOf(d2); len(c2) != 1 || c2[0].sourceUnknown || !c2[0].setTerminal || !c2[0].terminalOnly || len(listed) != 0 {
		t.Fatalf("recovery: %+v listed=%+v", d2, listed)
	}
}

// changesOf is what d's EachChanged reports, in order.
func changesOf(d ReconcileOutcome) []reconcileChange {
	var out []reconcileChange
	d.EachChanged(func(id string, sourceUnknown, terminalOnly, setTerminal bool) {
		out = append(out, reconcileChange{id: id, sourceUnknown: sourceUnknown, terminalOnly: terminalOnly, setTerminal: setTerminal})
	})
	return out
}
