//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Design section 8 point 4: a child's report held behind its parent's owner turn reaches the parent in that turn, at its
// next Persona tool call, without the turn ending first; it is shown once, and not sent again after the turn.
func TestChildReportReachesTheParentAtItsNextToolCallInTheTurn(t *testing.T) {
	s, h, st, cfg, child, parent := a2aAssistantWakeFixture(t)
	ctx := t.Context()

	raw, _ := json.Marshal(map[string]any{"machine_id": child.Ref.Machine, "session_id": child.Ref.Session,
		"message_id": "inturn-req-1", "text": "Check the flight times."})
	res := s.a2aTool(ctx, parent, "a2a_send", raw)
	if res.IsError {
		t.Fatalf("a2a_send: %s", resultText(res))
	}
	var view a2aTaskView
	if err := json.Unmarshal([]byte(resultText(res)), &view); err != nil || view.ID == "" {
		t.Fatalf("a2a_send view: %v (%s)", err, resultText(res))
	}
	task, err := decodeA2A(st.A2AGet(ctx, view.ID)) // the child got the request and asks its parent a question
	if err != nil || task == nil {
		t.Fatalf("load task: %v %v", task, err)
	}
	task.Events[0].Delivery = a2aDelivered
	task.Wake = true
	task.append(a2aReturn(task, a2aEvent{ID: "child-q-1", Kind: "status", State: a2aInput, Text: "Which airport, the city or the coast?"}))
	if err := s.a2aSave(ctx, st, task); err != nil {
		t.Fatal(err)
	}
	seq := task.Events[len(task.Events)-1].Seq

	s.userSpoke(parent.Session) // the owner is in a turn with the parent: no message can deliver the report now
	sent := len(h.sentCalls())
	task = processMemA2A(t, s, st, cfg, view.ID)
	if got := task.Events[a2aEventIndex(task, seq)].Delivery; got != a2aQueued || len(h.sentCalls()) != sent {
		t.Fatalf("the report went out during the owner's turn: delivery %q, calls %d", got, len(h.sentCalls())-sent)
	}
	if !s.a2aOwnerTurnActive(parent.Session, time.Now()) {
		t.Fatal("the owner's turn ended: the test must show the report inside it")
	}

	out := s.a2aAttachInTurn(ctx, parent.Session, proto.TextResult("listed", false)) // its next tool call carries it
	if len(out.Content) != 2 || out.Content[0].Text != "listed" || !strings.Contains(out.Content[1].Text, "Which airport") {
		t.Fatalf("the tool call did not carry the child's report: %+v", out.Content)
	}
	task, _ = decodeA2A(st.A2AGet(ctx, view.ID))
	if got := task.Events[a2aEventIndex(task, seq)].Delivery; got != a2aDelivered {
		t.Fatalf("report delivery %q after the tool call showed it, want delivered", got)
	}
	if again := s.a2aAttachInTurn(ctx, parent.Session, proto.TextResult("again", false)); len(again.Content) != 1 {
		t.Fatalf("the report was shown twice: %+v", again.Content) // once, and not sent again after the turn
	}
	h.mu.Lock()
	h.sessions[parent.Machine][0].Status = proto.StatusDone
	h.mu.Unlock()
	s.ownerRoundsSeen([]proto.Session{{SessionID: parent.Session, Assistant: true, Status: proto.StatusDone, Agent: "claude"}})
	processMemA2A(t, s, st, cfg, view.ID)
	for _, c := range h.sentCalls()[sent:] {
		if strings.Contains(string(c.Params), "Which airport") {
			t.Fatalf("the report was delivered again after the turn: %s", c.Params)
		}
	}
}

// A report the delivery already sent is not shown again by a tool call.
func TestDeliveredReportIsNotAttachedAgain(t *testing.T) {
	s, _, st, _, child, parent := a2aAssistantWakeFixture(t)
	ctx := t.Context()
	raw, _ := json.Marshal(map[string]any{"machine_id": child.Ref.Machine, "session_id": child.Ref.Session,
		"message_id": "inturn-req-2", "text": "Book the hotel."})
	var view a2aTaskView
	if err := json.Unmarshal([]byte(resultText(s.a2aTool(ctx, parent, "a2a_send", raw))), &view); err != nil {
		t.Fatal(err)
	}
	task, _ := decodeA2A(st.A2AGet(ctx, view.ID))
	task.Events[0].Delivery = a2aDelivered
	task.Wake = true
	task.append(a2aReturn(task, a2aEvent{ID: "child-p-1", Kind: "status", State: a2aInput, Text: "Two rooms or one?"}))
	i := len(task.Events) - 1
	s.a2aHoldInTurn(ctx, task, i, parent, child.Ref, proto.Session{Assistant: true})
	task.Events[i].Delivery = a2aDelivered // the ordinary delivery won the race
	if err := s.a2aSave(ctx, st, task); err != nil {
		t.Fatal(err)
	}
	if out := s.a2aAttachInTurn(ctx, parent.Session, proto.TextResult("ok", false)); len(out.Content) != 1 {
		t.Fatalf("a delivered report was attached again: %+v", out.Content)
	}
}

