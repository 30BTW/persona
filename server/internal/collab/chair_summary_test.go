package collab

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/collabwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// A roundtable group: the owner, a chair and two speakers, all reached by the fake transport.
func newRoundtableGroup(t *testing.T, eng *Engine) collabwire.GroupID {
	t.Helper()
	ctx := context.Background()
	g, err := eng.CreateGroup(ctx, collabwire.CreateGroupRequest{Name: "Panel", Topic: "Cadence"})
	if err != nil {
		t.Fatal(err)
	}
	conv := func(id string) collabwire.ParticipantBinding {
		return collabwire.ParticipantBinding{EndpointKind: collabwire.BindingEndpointKindPersonaConversation, ConversationID: wireids.ConversationID("conv-" + id)}
	}
	for _, m := range []collabwire.AddMemberRequest{
		{ParticipantID: "owner", DisplayName: "Owner", Kind: collabwire.ParticipantKindHuman, Role: collabwire.GroupMemberRoleOwner,
			Binding: collabwire.ParticipantBinding{EndpointKind: collabwire.BindingEndpointKindHumanDevice}},
		{ParticipantID: "host", DisplayName: "Host", Kind: collabwire.ParticipantKindPersonaAgent, Role: collabwire.GroupMemberRoleChair, Binding: conv("host")},
		{ParticipantID: "ann", DisplayName: "Ann", Kind: collabwire.ParticipantKindPersonaAgent, Role: collabwire.GroupMemberRoleMember, Binding: conv("ann")},
		{ParticipantID: "bob", DisplayName: "Bob", Kind: collabwire.ParticipantKindPersonaAgent, Role: collabwire.GroupMemberRoleMember, Binding: conv("bob")},
	} {
		m.GroupID = g.ID
		if _, err := eng.AddMember(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	return g.ID
}

func summaryRun(t *testing.T, x *Executor, group collabwire.GroupID, run collabwire.GroupRunID) error {
	t.Helper()
	done := make(chan error, 1)
	x.Summarize(group, run, "English", func(err error) { done <- err })
	return <-done
}

// The owner's summary of a roundtable that waits for its chair closes it as converged, with the chair's words.
func TestSummarizeClosesARoundtableWaitingForItsChair(t *testing.T) {
	eng := NewEngine(NewMemoryStore())
	tr := newFakeTransport()
	tr.answers["ann"], tr.answers["bob"], tr.answers["host"] = "two weeks", "monthly", "Ann: two weeks; Bob objects: monthly."
	x := startExecutor(t, eng, tr)
	ctx := context.Background()
	group := newRoundtableGroup(t, eng)
	run, err := eng.StartRoundtable(ctx, collabwire.StartRoundtableRequest{GroupID: group, Topic: "Cadence", AutoConfirm: true,
		InitiatedByID: "owner", Policy: collabwire.RunPolicy{Mode: collabwire.RunPolicyModeRoundtable, ChairID: "host",
			ParticipantOrder: []collabwire.ParticipantID{"bob"}}})
	if err != nil {
		t.Fatal(err)
	}
	x.Wait()
	if got := tr.dispatched(); len(got) != 1 || got[0] != "bob" {
		t.Fatalf("ParticipantOrder [bob] dispatched %v", got)
	}
	if r, _ := eng.SummaryRun(ctx, group); r.ID != run.ID {
		t.Fatalf("SummaryRun = %s, want %s", r.ID, run.ID)
	}
	if err := summaryRun(t, x, group, run.ID); err != nil {
		t.Fatal(err)
	}
	after, _ := eng.GetRun(ctx, run.ID)
	if after.Status != collabwire.GroupRunStatusConverged {
		t.Fatalf("run %s, want converged", after.Status)
	}
	if p := tr.prompts["host"]; !strings.Contains(p, "Bob: monthly") || !strings.Contains(p, "Write the summary in English.") {
		t.Fatalf("the chair's prompt:\n%s", p)
	}
	msgs, _ := eng.listAllMessages(ctx, group)
	last := msgs[len(msgs)-1]
	if last.Kind != collabwire.GroupMessageKindChairSummary || last.SenderID != "host" || last.TurnID == "" || last.Text != tr.answers["host"] {
		t.Fatalf("last message %+v", last)
	}
}

// A later handoff cannot renew a revoked chair permit.
func TestSummarizeAfterATakeoverCannotReopenTheRoundtable(t *testing.T) {
	eng := NewEngine(NewMemoryStore())
	tr := newFakeTransport()
	tr.answers["ann"], tr.answers["bob"], tr.answers["host"] = "two weeks", "monthly", "sum"
	x := startExecutor(t, eng, tr)
	ctx := context.Background()
	group := newRoundtableGroup(t, eng)
	run, err := eng.StartRoundtable(ctx, collabwire.StartRoundtableRequest{GroupID: group, Topic: "Cadence", AutoConfirm: true,
		InitiatedByID: "owner", Policy: collabwire.RunPolicy{Mode: collabwire.RunPolicyModeRoundtable, ChairID: "host"}})
	if err != nil {
		t.Fatal(err)
	}
	x.Wait()
	if _, _, err := eng.Takeover(ctx, group, "owner", "test"); err != nil {
		t.Fatal(err)
	}
	if _, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{GroupID: group, SenderID: "owner", Text: "@ann and the QA week?",
		Mentions: []collabwire.ParticipantID{"ann"}}); err != nil {
		t.Fatal(err)
	}
	x.Wait()
	if r, _ := eng.SummaryRun(ctx, group); r.ID != run.ID {
		t.Fatalf("SummaryRun = %s, want the roundtable %s", r.ID, run.ID)
	}
	before, _ := eng.GetRun(ctx, run.ID)
	if err := summaryRun(t, x, group, run.ID); err != ErrInvalidTransition {
		t.Fatalf("expected a revoked roundtable, got %v", err)
	}
	after, _ := eng.GetRun(ctx, run.ID)
	if after.Status != before.Status || after.Status != collabwire.GroupRunStatusPaused || tr.prompts["host"] != "" {
		t.Fatalf("revoked summary dispatched: %+v", after)
	}
}

// No chair, no summary; nothing is posted.
func TestSummarizeNeedsAChair(t *testing.T) {
	eng := NewEngine(NewMemoryStore())
	tr := newFakeTransport()
	x := startExecutor(t, eng, tr)
	ctx := context.Background()
	group := newRelayGroup(t, eng)
	res, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{GroupID: group, SenderID: "owner", Text: "@codex go",
		Mentions: []collabwire.ParticipantID{"codex"}})
	if err != nil || res.Run == nil {
		t.Fatalf("%v %v", res, err)
	}
	x.Wait()
	if err := summaryRun(t, x, group, res.Run.ID); err != ErrNoChair {
		t.Fatalf("err = %v, want ErrNoChair", err)
	}
	if _, err := eng.PostChairSummary(ctx, group, res.Run.ID, "codex", " "); err == nil {
		t.Fatal("an empty summary was posted")
	}
}

