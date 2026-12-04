//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

func TestA2AReceiptOutOfRangeDoesNotPanic(t *testing.T) {
	s, _, st, parent, child := memA2AFixture(t)
	ctx := t.Context()

	created, err := s.a2aStart(ctx, st, assistantwire.A2AConfig{}, parent, child, "bounds-req", "", "check bounds", true, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = processMemA2A(t, s, st, assistantwire.A2AConfig{}, created.ID)

	for _, badSeq := range []int{0, -1, 99} {
		if err := s.a2aReceipt(ctx, st, created.ID, badSeq, a2aDelivered); err != nil {
			t.Fatalf("a2aReceipt(seq=%d) = %v, want nil", badSeq, err)
		}
	}

	// Non-positional Seq: when Events[0].Seq != 1, lookup must locate the event
	// by Seq rather than assuming position seq-1.
	task, err := decodeA2A(st.A2AGet(ctx, created.ID))
	if err != nil || task == nil {
		t.Fatalf("get task: %v %v", task, err)
	}
	task.State = a2aSubmitted
	task.Events = []a2aEvent{{ID: "m5", Seq: 5, Kind: "message", Delivery: a2aSending}}
	if err := s.a2aSave(ctx, st, task); err != nil {
		t.Fatal(err)
	}
	if err := s.a2aReceipt(ctx, st, created.ID, 5, a2aDelivered); err != nil {
		t.Fatalf("a2aReceipt(non-positional seq=5) = %v", err)
	}
	updated, err := decodeA2A(st.A2AGet(ctx, created.ID))
	if err != nil || updated == nil || updated.Events[0].Delivery != a2aDelivered {
		t.Fatalf("expected Delivery=%q, got %+v (err=%v)", a2aDelivered, updated, err)
	}
}

func TestA2ALaunchedEmptyEventsDoesNotPanic(t *testing.T) {
	s, _, st, parent, child := memA2AFixture(t)
	ctx := t.Context()

	for _, failed := range []bool{false, true} {
		reqID := "empty-ok"
		if failed {
			reqID = "empty-fail"
		}
		created, err := s.a2aStart(ctx, st, assistantwire.A2AConfig{}, parent, child, reqID, "", "launch bounds", true, nil)
		if err != nil {
			t.Fatal(err)
		}
		task, err := decodeA2A(st.A2AGet(ctx, created.ID))
		if err != nil || task == nil {
			t.Fatalf("get task: %v %v", task, err)
		}
		task.Launch = &a2aLaunch{CWD: "/tmp", Pending: true}
		task.Events = nil
		if err := s.a2aSave(ctx, st, task); err != nil {
			t.Fatal(err)
		}
		if err := s.a2aLaunched(ctx, st, task, proto.Session{SessionID: "sess-1"}, failed, "boom"); err != nil {
			t.Fatalf("a2aLaunched(failed=%v) = %v", failed, err)
		}
	}
}
