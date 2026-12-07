package connector

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestPrepareCallApplyOnceAndRecheckDeny(t *testing.T) {
	c := newPolicyFake()
	r, sent := registryWith(t, c, nil)

	prep, immediate := r.PrepareCall(context.Background(), exNote, json.RawMessage(`{"list":"inbox","text":"hello"}`))
	if immediate != nil || prep == nil {
		t.Fatalf("PrepareCall = %+v, %+v; want PreparedAction", prep, immediate)
	}
	if c.runs() != 0 {
		t.Fatalf("PrepareCall ran action before Apply: %d", c.runs())
	}

	res, err := prep.Apply(context.Background(), "ix_1")
	if err != nil || res.IsError {
		t.Fatalf("Apply = %+v, %v", res, err)
	}
	if c.runs() != 1 || len(*sent) != 1 {
		t.Fatalf("runs=%d sent=%d, want 1/1", c.runs(), len(*sent))
	}

	// Second Apply must refuse with ErrAlreadyApplied and not execute again.
	if _, err := prep.Apply(context.Background(), "ix_1"); !errors.Is(err, ErrAlreadyApplied) {
		t.Fatalf("duplicate Apply err = %v, want ErrAlreadyApplied", err)
	}
	if c.runs() != 1 {
		t.Fatalf("duplicate Apply executed action: runs=%d", c.runs())
	}

	// Adding a Deny rule between PrepareCall and Apply must block execution.
	prep2, immediate2 := r.PrepareCall(context.Background(), exNote, json.RawMessage(`{"list":"inbox","text":"blocked"}`))
	if immediate2 != nil || prep2 == nil {
		t.Fatalf("second PrepareCall = %+v, %+v", prep2, immediate2)
	}
	r.mu.Lock()
	r.rules = append(r.rules, Rule{Connector: "example", Action: exNote, Decision: Deny})
	r.mu.Unlock()
	res2, err2 := prep2.Apply(context.Background(), "ix_2")
	if !errors.Is(err2, ErrPrecheckFailed) || !res2.IsError || res2.ErrorKind != proto.ToolErrorDeclined {
		t.Fatalf("Apply after Deny = %+v, %v; want ErrPrecheckFailed/ToolErrorDeclined", res2, err2)
	}
	if c.runs() != 1 {
		t.Fatalf("Apply ran after Deny rule: runs=%d", c.runs())
	}
}

func TestPrepareCallBatchDetachReleasesWaitersAndLateApplyGrantsBatch(t *testing.T) {
	now := pinBatchClock(t, time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC))
	waitFor := countWaiters(t)
	c := newPolicyFake()
	r, _ := registryWith(t, c, nil)
	ctx := ownerIn("conv-batch")
	args := json.RawMessage(`{"list":"todo","text":"first"}`)

	prep, immediate := r.PrepareCall(ctx, exNote, args)
	if immediate != nil || prep == nil || prep.batch == nil {
		t.Fatalf("first PrepareCall = %+v, %+v; want batch PreparedAction", prep, immediate)
	}

	// Sibling call waits on the open batch card.
	siblingDone := make(chan proto.ToolResult, 1)
	go func() {
		_, res := r.PrepareCall(ctx, exNote, json.RawMessage(`{"list":"todo","text":"second"}`))
		if res == nil {
			t.Error("expected detached sibling to return unanswered result without opening a duplicate card")
			return
		}
		siblingDone <- *res
	}()
	waitFor(1)

	// Detaching after 75s must unblock the sibling call cleanly without hanging for 24h.
	prep.Detach()
	select {
	case res := <-siblingDone:
		if !res.IsError || res.ErrorKind != proto.ToolErrorUnanswered {
			t.Fatalf("sibling after detach = %+v, want ToolErrorUnanswered", res)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("sibling call remained blocked after Detach")
	}

	// Late owner approval executes the first call and opens the 10-minute batch grant.
	*now = now.Add(2 * time.Hour)
	if res, err := prep.Apply(ctx, "ix_batch_late"); err != nil || res.IsError {
		t.Fatalf("late batch Apply = %+v, %v", res, err)
	}
	// A subsequent write within the 10-minute batch TTL goes through without another card.
	prep3, immediate3 := r.PrepareCall(ctx, exNote, json.RawMessage(`{"list":"todo","text":"third"}`))
	if prep3 != nil || immediate3 == nil || immediate3.IsError {
		t.Fatalf("post-late-approval batch write = prep=%+v immediate=%+v; want immediate success", prep3, immediate3)
	}
	if c.runs() != 2 {
		t.Fatalf("runs = %d, want 2 (first + third)", c.runs())
	}
}

func TestRegistryApplyApprovedRechecksPolicyAndStatus(t *testing.T) {
	ctx := context.Background()
	c := newPolicyFake()
	r, sent := registryWith(t, c, nil)

	args := json.RawMessage(`{"list":"inbox","text":"hello"}`)
	res, err := r.ApplyApproved(ctx, "example", exNote, args, LetThrough{Kind: ThroughCard, Summary: "Add hello"})
	if err != nil || res.IsError {
		t.Fatalf("ApplyApproved = (%+v, %v), want success", res, err)
	}
	if c.runs() != 1 || len(*sent) != 1 || (*sent)[0].Through.Kind != ThroughCard {
		t.Fatalf("runs=%d sent=%+v, want 1 run and 1 card ledger entry", c.runs(), *sent)
	}

	// Deny rule added before confirmation must fail precheck and never write.
	r.mu.Lock()
	r.rules = []Rule{{Connector: "example", Action: exNote, Decision: Deny}}
	r.mu.Unlock()
	if _, err := r.ApplyApproved(ctx, "example", exNote, args, LetThrough{Kind: ThroughCard}); !errors.Is(err, ErrPrecheckFailed) {
		t.Fatalf("ApplyApproved under Deny rule err = %v, want ErrPrecheckFailed", err)
	}
	if c.runs() != 1 {
		t.Fatalf("runs after Deny rule = %d, want 1", c.runs())
	}

	// Disabled connector must fail precheck and never write.
	r.mu.Lock()
	r.rules = nil
	r.mu.Unlock()
	if err := r.SetEnabled("example", false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.ApplyApproved(ctx, "example", exNote, args, LetThrough{Kind: ThroughCard}); !errors.Is(err, ErrPrecheckFailed) {
		t.Fatalf("ApplyApproved while disabled err = %v, want ErrPrecheckFailed", err)
	}
	if c.runs() != 1 {
		t.Fatalf("runs while disabled = %d, want 1", c.runs())
	}
}

// A connector's card says how to draw its text (#24196): Markdown when its Describe says so, literal otherwise, an
// unknown value included, so a client never meets a format the contract does not name.
func TestPrepareCallCarriesTheCardFormat(t *testing.T) {
	for _, tc := range []struct{ format, want string }{{"", ""}, {"markdown", "markdown"}, {"html", ""}} {
		c := newPolicyFake()
		c.format = tc.format
		r, _ := registryWith(t, c, nil)
		prep, immediate := r.PrepareCall(context.Background(), exNote, json.RawMessage(`{"list":"inbox","text":"**hello**"}`))
		if immediate != nil || prep == nil {
			t.Fatalf("format %q: PrepareCall = %+v, %+v", tc.format, prep, immediate)
		}
		if got := prep.Format(); got != tc.want {
			t.Errorf("format %q: card format %q, want %q", tc.format, got, tc.want)
		}
		prep.Discard()
	}
}