func TestSummarizeRevokesPendingChairTurn(t *testing.T) {
	ctx := context.Background()
	eng := NewEngine(NewMemoryStore())
	tr := newFakeTransport()
	tr.answers["bob"], tr.answers["host"], tr.block["host"] = "first turn", "late summary", true
	x := startExecutor(t, eng, tr)
	group := newRoundtableGroup(t, eng)
	run, err := eng.StartRoundtable(ctx, collabwire.StartRoundtableRequest{GroupID: group, Topic: "Review", AutoConfirm: true,
		InitiatedByID: "owner", Policy: collabwire.RunPolicy{Mode: collabwire.RunPolicyModeRoundtable, ChairID: "host", ParticipantOrder: []collabwire.ParticipantID{"bob"}}})
	if err != nil {
		t.Fatal(err)
	}
	waitStarted(t, tr, "bob")
	x.Wait()
	done := make(chan error, 1)
	x.Summarize(group, run.ID, "English", func(err error) { done <- err })
	waitStarted(t, tr, "host")
	current, err := eng.GetRun(ctx, run.ID)
	if err != nil || current.ActiveTurn == nil || current.ActiveTurn.SpeakerID != "host" {
		t.Fatalf("missing chair permit: %+v, %v", current, err)
	}
	if err := summaryRun(t, x, group, run.ID); !errors.Is(err, ErrInvalidTransition) {
		t.Fatalf("duplicate chair request: %v", err)
	}
	if _, _, err := eng.Takeover(ctx, group, "owner", "interrupt"); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("revoked summary: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("chair approval was not canceled")
	}
	msgs, err := eng.listAllMessages(ctx, group)
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range msgs {
		if m.Kind == collabwire.GroupMessageKindChairSummary {
			t.Fatal("published a revoked chair answer")
		}
	}
}

