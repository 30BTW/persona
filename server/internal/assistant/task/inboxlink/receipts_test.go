package inboxlink

import (
	"context"
	"errors"
	"testing"
	"time"
)

type testReceipt struct {
	id, last        string
	settled, unsure bool
	at              time.Time
}

func (r testReceipt) Receipt() (string, string, bool, bool, time.Time) {
	return r.id, r.last, r.settled, r.unsure, r.at
}

type receiptStore struct {
	stored  map[string]testReceipt
	failing bool
}

func (s *receiptStore) Setting(_ context.Context, _ string, out any) (bool, error) {
	if s.failing {
		return false, errors.New("unavailable")
	}
	*out.(*map[string]testReceipt) = s.stored
	return s.stored != nil, nil
}

func (s *receiptStore) PutSetting(_ context.Context, _ string, v any) error {
	if s.failing {
		return errors.New("unavailable")
	}
	s.stored = v.(map[string]testReceipt)
	return nil
}

func TestReceiptsClaimOnceUntilStored(t *testing.T) {
	ctx, st := context.Background(), &receiptStore{}
	claim := func(r *Receipts[testReceipt], last string, want bool) *testReceipt {
		t.Helper()
		got, pending, err := r.Claim(ctx, st, "a", last)
		if err != nil || got != want {
			t.Fatalf("claim at %s = %v %v, want %v", last, got, err, want)
		}
		return pending
	}
	var r Receipts[testReceipt]
	st.failing = true
	if _, _, err := r.Claim(ctx, st, "a", "1"); err == nil {
		t.Fatal("claimed before the stored receipts were read")
	}
	st.failing = false
	claim(&r, "1", true)
	claim(&r, "1", false) // in flight

	unsure := testReceipt{id: "a", last: "1", unsure: true}
	r.Pend(unsure)
	st.failing = true
	if r.Commit(ctx, st, unsure) == nil {
		t.Fatal("a failed save counted")
	}
	st.failing = false
	if p := claim(&r, "1", true); p == nil || *p != unsure {
		t.Fatalf("the unsure try is lost: %v", p)
	}
	if err := r.Commit(ctx, st, unsure); err != nil {
		t.Fatal(err)
	}
	var restarted Receipts[testReceipt]
	if p := claim(&restarted, "1", true); p == nil || *p != unsure {
		t.Fatalf("the unsure try is lost with a restart: %v", p)
	}
	if err := restarted.Commit(ctx, st, testReceipt{id: "a", last: "1", settled: true}); err != nil {
		t.Fatal(err)
	}
	claim(&restarted, "1", false)
	if p := claim(&restarted, "2", true); p != nil {
		t.Fatalf("a delivered forward is still pending: %v", p)
	}
}

func TestReceiptsKeepTheNewest(t *testing.T) {
	at := time.Unix(0, 0)
	m := map[string]testReceipt{"old": {at: at}, "mid": {at: at.Add(1)}, "new": {at: at.Add(2)}}
	prune(m, 2)
	if _, old := m["old"]; old || len(m) != 2 {
		t.Fatalf("kept %v", m)
	}
}
