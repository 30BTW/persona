package collab

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/collabwire"
)

// slowClock is a clock the test moves forward by hand.
type slowClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *slowClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *slowClock) pass(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// approvingTransport asks an owner who takes ownerTakes over every card, then a member who works for memberTakes.
type approvingTransport struct {
	*fakeTransport
	clock                   *slowClock
	ownerTakes, memberTakes time.Duration
	answer                  error
	during                  func()
}

func (a *approvingTransport) ApproveTurn(_ context.Context, req collabwire.TurnDispatchRequest) (func(context.Context) (collabwire.TurnDispatchOutput, error), error) {
	a.clock.pass(a.ownerTakes)
	if a.during != nil {
		a.during()
	}
	if a.answer != nil {
		return nil, a.answer
	}
	return func(ctx context.Context) (collabwire.TurnDispatchOutput, error) {
		a.clock.pass(a.memberTakes)
		return a.DispatchTurn(ctx, req)
	}, nil
}

func newApprovingTable(t *testing.T, ownerTakes, memberTakes time.Duration) (*Engine, *approvingTransport, *Executor, collabwire.GroupID) {
	t.Helper()
	clock := &slowClock{now: time.Now().UTC()}
	eng := NewEngine(NewMemoryStore(), WithClock(clock.Now))
	tr := &approvingTransport{fakeTransport: newFakeTransport(), clock: clock, ownerTakes: ownerTakes, memberTakes: memberTakes}
	tr.answers["ann"], tr.answers["bob"], tr.answers["host"] = "two weeks", "monthly", "Two weeks; Bob objects."
	return eng, tr, startExecutor(t, eng, tr), newRoundtableGroup(t, eng)
}

func startTable(t *testing.T, eng *Engine, group collabwire.GroupID) collabwire.GroupRun {
	t.Helper()
	run, err := eng.StartRoundtable(t.Context(), collabwire.StartRoundtableRequest{GroupID: group, Topic: "Cadence", AutoConfirm: true,
		InitiatedByID: "owner", Policy: collabwire.RunPolicy{Mode: collabwire.RunPolicyModeRoundtable, ChairID: "host"}})
	if err != nil {
		t.Fatal(err)
	}
	return run
}

// Three approvals of twelve minutes each do not use up a five-minute roundtable; the members' own time does.
func TestApprovalWaitsDoNotRunDownTheClock(t *testing.T) {
	eng, _, x, group := newApprovingTable(t, 12*time.Minute, time.Minute)
	run := startTable(t, eng, group)
	limit := run.DeadlineAt.Sub(run.StartedAt)
	x.Wait()
	if err := summaryRun(t, x, group, run.ID); err != nil {
		t.Fatalf("the roundtable ran out of time while the owner was deciding: %v", err)
	}
	after, err := eng.GetRun(t.Context(), run.ID)
	if err != nil || after.Status != collabwire.GroupRunStatusConverged {
		t.Fatalf("run = %+v, %v", after, err)
	}
	if got, want := after.DeadlineAt.Sub(after.StartedAt), limit+3*12*time.Minute; got != want {
		t.Fatalf("the run may last %v, want the limit plus exactly the owner's time, %v", got, want)
	}
}

func TestMemberTimeStillCountsAfterAnApproval(t *testing.T) {
	eng, _, x, group := newApprovingTable(t, 12*time.Minute, 6*time.Minute)
	run := startTable(t, eng, group)
	x.Wait()
	after, err := eng.GetRun(t.Context(), run.ID)
	if err != nil || after.StopReason != collabwire.RunStopReasonTimeoutGuardrail {
		t.Fatalf("a six-minute answer passed a five-minute limit: %+v, %v", after, err)
	}
}

// The group stays usable while a card is open past the limit: a new @ joins the run instead of ending it.
func TestMentionDuringALongApprovalJoinsTheRun(t *testing.T) {
	clock := &slowClock{now: time.Now().UTC()}
	eng := NewEngine(NewMemoryStore(), WithClock(clock.Now))
	tr := &approvingTransport{fakeTransport: newFakeTransport(), clock: clock, ownerTakes: 7 * time.Minute}
	tr.answers["codex"], tr.answers["verifier"] = "patch ready", "all green"
	group := newRelayGroup(t, eng)
	asked := false
	tr.during = func() {
		if asked {
			return
		}
		asked = true
		if _, err := eng.PostMessage(t.Context(), collabwire.PostMessageRequest{GroupID: group, SenderID: "owner", Text: "@verifier then test it"}); err != nil {
			t.Error(err)
		}
	}
	x := startExecutor(t, eng, tr)
	post, err := eng.PostMessage(t.Context(), collabwire.PostMessageRequest{GroupID: group, SenderID: "owner", Text: "@codex implement"})
	if err != nil {
		t.Fatal(err)
	}
	x.Wait()
	run, err := eng.GetRun(t.Context(), post.Run.ID)
	if err != nil || run.StopReason != collabwire.RunStopReasonCompleted || len(tr.dispatched()) != 2 {
		t.Fatalf("run = %+v, %v; dispatched %v", run, err, tr.dispatched())
	}
}

func TestApprovalOutcomesStopTheRun(t *testing.T) {
	for want, answer := range map[collabwire.RunStopReason]error{
		collabwire.RunStopReasonDispatchDenied:   ErrDispatchDenied,
		collabwire.RunStopReasonTimeoutGuardrail: context.DeadlineExceeded,
	} {
		eng, tr, x, group := newApprovingTable(t, time.Minute, 0)
		tr.answer = answer
		run := startTable(t, eng, group)
		x.Wait()
		after, err := eng.GetRun(t.Context(), run.ID)
		if err != nil || after.StopReason != want || len(tr.dispatched()) != 0 {
			t.Fatalf("%v: run = %+v, %v; dispatched %v", answer, after, err, tr.dispatched())
		}
	}
}

// A takeover while the card is open wins: the approval that comes back sends nothing and moves no deadline.
func TestTakeoverDuringAnApprovalSendsNothing(t *testing.T) {
	eng, tr, x, group := newApprovingTable(t, time.Minute, 0)
	tr.during = func() {
		if _, _, err := eng.Takeover(t.Context(), group, "owner", "mine now"); err != nil {
			t.Error(err)
		}
	}
	run := startTable(t, eng, group)
	x.Wait()
	after, err := eng.GetRun(t.Context(), run.ID)
	if err != nil || after.StopReason != collabwire.RunStopReasonOwnerTakeover || len(tr.dispatched()) != 0 {
		t.Fatalf("run = %+v, %v; dispatched %v", after, err, tr.dispatched())
	}
}

// If the group budget is exhausted while waiting for owner approval, Executor.send must refuse dispatch
// and stop the run with RunStopReasonCausalBudgetExhausted.
func TestBudgetExhaustedDuringApprovalRefusesDispatch(t *testing.T) {
	clock := &slowClock{now: time.Now().UTC()}
	store := NewMemoryStore()
	eng := NewEngine(store, WithClock(clock.Now), WithGroupBudget(collabwire.GroupBudget{
		MaxGroupHops:    1,
		MaxGroupTokens:  10000,
		MaxRunTokens:    10000,
		Window:          time.Hour,
		MaxTurnDuration: time.Minute,
	}))
	tr := &approvingTransport{fakeTransport: newFakeTransport(), clock: clock, ownerTakes: time.Minute}
	tr.answers["codex"] = "should not be sent"
	group := newRelayGroup(t, eng)
	tr.during = func() {
		if err := store.PutBudgetUsage(t.Context(), collabwire.BudgetUsage{
			GroupID:     group,
			WindowStart: clock.Now(),
			UsedHops:    1,
		}); err != nil {
			t.Error(err)
		}
	}
	x := startExecutor(t, eng, tr)
	post, err := eng.PostMessage(t.Context(), collabwire.PostMessageRequest{
		GroupID:  group,
		SenderID: "owner",
		Text:     "@codex implement the fix",
	})
	if err != nil || post.Run == nil {
		t.Fatalf("post = %+v, %v", post, err)
	}
	x.Wait()
	if got := tr.dispatched(); len(got) != 0 {
		t.Fatalf("dispatched %v after budget was exhausted during approval", got)
	}
	after, err := eng.GetRun(t.Context(), post.Run.ID)
	if err != nil || after.StopReason != collabwire.RunStopReasonCausalBudgetExhausted {
		t.Fatalf("run = %+v, %v; want stop_reason=%s", after, err, collabwire.RunStopReasonCausalBudgetExhausted)
	}
}