// X7/G22: a queued parent-chain conversation_send reaches the running turn via its next tool call, claimed once.
func TestConversationRelayReachesRunningTurnInTurn(t *testing.T) {
	s, f := newQuietService(t)
	t.Cleanup(func() { stopRelayTimer(s, "conv1") })
	ctx := t.Context()
	f.mu.Lock()
	f.known["conv2"] = true
	f.mu.Unlock()
	f.setSessions("server", proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusWorking, Agent: "claude"}, proto.Session{SessionID: "conv2", MachineID: "server", Assistant: true, Status: proto.StatusIdle, Agent: "claude"})
	args, _ := json.Marshal(map[string]any{"id": "conv1", "text": "Parent alert: the baseline moved, wrap up the research."})
	receipt, err := s.toolConversationSend(ctx, "conv2", args)
	if err != nil {
		t.Fatalf("toolConversationSend: %v", err)
	}
	if !strings.Contains(receipt, "is running") {
		t.Fatalf("running-turn receipt: %s", receipt)
	}
	if n := s.queuedFor("conv1"); n != 1 {
		t.Fatalf("queuedFor(conv1)=%d want 1", n)
	}
	out := s.a2aAttachInTurn(ctx, "conv1", proto.TextResult("tool-ok", false))
	if len(out.Content) != 2 || out.Content[0].Text != "tool-ok" {
		t.Fatalf("tool block plus one relay block: %+v", out.Content)
	}
	block := out.Content[1].Text
	if !strings.Contains(block, "Parent alert") || !strings.Contains(block, "baseline moved") {
		t.Fatalf("relay text: %s", block)
	}
	if n := s.queuedFor("conv1"); n != 0 {
		t.Fatalf("relay not claimed in-turn: queued=%d", n)
	}
	if again := s.a2aAttachInTurn(ctx, "conv1", proto.TextResult("again", false)); len(again.Content) != 1 {
		t.Fatalf("relay shown twice: %+v", again.Content)
	}
	done := proto.Session{SessionID: "conv1", MachineID: "server", Assistant: true, Status: proto.StatusDone}
	f.setSessions("server", done)
	s.ownerRoundsSeen([]proto.Session{done})
	s.drainRelays("server", []proto.Session{done})
	if got := f.sentTo("conv1"); got != 0 {
		t.Fatalf("claimed relay redelivered by drain: %d sends", got)
	}
}
func TestInTurnBlockWakePathLeavesConversationRelays(t *testing.T) {
	s, _ := newQuietService(t)
	ctx := t.Context()
	msg := relayMsg{From: "conv2", FromTitle: "Parent", Tool: "conversation_send", Text: "keep me for a tool call", At: time.Now().UTC()}
	if n := s.queueRelay("conv1", msg); n != 1 {
		t.Fatalf("queueRelay=%d", n)
	}
	s.holdConversationInTurn(ctx, "conv1", msg)
	if merged := s.inTurnBlock(ctx, "conv1", false); merged != "" {
		t.Fatalf("inTurnBlock(includeConv=false) must not take conv relays: %q", merged)
	}
	if merged, claim := s.takeInTurnForWake(ctx, nil, "conv1"); merged != "" || !claim.empty() {
		t.Fatalf("takeInTurnForWake must not take conv relays: merged=%q claim=%+v", merged, claim)
	}
	if merged := s.inTurnBlock(ctx, "conv1", true); !strings.Contains(merged, "keep me for a tool call") {
		t.Fatalf("tool path must carry relay: %q", merged)
	}
	if n := s.queuedFor("conv1"); n != 0 {
		t.Fatalf("claimed relay should leave queue, got %d", n)
	}
}

// C: receipt events stay in seq order; a later queued event waits while an earlier one is queued/sending.
func TestA2ADeliverySequenceGate(t *testing.T) {
	task := &a2aTask{}
	task.append(a2aEvent{ID: "e0", Kind: "message", State: a2aSubmitted, Delivery: a2aDelivered})
	task.append(a2aEvent{ID: "auth", Kind: "status", State: a2aAuth, Delivery: a2aSending})
	task.append(a2aEvent{ID: "resumed", Kind: "status", State: a2aWorking, Delivery: a2aQueued})
	if !a2aEarlierDeliveryPending(task, 2) || a2aEarlierDeliveryPending(task, 1) {
		t.Fatal("earlier-pending gate wrong")
	}
	s, _ := newQuietService(t)
	changed, err := s.a2aDeliver(t.Context(), nil, task, 2, a2aRef{Machine: "mac", Session: "parent"}, a2aRef{Machine: "box", Session: "child"})
	if err != nil || changed {
		t.Fatalf("gate must defer: changed=%v err=%v", changed, err)
	}
	if task.Events[2].Delivery != a2aQueued {
		t.Fatalf("deferred event must stay queued: %q", task.Events[2].Delivery)
	}
	task.Events[1].Delivery = a2aDelivered
	if a2aEarlierDeliveryPending(task, 2) {
		t.Fatal("delivered earlier event must open the gate")
	}
}