// The summary that uses up the budget is kept and charged, as any other answer is: the roundtable is over anyway, so
// there is nothing left to hand on. The next turn is what the budget refuses.
func TestSummarizeKeepsTheSummaryThatCrossesTheBudget(t *testing.T) {
	ctx := context.Background()
	eng := NewEngine(NewMemoryStore(), WithGroupBudget(collabwire.GroupBudget{MaxRunTokens: 1000}))
	tr := newFakeTransport()
	tr.answers["bob"], tr.answers["host"] = "monthly", strings.Repeat("Bob objects: monthly. ", 400)
	x := startExecutor(t, eng, tr)
	group := newRoundtableGroup(t, eng)
	run, err := eng.StartRoundtable(ctx, collabwire.StartRoundtableRequest{GroupID: group, Topic: "Cadence", AutoConfirm: true,
		InitiatedByID: "owner", Policy: collabwire.RunPolicy{Mode: collabwire.RunPolicyModeRoundtable, ChairID: "host",
			ParticipantOrder: []collabwire.ParticipantID{"bob"}}})
	if err != nil {
		t.Fatal(err)
	}
	x.Wait()
	before, err := eng.Budget(ctx, group)
	if err != nil || before.UsedGroupTokens >= 1000 {
		t.Fatalf("the statement alone used the budget: %+v, %v", before, err)
	}
	if err := summaryRun(t, x, group, run.ID); err != nil {
		t.Fatalf("the finished summary was thrown away: %v", err)
	}
	after, err := eng.GetRun(ctx, run.ID)
	if err != nil || after.Status != collabwire.GroupRunStatusConverged || after.Resolution == nil ||
		after.Resolution.Summary != strings.TrimSpace(tr.answers["host"]) {
		t.Fatalf("run after the summary = %+v, %v", after, err)
	}
	spent, err := eng.Budget(ctx, group)
	if err != nil || spent.UsedGroupHops != before.UsedGroupHops+1 || spent.UsedGroupTokens <= 1000 {
		t.Fatalf("the summary was not charged: %+v → %+v, %v", before, spent, err)
	}
}