type wakeOutcomeA2AHub struct {
	*a2aTestHub
	mu          sync.Mutex
	entered     chan struct{}
	release     chan struct{}
	releaseOnce sync.Once
	blockOn     int
	resp        json.RawMessage
	err         error
}

func (h *wakeOutcomeA2AHub) unblock() {
	if h.release != nil {
		h.releaseOnce.Do(func() { close(h.release) })
	}
}

func (h *wakeOutcomeA2AHub) DeviceCall(ctx context.Context, call DeviceCall) (json.RawMessage, error) {
	if call.Method == "session.a2a.send" {
		h.mu.Lock()
		shouldBlock := h.blockOn > 0
		if shouldBlock {
			h.blockOn--
		}
		entered, release := h.entered, h.release
		resp, err := h.resp, h.err
		h.mu.Unlock()
		if shouldBlock {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			h.mu.Lock()
			resp, err = h.resp, h.err
			h.mu.Unlock()
		}
		h.a2aTestHub.mu.Lock()
		h.a2aTestHub.sends = append(h.a2aTestHub.sends, call)
		h.a2aTestHub.mu.Unlock()
		if resp == nil {
			resp = json.RawMessage(`{}`)
		}
		return resp, err
	}
	return h.a2aTestHub.DeviceCall(ctx, call)
}

func seedHeldChildReport(t *testing.T, s *Service, st a2aStore, parent, child a2aRef, msgID, text string) (*a2aTask, int) {
	t.Helper()
	ctx := t.Context()
	raw, _ := json.Marshal(map[string]any{
		"machine_id": child.Machine,
		"session_id": child.Session,
		"message_id": msgID,
		"text":       "Run child task " + msgID,
	})
	res := s.a2aTool(ctx, parent, "a2a_send", raw)
	if res.IsError {
		t.Fatalf("a2a_send(%s): %s", msgID, resultText(res))
	}
	var view a2aTaskView
	if err := json.Unmarshal([]byte(resultText(res)), &view); err != nil || view.ID == "" {
		t.Fatalf("a2a_send(%s) view: %v (%s)", msgID, err, resultText(res))
	}
	task, err := decodeA2A(st.A2AGet(ctx, view.ID))
	if err != nil || task == nil {
		t.Fatalf("load task %s: %v", view.ID, err)
	}
	task.Events[0].Delivery = a2aDelivered
	task.Wake = true
	task.append(a2aReturn(task, a2aEvent{ID: msgID + "-report", Kind: "status", State: a2aComplete, Text: text}))
	if err := s.a2aSave(ctx, st, task); err != nil {
		t.Fatal(err)
	}
	idx := len(task.Events) - 1
	s.a2aHoldInTurn(ctx, task, idx, parent, child, proto.Session{SessionID: parent.Session, Assistant: true})
	return task, task.Events[idx].Seq
}

func seedWakePermissionCard(s *Service, id, session string) (proto.Interaction, *pending) {
	now := time.Now()
	ix := proto.Interaction{
		ID: id, MachineID: "box", SessionID: session, Kind: proto.IxPermission, ToolName: "Bash",
		ToolInput: json.RawMessage(`{"command":"go test ./..."}`), CreatedAt: now, ExpiresAt: now.Add(48 * time.Hour),
	}
	p := &pending{ix: ix, done: make(chan proto.Resolution, 1)}
	s.fleet.mu.Lock()
	s.ixMapLocked()[ix.ID] = p
	s.fleet.mu.Unlock()
	return ix, p
}

func TestA2AWakeFailurePreservesPiggybackedReportAndCards(t *testing.T) {
	t.Run("no-delivery wake restores held child report, chain card, and supervisory card", func(t *testing.T) {
		s, baseHub, st, cfg, caller, parent := a2aAssistantWakeFixture(t)
		now, clockMu := a2aVirtualClock(s, time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))
		wh := &wakeOutcomeA2AHub{
			a2aTestHub: baseHub,
			err:        &rpc.Error{Code: "a2a_session_busy", Message: "session busy"},
		}
		t.Cleanup(wh.unblock)
		s.hub = wh
		ctx := t.Context()

		// 1. Hold a queued child report for the idle-released assistant.
		reportTask, reportSeq := seedHeldChildReport(t, s, st, parent, caller.Ref, "wake-fail-child", "Child report must survive failed wake.")

		// 2. Hold a chain-relayed card (with durable relay queue entry) and a supervisory card.
		heldAt := time.Now().Add(-2 * time.Minute).UTC()
		chainIX, chainPending := seedWakePermissionCard(s, "ix_wake_chain", "child-agent")
		chainPending.route = &askRoute{ladder: []string{parent.Session}, onChain: true, routedAt: heldAt, since: heldAt, held: heldAt}
		chainMsg := routedCardRelay(chainIX, cardAgentPermission, heldAt, prompts.RoutedCard{})
		chainMsg.CardRouted = true
		s.relays.mu.Lock()
		s.relayLocked(ctx)
		s.relays.st.Queue = map[string][]relayMsg{parent.Session: {chainMsg}}
		s.relays.mu.Unlock()
		s.a2aInTurn.Hold(parent.Session, "card:"+chainIX.ID, time.Now(), inTurnNote{card: chainIX.ID, at: chainMsg.At, text: "chain card body", relayed: true})

		supIX, supPending := seedWakePermissionCard(s, "ix_wake_sup", "child-agent-2")
		supPending.route = &askRoute{todo: "todo-1", ladder: []string{parent.Session}, routedAt: heldAt, since: heldAt, held: heldAt}
		s.a2aInTurn.Hold(parent.Session, "card:"+supIX.ID, time.Now(), inTurnNote{card: supIX.ID, at: heldAt, text: "supervisory card body"})

		// 3. Another task triggers an assistant wake that fails with a2aNoDelivery.
		wakeTask, err := s.a2aStart(ctx, st, cfg, caller, parent, "wake-fail-primary", "", "Primary wake request.", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.a2aProcess(ctx, st, cfg, wakeTask); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "failed wake finishes and clears in-flight state", func() bool {
			cur, err := decodeA2A(st.A2AGet(ctx, wakeTask.ID))
			return err == nil && cur != nil && cur.Events[0].Delivery == a2aQueued && !s.a2aWakes.isInFlight(parent)
		})

		// The failed wake included the piggybacked items in the rejected prompt.
		calls := baseHub.sentCalls()
		if len(calls) != 1 {
			t.Fatalf("first wake calls = %d, want 1", len(calls))
		}
		first := string(calls[0].Params)
		for _, want := range []string{"Child report must survive failed wake.", "chain card body", "supervisory card body"} {
			if !strings.Contains(first, want) {
				t.Fatalf("first rejected wake missing piggybacked text %q: %s", want, first)
			}
		}

		// Piggybacked child report must be rolled back to queued (never falsely marked delivered).
		curReport, err := decodeA2A(st.A2AGet(ctx, reportTask.ID))
		if err != nil || curReport == nil {
			t.Fatalf("load report task: %v", err)
		}
		if got := curReport.Events[a2aEventIndex(curReport, reportSeq)].Delivery; got != a2aQueued {
			t.Fatalf("piggybacked child report delivery = %q after no-delivery wake, want %q", got, a2aQueued)
		}

		// Both approval cards must be restored to undelivered with original since/inTurn and chain relay intact.
		s.fleet.mu.Lock()
		chainDelivered, chainInTurn, chainSince := chainPending.route.delivered, chainPending.route.inTurn, chainPending.route.since
		supDelivered, supInTurn, supSince := supPending.route.delivered, supPending.route.inTurn, supPending.route.since
		s.fleet.mu.Unlock()
		if chainDelivered || !chainInTurn.IsZero() || !chainSince.Equal(heldAt) {
			t.Fatalf("chain card route not restored: delivered=%v inTurn=%v since=%v want false/zero/%v", chainDelivered, chainInTurn, chainSince, heldAt)
		}
		if supDelivered || !supInTurn.IsZero() || !supSince.Equal(heldAt) {
			t.Fatalf("supervisory card route not restored: delivered=%v inTurn=%v since=%v want false/zero/%v", supDelivered, supInTurn, supSince, heldAt)
		}
		if q := s.queuedFor(parent.Session); q != 1 {
			t.Fatalf("chain card relay queue length = %d after no-delivery wake, want 1", q)
		}

		// A subsequent successful wake carries the restored report and cards and marks the report delivered.
		wh.mu.Lock()
		wh.err = nil
		wh.mu.Unlock()
		clockMu.Lock()
		*now = now.Add(a2aWakeCoalesceWindow + time.Second)
		clockMu.Unlock()
		wakeTask, err = decodeA2A(st.A2AGet(ctx, wakeTask.ID))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.a2aProcess(ctx, st, cfg, wakeTask); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "retry wake succeeds and delivers piggybacked report", func() bool {
			cur, err := decodeA2A(st.A2AGet(ctx, reportTask.ID))
			return err == nil && cur != nil && cur.Events[a2aEventIndex(cur, reportSeq)].Delivery == a2aDelivered && !s.a2aWakes.isInFlight(parent)
		})
		calls = baseHub.sentCalls()
		if len(calls) != 2 {
			t.Fatalf("sent calls = %d, want 2", len(calls))
		}
		second := string(calls[1].Params)
		for _, want := range []string{"Child report must survive failed wake.", "chain card body", "supervisory card body"} {
			if !strings.Contains(second, want) {
				t.Fatalf("retry wake missing restored piggybacked text %q: %s", want, second)
			}
		}
		if q := s.queuedFor(parent.Session); q != 0 {
			t.Fatalf("chain card relay still queued after successful retry wake: %d", q)
		}
	})

	t.Run("card answered while wake is in flight is not resurrected on no-delivery failure", func(t *testing.T) {
		s, baseHub, st, cfg, caller, parent := a2aAssistantWakeFixture(t)
		wh := &wakeOutcomeA2AHub{
			a2aTestHub: baseHub,
			entered:    make(chan struct{}),
			release:    make(chan struct{}),
			blockOn:    1,
			err:        &rpc.Error{Code: "a2a_session_busy", Message: "session busy"},
		}
		t.Cleanup(wh.unblock)
		s.hub = wh
		ctx := t.Context()

		heldAt := time.Now().Add(-time.Minute).UTC()
		chainIX, p := seedWakePermissionCard(s, "ix_answered_inflight", "child-agent")
		p.route = &askRoute{ladder: []string{parent.Session}, onChain: true, routedAt: heldAt, since: heldAt, held: heldAt}
		chainMsg := routedCardRelay(chainIX, cardAgentPermission, heldAt, prompts.RoutedCard{})
		chainMsg.CardRouted = true
		s.relays.mu.Lock()
		s.relayLocked(ctx)
		s.relays.st.Queue = map[string][]relayMsg{parent.Session: {chainMsg}}
		s.relays.mu.Unlock()
		s.a2aInTurn.Hold(parent.Session, "card:"+chainIX.ID, time.Now(), inTurnNote{card: chainIX.ID, at: chainMsg.At, text: "answered card", relayed: true})

		wakeTask, err := s.a2aStart(ctx, st, cfg, caller, parent, "wake-answered-card", "", "Primary wake.", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.a2aProcess(ctx, st, cfg, wakeTask); err != nil {
			t.Fatal(err)
		}
		select {
		case <-wh.entered:
		case <-time.After(3 * time.Second):
			t.Fatal("wake did not enter node call")
		}

		// Card is answered while the wake is in flight.
		s.fleet.mu.Lock()
		p.claimed = true
		s.fleet.mu.Unlock()
		wh.unblock()

		waitFor(t, "failed wake finishes", func() bool {
			cur, err := decodeA2A(st.A2AGet(ctx, wakeTask.ID))
			return err == nil && cur != nil && cur.Events[0].Delivery == a2aQueued && !s.a2aWakes.isInFlight(parent)
		})
		if q := s.queuedFor(parent.Session); q != 0 {
			t.Fatalf("answered card relay was resurrected into queue: %d", q)
		}
		if out := s.a2aAttachInTurn(ctx, parent.Session, proto.TextResult("ok", false)); len(out.Content) != 1 {
			t.Fatalf("answered card was resurrected into in-turn book: %+v", out.Content)
		}
	})

	t.Run("superseded input_required report answered while wake is in flight is discarded on no-delivery", func(t *testing.T) {
		s, baseHub, st, cfg, caller, parent := a2aAssistantWakeFixture(t)
		wh := &wakeOutcomeA2AHub{
			a2aTestHub: baseHub,
			entered:    make(chan struct{}),
			release:    make(chan struct{}),
			blockOn:    1,
			err:        &rpc.Error{Code: "a2a_session_busy", Message: "session busy"},
		}
		t.Cleanup(wh.unblock)
		s.hub = wh
		ctx := t.Context()

		// Seed a task with a queued input_required question held in-turn for parent.
		raw, _ := json.Marshal(map[string]any{
			"machine_id": caller.Ref.Machine,
			"session_id": caller.Ref.Session,
			"message_id": "wake-superseded-q-req",
			"text":       "Ask question.",
		})
		res := s.a2aTool(ctx, parent, "a2a_send", raw)
		if res.IsError {
			t.Fatalf("a2a_send: %s", resultText(res))
		}
		var view a2aTaskView
		if err := json.Unmarshal([]byte(resultText(res)), &view); err != nil {
			t.Fatal(err)
		}
		qTask, err := decodeA2A(st.A2AGet(ctx, view.ID))
		if err != nil || qTask == nil {
			t.Fatalf("load qTask: %v", err)
		}
		qTask.Events[0].Delivery = a2aDelivered
		qTask.Wake = true
		qTask.append(a2aReturn(qTask, a2aEvent{ID: "child-q-inflight", Kind: "status", State: a2aInput, Text: "Which branch?"}))
		if err := s.a2aSave(ctx, st, qTask); err != nil {
			t.Fatal(err)
		}
		qIdx := len(qTask.Events) - 1
		qSeq := qTask.Events[qIdx].Seq
		s.a2aHoldInTurn(ctx, qTask, qIdx, parent, caller.Ref, proto.Session{SessionID: parent.Session, Assistant: true})

		wakeTask, err := s.a2aStart(ctx, st, cfg, caller, parent, "wake-superseded-primary", "", "Primary wake.", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.a2aProcess(ctx, st, cfg, wakeTask); err != nil {
			t.Fatal(err)
		}
		select {
		case <-wh.entered:
		case <-time.After(3 * time.Second):
			t.Fatal("wake did not enter node call")
		}

		// While the wake is in flight, the parent answers the input_required question via a2aContinue.
		if _, err := s.a2aMutate(ctx, st, cfg, a2aSessionCaller(parent), qTask.ID, func(cur *a2aTask) (bool, error) {
			return a2aContinue(cur, "parent-answer-1", "Use main.")
		}); err != nil {
			t.Fatalf("a2aContinue: %v", err)
		}
		wh.unblock()

		waitFor(t, "failed wake finishes", func() bool {
			cur, err := decodeA2A(st.A2AGet(ctx, wakeTask.ID))
			return err == nil && cur != nil && cur.Events[0].Delivery == a2aQueued && !s.a2aWakes.isInFlight(parent)
		})
		curQ, err := decodeA2A(st.A2AGet(ctx, qTask.ID))
		if err != nil || curQ == nil {
			t.Fatal(err)
		}
		if got := curQ.Events[a2aEventIndex(curQ, qSeq)].Delivery; got != a2aDiscarded {
			t.Fatalf("answered input_required delivery = %q after no-delivery wake, want %q", got, a2aDiscarded)
		}
		if a2aEarlierDeliveryPending(curQ, len(curQ.Events)-1) {
			t.Fatal("discarded input_required event must not block the newer answer behind seq gate (C)")
		}
		if out := s.a2aAttachInTurn(ctx, parent.Session, proto.TextResult("ok", false)); len(out.Content) != 1 {
			t.Fatalf("superseded input_required report was resurrected into in-turn book: %+v", out.Content)
		}
	})

	t.Run("canceled task report while wake is in flight is discarded on no-delivery", func(t *testing.T) {
		s, baseHub, st, cfg, caller, parent := a2aAssistantWakeFixture(t)
		wh := &wakeOutcomeA2AHub{
			a2aTestHub: baseHub,
			entered:    make(chan struct{}),
			release:    make(chan struct{}),
			blockOn:    1,
			err:        &rpc.Error{Code: "a2a_session_busy", Message: "session busy"},
		}
		t.Cleanup(wh.unblock)
		s.hub = wh
		ctx := t.Context()

		reportTask, reportSeq := seedHeldChildReport(t, s, st, parent, caller.Ref, "wake-cancel-child", "Progress before cancel.")
		// Keep reportTask non-terminal (working progress) so a2aCancelReleased cancels it while in flight.
		reportTask, err := decodeA2A(st.A2AGet(ctx, reportTask.ID))
		if err != nil {
			t.Fatal(err)
		}
		reportTask.State = a2aWorking
		reportTask.Events[a2aEventIndex(reportTask, reportSeq)].State = a2aWorking
		if err := s.a2aSave(ctx, st, reportTask); err != nil {
			t.Fatal(err)
		}

		wakeTask, err := s.a2aStart(ctx, st, cfg, caller, parent, "wake-cancel-primary", "", "Primary wake.", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.a2aProcess(ctx, st, cfg, wakeTask); err != nil {
			t.Fatal(err)
		}
		select {
		case <-wh.entered:
		case <-time.After(3 * time.Second):
			t.Fatal("wake did not enter node call")
		}

		if _, err := s.a2aMutate(ctx, st, cfg, a2aSessionCaller(parent), reportTask.ID, a2aCancelReleased); err != nil {
			t.Fatalf("a2aCancelReleased: %v", err)
		}
		wh.unblock()

		waitFor(t, "failed wake finishes", func() bool {
			cur, err := decodeA2A(st.A2AGet(ctx, wakeTask.ID))
			return err == nil && cur != nil && cur.Events[0].Delivery == a2aQueued && !s.a2aWakes.isInFlight(parent)
		})
		curReport, err := decodeA2A(st.A2AGet(ctx, reportTask.ID))
		if err != nil || curReport == nil {
			t.Fatal(err)
		}
		if got := curReport.Events[a2aEventIndex(curReport, reportSeq)].Delivery; got != a2aDiscarded {
			t.Fatalf("canceled task report delivery = %q after no-delivery wake, want %q", got, a2aDiscarded)
		}
		if out := s.a2aAttachInTurn(ctx, parent.Session, proto.TextResult("ok", false)); len(out.Content) != 1 {
			t.Fatalf("canceled task report was resurrected into in-turn book: %+v", out.Content)
		}
	})

	t.Run("supervisory sigAsk defers while wake carrying its card is in flight, restores on no-delivery, and retires on success", func(t *testing.T) {
		s, baseHub, st, cfg, caller, parent := a2aAssistantWakeFixture(t)
		now, clockMu := a2aVirtualClock(s, time.Date(2026, 12, 9, 11, 0, 0, 0, time.UTC))
		wh := &wakeOutcomeA2AHub{
			a2aTestHub: baseHub,
			entered:    make(chan struct{}),
			release:    make(chan struct{}),
			blockOn:    1,
			err:        &rpc.Error{Code: "a2a_session_busy", Message: "session busy"},
		}
		t.Cleanup(wh.unblock)
		s.hub = wh
		ctx := t.Context()

		todo := Todo{ID: "todo-wake-ask", Title: "Deploy check", Supervision: &Supervision{Round: 1}}
		s.todos.mu.Lock()
		s.todos.loaded = true
		if s.todos.todos == nil {
			s.todos.todos = map[string]*Todo{}
		}
		s.todos.todos[todo.ID] = &todo
		s.todos.mu.Unlock()

		heldAt := time.Now().Add(-time.Minute).UTC()
		supIX, supPending := seedWakePermissionCard(s, "ix_sup_inflight", "child-agent")
		supPending.route = &askRoute{todo: todo.ID, ladder: []string{parent.Session}, routedAt: heldAt, since: heldAt, held: heldAt}
		s.a2aInTurn.Hold(parent.Session, "card:"+supIX.ID, time.Now(), inTurnNote{card: supIX.ID, at: heldAt, text: "sup card in flight"})

		sig := superviseSignal{Todo: todo.ID, Kind: sigAsk, To: parent.Session, Key: supIX.ID + "@0"}
		queuedMsg := relayMsg{Tool: superviseTool, Signals: encodeDigestSignals([]superviseSignal{sig}), At: heldAt}

		wakeTask, err := s.a2aStart(ctx, st, cfg, caller, parent, "wake-sigask-1", "", "Primary wake.", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.a2aProcess(ctx, st, cfg, wakeTask); err != nil {
			t.Fatal(err)
		}
		select {
		case <-wh.entered:
		case <-time.After(3 * time.Second):
			t.Fatal("wake did not enter node call")
		}

		// While the wake is in flight, both digestEntryChecked and recheckQueuedDigestDetailed must defer (not drop as moot/stale).
		if _, ok, deferRetry := s.digestEntryChecked(ctx, sig, ""); ok || !deferRetry {
			t.Fatalf("digestEntryChecked during in-flight wake = (ok=%v, deferRetry=%v), want (false, true)", ok, deferRetry)
		}
		if _, stale, keep, _ := s.recheckQueuedDigestDetailed(ctx, parent.Session, queuedMsg); stale || !keep {
			t.Fatalf("recheckQueuedDigestDetailed during in-flight wake = (stale=%v, keep=%v), want (false, true)", stale, keep)
		}

		// No-delivery failure restores the supervisory card so digestEntryChecked sees it again immediately.
		wh.unblock()
		waitFor(t, "failed wake restores supervisory card", func() bool {
			cur, err := decodeA2A(st.A2AGet(ctx, wakeTask.ID))
			return err == nil && cur != nil && cur.Events[0].Delivery == a2aQueued && !s.a2aWakes.isInFlight(parent)
		})
		if e, ok, deferRetry := s.digestEntryChecked(ctx, sig, ""); !ok || deferRetry || len(e.Asks) != 1 || e.Asks[0].ID != supIX.ID {
			t.Fatalf("digestEntryChecked after no-delivery rollback = (ok=%v, deferRetry=%v, asks=%+v), want card %s", ok, deferRetry, e.Asks, supIX.ID)
		}

		// A subsequent successful wake commits the card and clears wakeInFlight so sigAsk retires cleanly as moot.
		wh.mu.Lock()
		wh.err = nil
		wh.mu.Unlock()
		clockMu.Lock()
		*now = now.Add(a2aWakeCoalesceWindow + time.Second)
		clockMu.Unlock()
		wakeTask, err = decodeA2A(st.A2AGet(ctx, wakeTask.ID))
		if err != nil {
			t.Fatal(err)
		}
		if err := s.a2aProcess(ctx, st, cfg, wakeTask); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "retry wake succeeds and clears wakeInFlight", func() bool {
			cur, err := decodeA2A(st.A2AGet(ctx, wakeTask.ID))
			return err == nil && cur != nil && cur.Events[0].Delivery == a2aDelivered && !s.a2aWakes.isInFlight(parent)
		})
		if _, ok, deferRetry := s.digestEntryChecked(ctx, sig, ""); ok || deferRetry {
			t.Fatalf("digestEntryChecked after successful wake = (ok=%v, deferRetry=%v), want (false, false)", ok, deferRetry)
		}
	})
}

func TestA2AWakeInFlightAndOutcomesForPiggybackedReport(t *testing.T) {
	t.Run("sending while wake is in flight and delivered on success", func(t *testing.T) {
		s, baseHub, st, cfg, caller, parent := a2aAssistantWakeFixture(t)
		wh := &wakeOutcomeA2AHub{
			a2aTestHub: baseHub,
			entered:    make(chan struct{}),
			release:    make(chan struct{}),
			blockOn:    1,
		}
		t.Cleanup(wh.unblock)
		s.hub = wh
		ctx := t.Context()

		reportTask, reportSeq := seedHeldChildReport(t, s, st, parent, caller.Ref, "wake-ok-child", "In-flight child report.")
		wakeTask, err := s.a2aStart(ctx, st, cfg, caller, parent, "wake-ok-primary", "", "Wake primary.", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.a2aProcess(ctx, st, cfg, wakeTask); err != nil {
			t.Fatal(err)
		}
		select {
		case <-wh.entered:
		case <-time.After(3 * time.Second):
			t.Fatal("wake did not enter node call")
		}

		cur, err := decodeA2A(st.A2AGet(ctx, reportTask.ID))
		if err != nil || cur == nil {
			t.Fatal(err)
		}
		if got := cur.Events[a2aEventIndex(cur, reportSeq)].Delivery; got != a2aSending {
			t.Fatalf("piggybacked report delivery while wake in flight = %q, want %q", got, a2aSending)
		}
		if out := s.a2aAttachInTurn(ctx, parent.Session, proto.TextResult("ok", false)); len(out.Content) != 1 {
			t.Fatalf("in-flight piggybacked report was shown again by tool call: %+v", out.Content)
		}

		wh.unblock()
		waitFor(t, "piggybacked report marked delivered on wake success", func() bool {
			cur, err := decodeA2A(st.A2AGet(ctx, reportTask.ID))
			return err == nil && cur != nil && cur.Events[a2aEventIndex(cur, reportSeq)].Delivery == a2aDelivered && !s.a2aWakes.isInFlight(parent)
		})
	})

	t.Run("queued node response finalizes piggybacked report as delivered", func(t *testing.T) {
		s, baseHub, st, cfg, caller, parent := a2aAssistantWakeFixture(t)
		wh := &wakeOutcomeA2AHub{
			a2aTestHub: baseHub,
			resp:       json.RawMessage(`{"queued":true}`),
		}
		s.hub = wh
		ctx := t.Context()

		reportTask, reportSeq := seedHeldChildReport(t, s, st, parent, caller.Ref, "wake-queued-child", "Queued node piggyback.")
		wakeTask, err := s.a2aStart(ctx, st, cfg, caller, parent, "wake-queued-primary", "", "Wake queued primary.", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.a2aProcess(ctx, st, cfg, wakeTask); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "queued wake completes", func() bool {
			cur, err := decodeA2A(st.A2AGet(ctx, reportTask.ID))
			return err == nil && cur != nil && cur.Events[a2aEventIndex(cur, reportSeq)].Delivery == a2aDelivered && !s.a2aWakes.isInFlight(parent)
		})
		curWake, err := decodeA2A(st.A2AGet(ctx, wakeTask.ID))
		if err != nil || curWake == nil {
			t.Fatal(err)
		}
		if got := curWake.Events[0].Delivery; got != a2aSending {
			t.Fatalf("primary wake delivery after queued node response = %q, want %q", got, a2aSending)
		}
	})

	t.Run("ambiguous error marks piggybacked report uncertain", func(t *testing.T) {
		s, baseHub, st, cfg, caller, parent := a2aAssistantWakeFixture(t)
		wh := &wakeOutcomeA2AHub{
			a2aTestHub: baseHub,
			err:        errors.New("transport deadline exceeded"),
		}
		s.hub = wh
		ctx := t.Context()

		reportTask, reportSeq := seedHeldChildReport(t, s, st, parent, caller.Ref, "wake-uncertain-child", "Uncertain piggyback.")
		wakeTask, err := s.a2aStart(ctx, st, cfg, caller, parent, "wake-uncertain-primary", "", "Wake uncertain primary.", false, nil)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.a2aProcess(ctx, st, cfg, wakeTask); err != nil {
			t.Fatal(err)
		}
		waitFor(t, "ambiguous error finishes primary wake", func() bool {
			cur, err := decodeA2A(st.A2AGet(ctx, wakeTask.ID))
			return err == nil && cur != nil && cur.Events[0].Delivery == a2aUncertain && !s.a2aWakes.isInFlight(parent)
		})
		curReport, err := decodeA2A(st.A2AGet(ctx, reportTask.ID))
		if err != nil || curReport == nil {
			t.Fatal(err)
		}
		if got := curReport.Events[a2aEventIndex(curReport, reportSeq)].Delivery; got != a2aUncertain {
			t.Fatalf("piggybacked report delivery after ambiguous wake error = %q, want %q", got, a2aUncertain)
		}
	})
}