// What the owner writes while the roundtable runs reaches the chair. Words from before it started, and words another
// run belongs to, do not.
func TestSummarizeReadsTheOwnersWordsDuringTheRoundtable(t *testing.T) {
	ctx := context.Background()
	eng := NewEngine(NewMemoryStore())
	tr := newFakeTransport()
	tr.answers["ann"], tr.answers["bob"], tr.answers["host"] = "earlier answer", "monthly", "Monthly, with the QA week."
	x := startExecutor(t, eng, tr)
	group := newRoundtableGroup(t, eng)
	say := func(text string) {
		t.Helper()
		if _, err := eng.PostMessage(ctx, collabwire.PostMessageRequest{GroupID: group, SenderID: "owner", Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	say("lunch at noon")
	say("@ann an earlier question")
	x.Wait()
	run, err := eng.StartRoundtable(ctx, collabwire.StartRoundtableRequest{GroupID: group, Topic: "Cadence", AutoConfirm: true,
		InitiatedByID: "owner", Policy: collabwire.RunPolicy{Mode: collabwire.RunPolicyModeRoundtable, ChairID: "host",
			ParticipantOrder: []collabwire.ParticipantID{"bob"}}})
	if err != nil {
		t.Fatal(err)
	}
	x.Wait()
	say("keep the QA week in mind")
	say("@ann this one wakes nobody during a roundtable")
	x.Wait()
	if got := tr.dispatched(); len(got) != 2 {
		t.Fatalf("the owner's words gave someone a turn: %v", got)
	}
	if err := summaryRun(t, x, group, run.ID); err != nil {
		t.Fatal(err)
	}
	prompt := tr.prompts["host"]
	for _, want := range []string{"Bob: monthly", "Owner: keep the QA week in mind", "Owner: @ann this one wakes nobody"} {
		if !strings.Contains(prompt, want) {
			t.Errorf("the chair never saw %q:\n%s", want, prompt)
		}
	}
	for _, not := range []string{"lunch at noon", "an earlier question", "earlier answer"} {
		if strings.Contains(prompt, not) {
			t.Errorf("the chair saw %q from outside the roundtable", not)
		}
	}
}

// A chair that answers after the takeover is filed like any late member, and closes nothing.
func TestLateChairAnswerIsFiledAsALateReply(t *testing.T) {
	ctx := context.Background()
	eng := NewEngine(NewMemoryStore())
	tr := newFakeTransport()
	tr.answers["bob"], tr.answers["host"], tr.block["host"] = "first turn", "late summary", true
	x := startExecutor(t, eng, tr)
	group := newRoundtableGroup(t, eng)
	run, err := eng.StartRoundtable(ctx, collabwire.StartRoundtableRequest{GroupID: group, Topic: "Review", AutoConfirm: true,
		InitiatedByID: "owner", Policy: collabwire.RunPolicy{Mode: collabwire.RunPolicyModeRoundtable, ChairID: "host", ParticipantOrder: []collabwire.ParticipantID{"bob"}}})
	if err != nil {
		t.Fatal(err)
	}
	waitStarted(t, tr, "bob")
	x.Wait()
	x.Summarize(group, run.ID, "English", nil)
	waitStarted(t, tr, "host")
	if _, _, err := eng.Takeover(ctx, group, "owner", "interrupt"); err != nil {
		t.Fatal(err)
	}
	x.Wait()
	msgs, err := eng.listAllMessages(ctx, group)
	if err != nil {
		t.Fatal(err)
	}
	last := msgs[len(msgs)-1]
	if last.SenderID != "host" || !last.ReturnedAfterTakeover || last.Kind != collabwire.GroupMessageKindStatement || last.Text != "late summary" {
		t.Fatalf("last message = %+v, want the chair's late reply", last)
	}
	after, err := eng.GetRun(ctx, run.ID)
	if err != nil || after.StopReason != collabwire.RunStopReasonOwnerTakeover || after.Resolution != nil {
		t.Fatalf("the late answer closed the run: %+v, %v", after, err)
	}
}

// ctxHookStore wraps MemoryStore to enforce context cancellation on GetRun and
// provide deterministic synchronization hooks for takeover race tests.
type ctxHookStore struct {
	*MemoryStore
	mu            sync.Mutex
	onListMembers func(context.Context, collabwire.GroupID)
	onGetRun      func(context.Context, collabwire.GroupRunID)
}

func (s *ctxHookStore) ListMembers(ctx context.Context, groupID collabwire.GroupID) ([]collabwire.GroupMember, error) {
	s.mu.Lock()
	hook := s.onListMembers
	s.mu.Unlock()
	if hook != nil {
		hook(ctx, groupID)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.MemoryStore.ListMembers(ctx, groupID)
}

func (s *ctxHookStore) GetRun(ctx context.Context, runID collabwire.GroupRunID) (collabwire.GroupRun, bool, error) {
	s.mu.Lock()
	hook := s.onGetRun
	s.mu.Unlock()
	if hook != nil {
		hook(ctx, runID)
	}
	if err := ctx.Err(); err != nil {
		return collabwire.GroupRun{}, false, err
	}
	return s.MemoryStore.GetRun(ctx, runID)
}

// A takeover while chairTurn is still preparing its prompt (before DispatchTurn)
// must not call CancelTurn or dispatch the turn.
func TestTakeoverBeforeChairDispatchDoesNotCallCancelTurn(t *testing.T) {
	ctx := context.Background()
	store := &ctxHookStore{MemoryStore: NewMemoryStore()}
	eng := NewEngine(store)
	tr := newFakeTransport()
	tr.answers["bob"], tr.answers["host"] = "first turn", "should not run"
	x := startExecutor(t, eng, tr)
	group := newRoundtableGroup(t, eng)
	run, err := eng.StartRoundtable(ctx, collabwire.StartRoundtableRequest{
		GroupID: group, Topic: "Review", AutoConfirm: true, InitiatedByID: "owner",
		Policy: collabwire.RunPolicy{Mode: collabwire.RunPolicyModeRoundtable, ChairID: "host", ParticipantOrder: []collabwire.ParticipantID{"bob"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	waitStarted(t, tr, "bob")
	x.Wait()

	inList := make(chan struct{})
	releaseList := make(chan struct{})
	var once sync.Once
	store.mu.Lock()
	store.onListMembers = func(_ context.Context, _ collabwire.GroupID) {
		once.Do(func() {
			close(inList)
			<-releaseList
		})
	}
	store.mu.Unlock()

	done := make(chan error, 1)
	x.Summarize(group, run.ID, "English", func(err error) { done <- err })
	<-inList

	if _, _, err := eng.Takeover(ctx, group, "owner", "interrupt before dispatch"); err != nil {
		t.Fatal(err)
	}
	close(releaseList)
	<-done
	x.Wait()

	tr.mu.Lock()
	cancelled := append([]collabwire.GroupTurnID(nil), tr.cancelled...)
	dispatched := append([]collabwire.ParticipantID(nil), tr.dispatch...)
	tr.mu.Unlock()
	if len(cancelled) != 0 {
		t.Fatalf("CancelTurn was called for undispatched chair turn: %v", cancelled)
	}
	if len(dispatched) != 1 || dispatched[0] != "bob" {
		t.Fatalf("dispatched = %v, want only [bob]", dispatched)
	}
}

// gatedChairTransport releases a chair's DispatchTurn on demand without waiting for ctx cancellation.
type gatedChairTransport struct {
	*fakeTransport
	releaseHost chan struct{}
}

func (g *gatedChairTransport) DispatchTurn(ctx context.Context, req collabwire.TurnDispatchRequest) (collabwire.TurnDispatchOutput, error) {
	if req.Member.ParticipantID != "host" {
		return g.fakeTransport.DispatchTurn(ctx, req)
	}
	g.mu.Lock()
	g.dispatch = append(g.dispatch, req.Member.ParticipantID)
	g.prompts[req.Member.ParticipantID] = req.Prompt
	answer := g.answers[req.Member.ParticipantID]
	g.mu.Unlock()
	g.started <- req.Member.ParticipantID
	<-g.releaseHost
	return collabwire.TurnDispatchOutput{Text: answer}, nil
}

// When a takeover completes while chairTurn is transitioning from DispatchTurn to commit on a
// context-aware store, CancelTurn must not be called for the already-returned turn and the chair's
// late reply must still be quarantined via fileLateSummary.
func TestTakeoverDuringChairCommitQuarantinesLateReplyWithoutCancelTurn(t *testing.T) {
	for _, tc := range []struct {
		name   string
		advice bool
	}{
		{name: "summarize", advice: false},
		{name: "advise", advice: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			store := &ctxHookStore{MemoryStore: NewMemoryStore()}
			eng := NewEngine(store)
			releaseHost := make(chan struct{})
			tr := &gatedChairTransport{fakeTransport: newFakeTransport(), releaseHost: releaseHost}
			tr.answers["bob"], tr.answers["host"] = "first turn", "late chair answer"

			inCommitGetRun := make(chan struct{})
			releaseCommitGetRun := make(chan struct{})
			var armCommit sync.Once
			// Subscribe before x.Start() so this listener runs right after Takeover unlocks e.mu
			// and right before x.onEvent calls x.revoke().
			eng.SubscribeEvents(func(ev collabwire.CollabEvent) {
				if ev.Kind != collabwire.CollabEventKindOwnerTakeover {
					return
				}
				store.mu.Lock()
				store.onGetRun = func(_ context.Context, _ collabwire.GroupRunID) {
					armCommit.Do(func() {
						close(inCommitGetRun)
						<-releaseCommitGetRun
					})
				}
				store.mu.Unlock()
				close(releaseHost)
				<-inCommitGetRun
			})

			x := startExecutor(t, eng, tr)
			group := newRoundtableGroup(t, eng)
			run, err := eng.StartRoundtable(ctx, collabwire.StartRoundtableRequest{
				GroupID: group, Topic: "Review", AutoConfirm: true, InitiatedByID: "owner",
				Policy: collabwire.RunPolicy{Mode: collabwire.RunPolicyModeRoundtable, ChairID: "host", ParticipantOrder: []collabwire.ParticipantID{"bob"}},
			})
			if err != nil {
				t.Fatal(err)
			}
			waitStarted(t, tr.fakeTransport, "bob")
			x.Wait()

			done := make(chan error, 1)
			if tc.advice {
				x.Advise(group, run.ID, "English", func(err error) { done <- err })
			} else {
				x.Summarize(group, run.ID, "English", func(err error) { done <- err })
			}
			waitStarted(t, tr.fakeTransport, "host")

			takeoverDone := make(chan error, 1)
			go func() {
				_, _, err := eng.Takeover(ctx, group, "owner", "interrupt during commit")
				takeoverDone <- err
			}()
			if err := <-takeoverDone; err != nil {
				t.Fatal(err)
			}
			close(releaseCommitGetRun)

			chairErr := <-done
			x.Wait()
			if !errors.Is(chairErr, collabwire.ErrOwnerTookOver) {
				t.Fatalf("chair error = %v, want %v", chairErr, collabwire.ErrOwnerTookOver)
			}

			tr.mu.Lock()
			cancelled := append([]collabwire.GroupTurnID(nil), tr.cancelled...)
			tr.mu.Unlock()
			if len(cancelled) != 0 {
				t.Fatalf("CancelTurn called after DispatchTurn already returned: %v", cancelled)
			}

			msgs, err := eng.listAllMessages(ctx, group)
			if err != nil {
				t.Fatal(err)
			}
			last := msgs[len(msgs)-1]
			if last.SenderID != "host" || !last.ReturnedAfterTakeover || last.Kind != collabwire.GroupMessageKindStatement || last.Text != "late chair answer" {
				t.Fatalf("last message = %+v, want quarantined late chair reply", last)
			}
		})
	}
}
