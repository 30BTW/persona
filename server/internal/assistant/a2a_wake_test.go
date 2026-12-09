//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func a2aVirtualClock(s *Service, start time.Time) (*time.Time, *sync.Mutex) {
	now := start
	var mu sync.Mutex
	s.a2aWakes.mu.Lock()
	s.a2aWakes.nowFn = func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	s.a2aWakes.mu.Unlock()
	return &now, &mu
}

func a2aMust(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func a2aSendArgs(machine, session, messageID, text string) []byte {
	raw, _ := json.Marshal(map[string]any{
		"machine_id": machine, "session_id": session, "message_id": messageID, "text": text,
	})
	return raw
}

func TestA2ANewRequestWakesIdleReleasedAssistantConversation(t *testing.T) {
	s, h, st, cfg, caller, target := a2aAssistantWakeFixture(t)
	ctx := t.Context()

	rawArgs := a2aSendArgs(target.Machine, target.Session, "wake-req-1", "Please summarize the build status.")
	res := s.a2aTool(ctx, caller.Ref, "a2a_send", rawArgs)
	if res.IsError {
		t.Fatalf("a2a_send to idle-released assistant failed: %s", resultText(res))
	}
	var view a2aTaskView
	if err := json.Unmarshal([]byte(resultText(res)), &view); err != nil {
		t.Fatalf("decode a2a_send view: %v (%s)", err, resultText(res))
	}
	if view.ID == "" {
		t.Fatalf("missing task_id: %+v", view)
	}
	if !strings.Contains(view.WaitingReason, "Waking the idle-released assistant conversation") {
		t.Fatalf("initial waiting_reason = %q, want wake explanation", view.WaitingReason)
	}

	task, err := decodeA2A(st.A2AGet(ctx, view.ID))
	if err != nil || task == nil {
		t.Fatalf("load task: %v %v", task, err)
	}
	if err := s.a2aProcess(ctx, st, cfg, task); err != nil {
		t.Fatalf("a2aProcess: %v", err)
	}

	waitFor(t, "idle-released assistant conversation to be woken and receive the request", func() bool {
		calls := h.sentCalls()
		if len(calls) != 1 {
			return false
		}
		cur, err := decodeA2A(st.A2AGet(ctx, view.ID))
		return err == nil && cur != nil && cur.State == a2aWorking && cur.Events[0].Delivery == a2aDelivered
	})

	calls := h.sentCalls()
	if len(calls) != 1 || calls[0].Device != target.Machine || calls[0].Method != "session.a2a.send" {
		t.Fatalf("unexpected wake calls: %+v", calls)
	}
	var p struct {
		SessionID string `json:"session_id"`
		Text      string `json:"text"`
		Wake      bool   `json:"a2a_wake_on_send"`
	}
	if err := json.Unmarshal(calls[0].Params, &p); err != nil {
		t.Fatalf("decode send params: %v", err)
	}
	if p.SessionID != target.Session || !p.Wake || !strings.Contains(p.Text, "Please summarize the build status.") {
		t.Fatalf("wake call params = %+v", p)
	}

	// Once woken, the assistant reports back and the sender receives the result.
	h.mu.Lock()
	h.sessions[target.Machine][0].Status = proto.StatusDone
	h.sessions[caller.Ref.Machine][0].Status = proto.StatusDone
	h.mu.Unlock()
	repArgs, _ := json.Marshal(map[string]any{
		"task_id":    view.ID,
		"message_id": "wake-rep-1",
		"state":      a2aComplete,
		"text":       "Build is green.",
	})
	if rep := s.a2aTool(ctx, target, "a2a_report", repArgs); rep.IsError {
		t.Fatalf("a2a_report failed: %s", resultText(rep))
	}
	task = processMemA2A(t, s, st, cfg, view.ID)
	if task.State != a2aComplete || task.Events[len(task.Events)-1].Delivery != a2aDelivered {
		t.Fatalf("reply after wake was not delivered to sender: %+v", task)
	}
	calls = h.sentCalls()
	if len(calls) != 2 || calls[1].Device != caller.Ref.Machine || !strings.Contains(string(calls[1].Params), "Build is green.") {
		t.Fatalf("sender did not receive assistant reply: %+v", calls)
	}

	// An ordinary (non-main) idle-released assistant conversation wakes the same way.
	side := a2aRef{target.Machine, "side-assistant-0001"}
	h.mu.Lock()
	h.sessions[target.Machine] = append(h.sessions[target.Machine], proto.Session{
		SessionID: side.Session, Assistant: true, Status: proto.StatusOffline, Agent: "codex",
	})
	h.mu.Unlock()
	s.userSpoke(caller.Ref.Session)
	sideArgs, _ := json.Marshal(map[string]any{
		"machine_id": side.Machine,
		"session_id": side.Session,
		"message_id": "wake-side-1",
		"text":       "Check the side conversation.",
	})
	sideRes := s.a2aTool(ctx, caller.Ref, "a2a_send", sideArgs)
	if sideRes.IsError {
		t.Fatalf("a2a_send to non-main idle assistant failed: %s", resultText(sideRes))
	}
	var sideView a2aTaskView
	a2aMust(t, json.Unmarshal([]byte(resultText(sideRes)), &sideView))
	sideTask, err := decodeA2A(st.A2AGet(ctx, sideView.ID))
	a2aMust(t, err)
	a2aMust(t, s.a2aProcess(ctx, st, cfg, sideTask))
	waitFor(t, "non-main idle assistant conversation to be woken", func() bool {
		cur, err := decodeA2A(st.A2AGet(ctx, sideView.ID))
		return err == nil && cur != nil && cur.State == a2aWorking && cur.Events[0].Delivery == a2aDelivered
	})
}

func TestA2AWakeDoesNotInterruptActiveOwnerTurn(t *testing.T) {
	s, h, st, cfg, caller, target := a2aAssistantWakeFixture(t)
	ctx := t.Context()

	// Owner just sent a message in the assistant conversation: owner turn gate is armed even before
	// the node's session list reflects StatusWorking.
	s.userSpoke(target.Session)

	rawArgs := a2aSendArgs(target.Machine, target.Session, "owner-turn-req-1", "Wait until the owner's turn finishes.")
	res := s.a2aTool(ctx, caller.Ref, "a2a_send", rawArgs)
	if res.IsError {
		t.Fatalf("a2a_send failed: %s", resultText(res))
	}
	var view a2aTaskView
	a2aMust(t, json.Unmarshal([]byte(resultText(res)), &view))
	if !strings.Contains(view.WaitingReason, "owner's active turn") {
		t.Fatalf("waiting_reason = %q, want owner's active turn", view.WaitingReason)
	}

	// Processing while owner turn is armed (even while row still reads offline) must not wake or deliver.
	task := processMemA2A(t, s, st, cfg, view.ID)
	if len(h.sentCalls()) != 0 || task.State != a2aSubmitted || task.Events[0].Delivery != a2aQueued {
		t.Fatalf("A2A woke/delivered during armed owner turn: calls=%d task=%+v", len(h.sentCalls()), task)
	}

	// Node reports the owner's turn is actively working: still must not deliver.
	workingRow := proto.Session{SessionID: target.Session, Assistant: true, Status: proto.StatusWorking, Agent: "claude"}
	h.mu.Lock()
	h.sessions[target.Machine][0] = workingRow
	h.mu.Unlock()
	s.ownerRoundsSeen([]proto.Session{workingRow})
	task = processMemA2A(t, s, st, cfg, view.ID)
	if len(h.sentCalls()) != 0 || task.State != a2aSubmitted {
		t.Fatalf("A2A interjected into running owner turn: calls=%d task=%+v", len(h.sentCalls()), task)
	}

	// Owner turn ends: gate clears and A2A delivers cleanly.
	doneRow := proto.Session{SessionID: target.Session, Assistant: true, Status: proto.StatusDone, Agent: "claude"}
	h.mu.Lock()
	h.sessions[target.Machine][0] = doneRow
	h.mu.Unlock()
	s.ownerRoundsSeen([]proto.Session{doneRow})
	task = processMemA2A(t, s, st, cfg, view.ID)
	if len(h.sentCalls()) != 1 || task.State != a2aWorking || task.Events[0].Delivery != a2aDelivered {
		t.Fatalf("A2A did not deliver after owner turn finished: calls=%d task=%+v", len(h.sentCalls()), task)
	}
}

type blockingA2AHub struct {
	*a2aTestHub
	mu      sync.Mutex
	entered chan struct{}
	release chan struct{}
	blockOn int
}

func (h *blockingA2AHub) DeviceCall(ctx context.Context, call DeviceCall) (json.RawMessage, error) {
	if call.Method == "session.a2a.send" {
		h.mu.Lock()
		shouldBlock := h.blockOn > 0
		if shouldBlock {
			h.blockOn--
		}
		entered, release := h.entered, h.release
		h.mu.Unlock()
		if shouldBlock {
			close(entered)
			select {
			case <-release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	return h.a2aTestHub.DeviceCall(ctx, call)
}

func TestA2AWakeCoalescingMergesConcurrentAndBurstWakes(t *testing.T) {
	t.Run("in-flight wake coalesces a second task targeting the same offline assistant", func(t *testing.T) {
		s, baseHub, st, cfg, caller, target := a2aAssistantWakeFixture(t)
		bh := &blockingA2AHub{
			a2aTestHub: baseHub,
			entered:    make(chan struct{}),
			release:    make(chan struct{}),
			blockOn:    1,
		}
		s.hub = bh
		ctx := t.Context()

		// Task 1: new request from caller to idle-released target.
		t1, err := s.a2aStart(ctx, st, cfg, caller, target, "coalesce-1", "", "First wake request.", false, nil)
		a2aMust(t, err)
		// Task 2: a separate task where target is the source awaiting a returning result wake.
		// Both target the same offline assistant conversation concurrently.
		t2 := &a2aTask{
			A2ARow: db.A2ARow{
				ID:            "task-returning-status",
				Owner:         a2aSessionCaller(target).Owner,
				Request:       "ret-req-1",
				Context:       "ctx-ret-1",
				TargetMachine: caller.Ref.Machine,
				TargetSession: caller.Ref.Session,
				SourceMachine: target.Machine,
				SourceSession: target.Session,
				State:         a2aComplete,
			},
			a2aBody: a2aBody{
				Wake: true,
				Events: []a2aEvent{
					{Seq: 1, ID: "ret-req-1", Kind: "message", Text: "Earlier task.", State: a2aSubmitted, Delivery: a2aDelivered, At: time.Now().UTC()},
					{Seq: 2, ID: "ret-done-1", Kind: "status", Text: "Result ready.", State: a2aComplete, Delivery: a2aQueued, At: time.Now().UTC()},
				},
			},
		}
		t2.Body, _ = json.Marshal(t2.a2aBody)
		if _, err := st.A2ACreate(ctx, t2.A2ARow); err != nil {
			t.Fatal(err)
		}

		// Start Task 1's wake; its node call blocks in-flight.
		a2aMust(t, s.a2aProcess(ctx, st, cfg, t1))
		select {
		case <-bh.entered:
		case <-time.After(3 * time.Second):
			t.Fatal("first wake did not reach node")
		}

		// While Task 1's wake is in flight, Task 2 tries to wake the same assistant: must coalesce!
		got2 := processMemA2A(t, s, st, cfg, t2.ID)
		if got2.Events[1].Delivery != a2aQueued {
			t.Fatalf("second concurrent wake was not coalesced: %+v", got2.Events[1])
		}
		if got2.Events[1].DeliveryReason != a2aWakeCoalescedWaitingReason {
			t.Fatalf("coalesced reason = %q, want %q", got2.Events[1].DeliveryReason, a2aWakeCoalescedWaitingReason)
		}
		if len(baseHub.sentCalls()) != 0 { // blocked call hasn't appended yet
			t.Fatalf("unexpected extra wake call while first is in flight: %+v", baseHub.sentCalls())
		}

		// Release Task 1's wake and mark the assistant live & idle.
		close(bh.release)
		waitFor(t, "first wake completes", func() bool {
			cur, err := decodeA2A(st.A2AGet(ctx, t1.ID))
			return err == nil && cur != nil && cur.State == a2aWorking && len(baseHub.sentCalls()) == 1
		})

		baseHub.mu.Lock()
		baseHub.sessions[target.Machine][0].Status = proto.StatusDone
		baseHub.mu.Unlock()

		// Now Task 2 delivers directly to the live session without a second wake.
		got2 = processMemA2A(t, s, st, cfg, t2.ID)
		if got2.Events[1].Delivery != a2aDelivered || len(baseHub.sentCalls()) != 2 {
			t.Fatalf("coalesced task did not deliver once target came online: calls=%d ev=%+v", len(baseHub.sentCalls()), got2.Events[1])
		}
		var secondParams struct {
			Wake bool `json:"a2a_wake_on_send"`
		}
		a2aMust(t, json.Unmarshal(baseHub.sentCalls()[1].Params, &secondParams))
		if secondParams.Wake {
			t.Fatal("second delivery sent a2a_wake_on_send=true after target was already live")
		}
	})

	t.Run("burst window coalesces repeated offline wake attempts and FIFO queues second request", func(t *testing.T) {
		database, err := db.Open(t.Context(), newMigratedDatabase(t, db.ManagerSet), db.ManagerSet)
		a2aMust(t, err)
		t.Cleanup(database.Close)
		f := newFakeHub()
		h := &a2aTestHub{fakeHub: f}
		cfg := assistantwire.A2AConfig{Machines: []string{"mac", "box"}, PublicURL: "https://persona.example.com"}
		f.hello.Agents.A2A = cfg
		f.hello.Assistant.MachineID, f.hello.Assistant.Machines = "mac", []string{"mac"}
		callerRef := a2aRef{"box", "agent-0001"}
		caller := a2aSessionCaller(callerRef)
		target := a2aRef{"mac", "main-0001"}
		f.sessions[callerRef.Machine] = []proto.Session{
			{SessionID: callerRef.Session, Status: proto.StatusWorking, Agent: "codex"},
		}
		f.sessions[target.Machine] = []proto.Session{
			{SessionID: target.Session, Assistant: true, Status: proto.StatusOffline, Agent: "claude"},
		}
		s := New(Options{Hub: h, Store: func() Store { return database }, Logf: testLogf(t)})
		setSettings(t, s, func(v *Settings) {
			v.MachineID = target.Machine
			v.Main = target.Session
		})
		st := database
		now, mu := a2aVirtualClock(s, time.Now().UTC())
		ctx := t.Context()

		// Task 1 wakes the idle-released assistant.
		t1, err := s.a2aStart(ctx, st, cfg, caller, target, "burst-1", "", "First burst request.", false, nil)
		a2aMust(t, err)
		a2aMust(t, s.a2aProcess(ctx, st, cfg, t1))
		waitFor(t, "first burst wake delivered", func() bool {
			cur, err := decodeA2A(st.A2AGet(ctx, t1.ID))
			return err == nil && cur != nil && cur.State == a2aWorking && len(h.sentCalls()) == 1
		})

		// A second caller sends while Task 1 is active: queued in FIFO with coalesced wake note.
		caller2 := a2aRef{"box", "agent-0002"}
		h.mu.Lock()
		h.sessions["box"] = append(h.sessions["box"], proto.Session{SessionID: caller2.Session, Status: proto.StatusWorking, Agent: "codex"})
		h.mu.Unlock()
		t2, err := s.a2aStart(ctx, st, cfg, a2aSessionCaller(caller2), target, "burst-2", "", "Second burst request.", false, nil)
		a2aMust(t, err)
		if t2.State != a2aQueued {
			t.Fatalf("second task state = %s, want queued", t2.State)
		}
		if !strings.Contains(t2.view().WaitingReason, "FIFO") || !strings.Contains(t2.view().WaitingReason, "wake") {
			t.Fatalf("FIFO waiting_reason = %q, want FIFO + coalesced wake info", t2.view().WaitingReason)
		}

		// Task 1 completes 5s later while the cached session status still reads offline:
		// Postgres promotes Task 2 to submitted, and the coalesce window suppresses a duplicate cold-start wake.
		mu.Lock()
		*now = now.Add(5 * time.Second)
		mu.Unlock()
		if _, err := s.a2aMutate(ctx, st, cfg, a2aSessionCaller(target), t1.ID, func(tk *a2aTask) (bool, error) {
			return a2aReport(tk, target, "burst-1-done", a2aComplete, "Done.")
		}); err != nil {
			t.Fatal(err)
		}
		got2 := a2aProcessOne(t, s, st, cfg, t2.ID)
		if got2.State != a2aSubmitted || len(h.sentCalls()) != 1 || got2.Events[0].Delivery != a2aQueued || got2.Events[0].DeliveryReason != a2aWakeCoalescedWaitingReason {
			t.Fatalf("second wake was not coalesced within burst window: state=%s calls=%d ev=%+v", got2.State, len(h.sentCalls()), got2.Events[0])
		}

		// Once the coalesce window expires (still offline), a new wake is allowed.
		mu.Lock()
		*now = now.Add(a2aWakeCoalesceWindow)
		mu.Unlock()
		a2aMust(t, s.a2aProcess(ctx, st, cfg, got2))
		waitFor(t, "second task wakes after coalesce window", func() bool {
			cur, err := decodeA2A(st.A2AGet(ctx, t2.ID))
			return err == nil && cur != nil && cur.State == a2aWorking && len(h.sentCalls()) == 2
		})
	})
}

func TestA2AWakeFrequencyCapRefusesWithTruthfulReason(t *testing.T) {
	s, h, st, cfg, caller, target := a2aAssistantWakeFixture(t)
	now, mu := a2aVirtualClock(s, time.Date(2026, 12, 2, 11, 0, 0, 0, time.UTC))
	ctx := t.Context()

	// Consume the full per-target wake cap (advancing past the coalesce window each time,
	// while keeping userSpoke reset so we test the wake rate cap rather than the hop limit).
	for i := range a2aWakeTargetMax {
		s.userSpoke(caller.Ref.Session)
		reqID := fmt.Sprintf("rate-req-%d", i+1)
		task, err := s.a2aStart(ctx, st, cfg, caller, target, reqID, "", fmt.Sprintf("Wake %d", i+1), false, nil)
		if err != nil {
			t.Fatalf("wake %d a2aStart: %v", i+1, err)
		}
		if err := s.a2aProcess(ctx, st, cfg, task); err != nil {
			t.Fatalf("wake %d a2aProcess: %v", i+1, err)
		}
		waitFor(t, fmt.Sprintf("wake %d delivered", i+1), func() bool {
			cur, err := decodeA2A(st.A2AGet(ctx, task.ID))
			return err == nil && cur != nil && cur.State == a2aWorking
		})
		if _, err := s.a2aMutate(ctx, st, cfg, a2aSessionCaller(target), task.ID, func(tk *a2aTask) (bool, error) {
			return a2aReport(tk, target, fmt.Sprintf("rate-done-%d", i+1), a2aComplete, "ok")
		}); err != nil {
			t.Fatalf("complete wake %d: %v", i+1, err)
		}
		mu.Lock()
		*now = now.Add(a2aWakeCoalesceWindow + time.Second)
		mu.Unlock()
	}

	// Next a2a_send while target is offline must be refused with a truthful wake-rate reason.
	s.userSpoke(caller.Ref.Session)
	overArgs, _ := json.Marshal(map[string]any{
		"machine_id": target.Machine,
		"session_id": target.Session,
		"message_id": "rate-over",
		"text":       "This should hit the wake rate cap.",
	})
	res := s.a2aTool(ctx, caller.Ref, "a2a_send", overArgs)
	if !res.IsError || !strings.Contains(resultText(res), "wake rate limit") {
		t.Fatalf("over-cap a2a_send = %q (err=%v), want wake rate limit refusal", resultText(res), res.IsError)
	}

	// If the assistant conversation comes live, a2a_send succeeds without needing a wake.
	h.mu.Lock()
	h.sessions[target.Machine][0].Status = proto.StatusIdle
	h.mu.Unlock()
	liveTask, err := s.a2aStart(ctx, st, cfg, caller, target, "rate-live-ok", "", "Live send needs no wake.", false, nil)
	if err != nil {
		t.Fatalf("live send was blocked by wake rate cap: %v", err)
	}
	// If it goes offline again before delivery, a2aDeliver suppresses the wake and surfaces the rate-limit reason.
	h.mu.Lock()
	h.sessions[target.Machine][0].Status = proto.StatusOffline
	h.mu.Unlock()
	beforeCalls := len(h.sentCalls())
	liveTask = processMemA2A(t, s, st, cfg, liveTask.ID)
	if len(h.sentCalls()) != beforeCalls || liveTask.Events[0].Delivery != a2aQueued || !strings.Contains(liveTask.view().WaitingReason, "wake rate limit") {
		t.Fatalf("delivery did not suppress wake or report rate limit: calls=%d->%d view=%+v", beforeCalls, len(h.sentCalls()), liveTask.view())
	}

	// After the rate window passes, waking works again.
	mu.Lock()
	*now = now.Add(a2aWakeRateWindow + time.Second)
	mu.Unlock()
	a2aMust(t, s.a2aProcess(ctx, st, cfg, liveTask))
	waitFor(t, "wake succeeds after rate window resets", func() bool {
		cur, err := decodeA2A(st.A2AGet(ctx, liveTask.ID))
		return err == nil && cur != nil && cur.State == a2aWorking
	})

	// Per-sender wake cap across distinct idle-released assistant targets.
	t.Run("per-sender wake cap across multiple idle-released targets", func(t *testing.T) {
		s, h, st, cfg, caller, _ := a2aAssistantWakeFixture(t)
		now, mu := a2aVirtualClock(s, time.Date(2026, 12, 2, 11, 30, 0, 0, time.UTC))
		ctx := t.Context()

		oldSenderMax := a2aWakeSenderMax
		a2aWakeSenderMax = 2
		t.Cleanup(func() { a2aWakeSenderMax = oldSenderMax })

		h.mu.Lock()
		h.sessions["mac"] = []proto.Session{
			{SessionID: "asst-1", Assistant: true, Status: proto.StatusOffline, Agent: "claude"},
			{SessionID: "asst-2", Assistant: true, Status: proto.StatusOffline, Agent: "claude"},
			{SessionID: "asst-3", Assistant: true, Status: proto.StatusOffline, Agent: "claude"},
		}
		h.mu.Unlock()

		for i, sid := range []string{"asst-1", "asst-2"} {
			s.userSpoke(caller.Ref.Session)
			to := a2aRef{"mac", sid}
			tk, err := s.a2aStart(ctx, st, cfg, caller, to, fmt.Sprintf("sender-cap-%d", i+1), "", "Wake.", false, nil)
			if err != nil {
				t.Fatalf("wake %s: %v", sid, err)
			}
			a2aMust(t, s.a2aProcess(ctx, st, cfg, tk))
			waitFor(t, "wake "+sid, func() bool {
				cur, err := decodeA2A(st.A2AGet(ctx, tk.ID))
				return err == nil && cur != nil && cur.State == a2aWorking
			})
			mu.Lock()
			*now = now.Add(a2aWakeCoalesceWindow + time.Second)
			mu.Unlock()
		}

		s.userSpoke(caller.Ref.Session)
		if _, err := s.a2aStart(ctx, st, cfg, caller, a2aRef{"mac", "asst-3"}, "sender-cap-over", "", "Third target.", false, nil); !errors.Is(err, errA2AUnavailable) || !strings.Contains(err.Error(), "this sender already reached the wake rate limit") {
			t.Fatalf("per-sender wake cap err = %v, want sender wake rate limit refusal", err)
		}
	})
}

func TestA2APingPongHopAndRoundTripLimitsPreventWakeLoops(t *testing.T) {
	t.Run("peer a2a_send ping-pong is cut at relayMaxHops and reset by userSpoke", func(t *testing.T) {
		s, h, st, cfg, caller, _ := a2aAssistantWakeFixture(t)
		now, mu := a2aVirtualClock(s, time.Date(2026, 12, 2, 12, 0, 0, 0, time.UTC))
		ctx := t.Context()

		// Use a non-main assistant conversation so both sides obey relayMaxHops.
		side := a2aRef{"mac", "side-0001"}
		h.mu.Lock()
		h.sessions["mac"] = append(h.sessions["mac"], proto.Session{
			SessionID: side.Session, Assistant: true, Status: proto.StatusOffline, Agent: "claude",
		})
		h.sessions["box"][0].Status = proto.StatusIdle
		h.mu.Unlock()

		// 3 full exchanges (caller -> side -> caller -> side -> caller -> side = 6 messages, hops 1,1,2,2,3,3).
		for i := range 2 * relayMaxHops {
			from, to := caller.Ref, side
			if i%2 == 1 {
				from, to = side, caller.Ref
			}
			task, err := s.a2aStart(ctx, st, cfg, a2aSessionCaller(from), to, fmt.Sprintf("pp-%d", i), "", fmt.Sprintf("Ping %d", i), false, nil)
			if err != nil {
				t.Fatalf("step %d (%s -> %s) unexpectedly refused: %v", i+1, from.Session, to.Session, err)
			}
			if err := s.a2aProcess(ctx, st, cfg, task); err != nil {
				t.Fatalf("step %d process: %v", i+1, err)
			}
			waitFor(t, fmt.Sprintf("step %d delivered", i+1), func() bool {
				cur, err := decodeA2A(st.A2AGet(ctx, task.ID))
				return err == nil && cur != nil && cur.State == a2aWorking
			})
			if _, err := s.a2aMutate(ctx, st, cfg, a2aSessionCaller(to), task.ID, func(tk *a2aTask) (bool, error) {
				return a2aReport(tk, to, fmt.Sprintf("pp-done-%d", i), a2aComplete, "done")
			}); err != nil {
				t.Fatalf("step %d report: %v", i+1, err)
			}
			mu.Lock()
			*now = now.Add(a2aWakeCoalesceWindow + time.Second)
			mu.Unlock()
		}

		// The 7th message would be hop 4 (> relayMaxHops = 3): refused!
		rawArgs := a2aSendArgs(side.Machine, side.Session, "pp-cut", "One hop too many.")
		res := s.a2aTool(ctx, caller.Ref, "a2a_send", rawArgs)
		if !res.IsError || !strings.Contains(resultText(res), fmt.Sprintf("hop %d", relayMaxHops+1)) {
			t.Fatalf("hop 4 was not cut: %q (err=%v)", resultText(res), res.IsError)
		}

		// Once the owner speaks in caller, the hop counter resets and the send succeeds.
		s.userSpoke(caller.Ref.Session)
		if res := s.a2aTool(ctx, caller.Ref, "a2a_send", rawArgs); res.IsError {
			t.Fatalf("send after userSpoke was still refused: %s", resultText(res))
		}
	})

	t.Run("a2a_send plus wake-on-report loop is cut at relayMaxHops", func(t *testing.T) {
		s, h, st, cfg, caller, target := a2aAssistantWakeFixture(t)
		now, mu := a2aVirtualClock(s, time.Date(2026, 12, 2, 13, 0, 0, 0, time.UTC))
		ctx := t.Context()

		h.mu.Lock()
		h.sessions[caller.Ref.Machine][0].Status = proto.StatusIdle
		h.mu.Unlock()

		for i := range relayMaxHops {
			task, err := s.a2aStart(ctx, st, cfg, caller, target, fmt.Sprintf("loop-%d", i), "", fmt.Sprintf("Loop %d", i), true, nil)
			if err != nil {
				t.Fatalf("round %d start: %v", i+1, err)
			}
			a2aMust(t, s.a2aProcess(ctx, st, cfg, task))
			waitFor(t, fmt.Sprintf("round %d request delivered", i+1), func() bool {
				cur, err := decodeA2A(st.A2AGet(ctx, task.ID))
				return err == nil && cur != nil && cur.State == a2aWorking
			})
			if _, err := s.a2aMutate(ctx, st, cfg, a2aSessionCaller(target), task.ID, func(tk *a2aTask) (bool, error) {
				return a2aReport(tk, target, fmt.Sprintf("loop-done-%d", i), a2aComplete, "Reply wakes caller.")
			}); err != nil {
				t.Fatal(err)
			}
			// Deliver the returning wake reply back to caller (records hop on caller).
			got := processMemA2A(t, s, st, cfg, task.ID)
			if got.Events[len(got.Events)-1].Delivery != a2aDelivered {
				t.Fatalf("round %d reply not delivered: %+v", i+1, got.Events[len(got.Events)-1])
			}
			mu.Lock()
			*now = now.Add(a2aWakeCoalesceWindow + time.Second)
			mu.Unlock()
		}

		// Round 4 from the woken caller without user intervention hits hop 4 and is cut!
		if _, err := s.a2aStart(ctx, st, cfg, caller, target, "loop-cut", "", "Should stop.", true, nil); err == nil || !strings.Contains(err.Error(), fmt.Sprintf("hop %d", relayMaxHops+1)) {
			t.Fatalf("wake-on-report loop was not cut at hop 4: %v", err)
		}

		// A fresh local turn after the last report opens a new chain and allows the fourth send.
		s.relays.mu.Lock()
		hp := s.relays.st.Hops[caller.Ref.Session]
		s.relays.mu.Unlock()
		human := proto.Item{ID: "owner-after-report", Role: "user", Kind: proto.KindText, Text: "ok", TS: time.Now()}
		h.setItems(proto.Item{ID: "report", Role: "user", Kind: proto.KindText, ClientMsgID: hp.LastDeliveryID, Text: "done", TS: hp.At}, human)
		if hop, _, err := s.a2aCheckHop(ctx, caller.Ref, target); err != nil || hop != 1 {
			t.Fatalf("local turn after three report rounds: hop=%d err=%v", hop, err)
		}
	})

	t.Run("main conversation ping-pong is cut by relayRoundsMax", func(t *testing.T) {
		s, h, st, cfg, caller, mainTarget := a2aAssistantWakeFixture(t)
		now, mu := a2aVirtualClock(s, time.Date(2026, 12, 2, 14, 0, 0, 0, time.UTC))
		ctx := t.Context()

		// Keep both live so we test round-trip cutoff independently of cold-start wake caps.
		h.mu.Lock()
		h.sessions[mainTarget.Machine][0].Status = proto.StatusIdle
		h.sessions[caller.Ref.Machine][0].Status = proto.StatusIdle
		h.mu.Unlock()

		var cutErr error
		sent := 0
		for i := range 30 {
			from, to := mainTarget, caller.Ref
			if i%2 == 1 {
				from, to = caller.Ref, mainTarget
				// Keep caller reset to hop 0 only via main-side round trip check:
				// simulate main repeatedly re-initiating while caller replies back.
				s.relays.mu.Lock()
				delete(s.relays.st.Hops, caller.Ref.Session)
				s.relays.mu.Unlock()
			}
			task, err := s.a2aStart(ctx, st, cfg, a2aSessionCaller(from), to, fmt.Sprintf("rt-%d", i), "", fmt.Sprintf("Round %d", i), false, nil)
			if err != nil {
				cutErr = err
				break
			}
			sent++
			task = processMemA2A(t, s, st, cfg, task.ID)
			if _, err := s.a2aMutate(ctx, st, cfg, a2aSessionCaller(to), task.ID, func(tk *a2aTask) (bool, error) {
				return a2aReport(tk, to, fmt.Sprintf("rt-done-%d", i), a2aComplete, "done")
			}); err != nil {
				t.Fatal(err)
			}
			mu.Lock()
			*now = now.Add(time.Second)
			mu.Unlock()
		}
		if cutErr == nil || !strings.Contains(cutErr.Error(), "back and forth") {
			t.Fatalf("main ping-pong was not cut by round trips: sent=%d err=%v", sent, cutErr)
		}
	})

	t.Run("a2a_send shares hop chain with conversation_send", func(t *testing.T) {
		s, h, st, cfg, caller, _ := a2aAssistantWakeFixture(t)
		ctx := t.Context()

		sideB := a2aRef{"mac", "side-b"}
		sideC := a2aRef{"mac", "side-c"}
		sideD := a2aRef{"mac", "side-d"}
		h.mu.Lock()
		h.sessions["mac"] = append(h.sessions["mac"],
			proto.Session{SessionID: sideB.Session, Assistant: true, Status: proto.StatusOffline, Agent: "claude"},
			proto.Session{SessionID: sideC.Session, Assistant: true, Status: proto.StatusIdle, Agent: "claude"},
			proto.Session{SessionID: sideD.Session, Assistant: true, Status: proto.StatusIdle, Agent: "claude"},
		)
		h.sessions[caller.Ref.Machine][0].Status = proto.StatusIdle
		h.mu.Unlock()

		// Hop 1: caller -> sideB via a2a_send (wakes idle-released sideB).
		t1, err := s.a2aStart(ctx, st, cfg, caller, sideB, "chain-1", "", "Hop 1.", false, nil)
		a2aMust(t, err)
		a2aMust(t, s.a2aProcess(ctx, st, cfg, t1))
		waitFor(t, "hop 1 delivered", func() bool {
			cur, err := decodeA2A(st.A2AGet(ctx, t1.ID))
			return err == nil && cur != nil && cur.State == a2aWorking
		})

		// Hop 2 & 3: sideB -> sideC -> sideD via conversation_send (relayAllowed + relayDelivered).
		hop2, ans2, err := s.relayAllowed(sideB.Session, sideC.Session, time.Now())
		if err != nil || hop2 != 2 || ans2 {
			t.Fatalf("hop 2 = (%d, %v, %v), want (2, false, nil)", hop2, ans2, err)
		}
		s.relayDelivered(ctx, sideC.Session, relayMsg{From: sideB.Session, Tool: "conversation_send", Hop: hop2, At: time.Now().UTC()})
		hop3, ans3, err := s.relayAllowed(sideC.Session, sideD.Session, time.Now())
		if err != nil || hop3 != 3 || ans3 {
			t.Fatalf("hop 3 = (%d, %v, %v), want (3, false, nil)", hop3, ans3, err)
		}
		s.relayDelivered(ctx, sideD.Session, relayMsg{From: sideC.Session, Tool: "conversation_send", Hop: hop3, At: time.Now().UTC()})

		// Hop 4: sideD -> caller via a2a_send must be cut!
		if _, err := s.a2aStart(ctx, st, cfg, a2aSessionCaller(sideD), caller.Ref, "chain-4", "", "Hop 4.", false, nil); !errors.Is(err, errA2AUnavailable) || !strings.Contains(err.Error(), "hop 4") {
			t.Fatalf("shared hop 4 err = %v, want hop 4 refusal", err)
		}
	})
}

func TestA2AColdHopCheckVerifiesLocalTerminalTurns(t *testing.T) {
	const deliveryID = proto.A2ADeliveryPrefix + "cold-1-2"
	longText := "Please continue with the next step and send the result back when it is ready."
	s, h, _, _, caller, target := a2aAssistantWakeFixture(t)
	ctx := t.Context()
	now := time.Now().UTC()
	s.userSpoke(caller.Ref.Session)
	seed := func() {
		s.relays.mu.Lock()
		s.relays.st.Hops[caller.Ref.Session] = relayHop{Hop: relayMaxHops, At: now, LastDeliveryID: deliveryID}
		s.relays.mu.Unlock()
	}
	seed()
	human := proto.Item{ID: "human-1", Role: "user", Kind: proto.KindText, Text: "ok", TS: now.Add(time.Second)}
	h.setItems(proto.Item{ID: "a2a", Role: "user", Kind: proto.KindText, ClientMsgID: deliveryID, Text: "report", TS: now}, human)
	if hop, _, err := s.a2aCheckHop(ctx, caller.Ref, target); err != nil || hop != 1 {
		t.Fatalf("verified short turn: hop=%d err=%v", hop, err)
	}
	seed()
	if _, _, err := s.a2aCheckHop(ctx, caller.Ref, target); err == nil || !strings.Contains(err.Error(), "hop 4") {
		t.Fatalf("same item replayed a reset: %v", err)
	}

	human.ID, human.Text = "human-2", longText
	matchSender := false
	h.answerNode(proto.MethodSessionsSenders, func(string, json.RawMessage) (any, error) {
		result := proto.SendersResult{Stats: proto.SendersStats{Complete: true}}
		if matchSender {
			result.Senders = []proto.SenderMatch{{Key: human.ID}}
		}
		return result, nil
	})
	h.setItems(proto.Item{ID: "a2a", Role: "user", Kind: proto.KindText, ClientMsgID: deliveryID, Text: "report", TS: now}, human)
	seed()
	if hop, _, err := s.a2aCheckHop(ctx, caller.Ref, target); err != nil || hop != 1 {
		t.Fatalf("verified long turn: hop=%d err=%v", hop, err)
	}
	matchSender = true
	human.ID = "human-3"
	seed()
	if _, _, err := s.a2aCheckHop(ctx, caller.Ref, target); err == nil || !strings.Contains(err.Error(), "hop 4") {
		t.Fatalf("an injected long turn cleared the hop: %v", err)
	}
}

func TestA2ATruthfulReasonsWhenUnableToWake(t *testing.T) {
	t.Run("deleted session returns truthful error wrapping errA2AUnavailable", func(t *testing.T) {
		s, _, st, cfg, caller, target := a2aFixture(t)
		ctx := t.Context()
		tombstone, err := json.Marshal(deletedConversation{Machine: target.Machine, ID: target.Session, At: time.Now()})
		a2aMust(t, err)
		a2aMust(t, st.PutConversationDeletion(ctx, target.Machine, target.Session, tombstone))

		_, err = s.a2aStart(ctx, st, cfg, caller, target, "del-1", "", "Hello?", false, nil)
		if !errors.Is(err, errA2AUnavailable) || !strings.Contains(err.Error(), "deleted") {
			t.Fatalf("deleted target err = %v, want errA2AUnavailable mentioning deleted", err)
		}
	})

	t.Run("archived session returns truthful error wrapping errA2AUnavailable", func(t *testing.T) {
		s, h, st, cfg, caller, target := a2aAssistantWakeFixture(t)
		ctx := t.Context()
		h.mu.Lock()
		h.sessions[target.Machine][0].Archived = true
		h.mu.Unlock()

		_, err := s.a2aStart(ctx, st, cfg, caller, target, "arch-1", "", "Hello?", false, nil)
		if !errors.Is(err, errA2AUnavailable) || !strings.Contains(err.Error(), "archived") {
			t.Fatalf("archived target err = %v, want errA2AUnavailable mentioning archived", err)
		}
	})

	t.Run("offline computer without cached session returns truthful error", func(t *testing.T) {
		s, h, st, cfg, caller, target := a2aAssistantWakeFixture(t)
		ctx := t.Context()
		h.mu.Lock()
		h.down = map[string]bool{target.Machine: true}
		h.sessions[target.Machine] = nil
		h.mu.Unlock()

		_, err := s.a2aStart(ctx, st, cfg, caller, target, "off-miss-1", "", "Hello?", false, nil)
		if !errors.Is(err, errA2AUnavailable) || !strings.Contains(err.Error(), "computer is offline") {
			t.Fatalf("offline computer err = %v, want errA2AUnavailable mentioning computer is offline", err)
		}

		// Also when sessions.list returns ErrOffline directly (even if devices.list hasn't caught up yet).
		h.mu.Lock()
		h.down = nil
		h.sessionsFail = map[string]int{target.Machine: 1}
		h.mu.Unlock()
		_, err = s.a2aStart(ctx, st, cfg, caller, target, "off-rpc-1", "", "Hello?", false, nil)
		if !errors.Is(err, errA2AUnavailable) || !strings.Contains(err.Error(), "computer is offline") {
			t.Fatalf("sessions.list offline err = %v, want errA2AUnavailable mentioning computer is offline", err)
		}
	})

	t.Run("offline computer with cached session returns truthful waiting_reason and JSON-RPC metadata", func(t *testing.T) {
		s, h, st, cfg, caller, target := a2aAssistantWakeFixture(t)
		ctx := t.Context()
		h.mu.Lock()
		h.down = map[string]bool{target.Machine: true}
		h.mu.Unlock()

		rawArgs := a2aSendArgs(target.Machine, target.Session, "off-cached-1", "Check when back.")
		res := s.a2aTool(ctx, caller.Ref, "a2a_send", rawArgs)
		if res.IsError {
			t.Fatalf("a2a_send failed: %s", resultText(res))
		}
		var view a2aTaskView
		a2aMust(t, json.Unmarshal([]byte(resultText(res)), &view))
		if !view.Disconnected || !strings.Contains(view.WaitingReason, "receiving computer is offline") {
			t.Fatalf("offline computer view = %+v, want Disconnected=true and truthful waiting_reason", view)
		}

		// JSON-RPC also surfaces personaWaitingReason immediately.
		path := "/api/v1/a2a/" + target.Machine + "/" + target.Session + "/rpc"
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"SendMessage","params":{"configuration":{"returnImmediately":true},"message":{"messageId":"rpc-off-1","role":"ROLE_USER","parts":[{"text":"Ping offline."}]}}}`))
		req.Header.Set("A2A-Version", "1.0")
		req.Header.Set(extwire.HeaderDevice, "ext-client")
		req.Header.Set(extwire.HeaderRole, "scoped")
		req.Header.Set(extwire.HeaderScopes, assistantwire.ScopeA2A)
		w := httptest.NewRecorder()
		s.ServeSocket(w, req)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), "receiving computer is offline") {
			t.Fatalf("JSON-RPC offline response (%d): %s", w.Code, w.Body.String())
		}

		// Once the computer reconnects, the offline reason clears and the idle-released assistant wakes.
		h.mu.Lock()
		h.down = nil
		h.mu.Unlock()
		task, err := decodeA2A(st.A2AGet(ctx, view.ID))
		a2aMust(t, err)
		a2aMust(t, s.a2aProcess(ctx, st, cfg, task))
		waitFor(t, "reconnected computer wakes idle-released assistant", func() bool {
			cur, err := decodeA2A(st.A2AGet(ctx, view.ID))
			return err == nil && cur != nil && cur.State == a2aWorking && !cur.Disconnected
		})
	})

	t.Run("user-stopped assistant and non-assistant offline peer report truthful reasons and do not wake", func(t *testing.T) {
		s, h, st, cfg, caller, target := a2aAssistantWakeFixture(t)
		ctx := t.Context()

		// 1. Assistant stopped by user (StopUser in capabilities).
		h.mu.Lock()
		h.sessions[target.Machine][0].Capabilities = &proto.SessionCapabilities{Send: true, StopCause: proto.StopUser}
		h.mu.Unlock()
		stoppedTask, err := s.a2aStart(ctx, st, cfg, caller, target, "stopped-asst-1", "", "Do not wake.", false, nil)
		a2aMust(t, err)
		if !strings.Contains(stoppedTask.view().WaitingReason, "stopped and cannot be woken automatically") {
			t.Fatalf("user-stopped assistant waiting_reason = %q", stoppedTask.view().WaitingReason)
		}
		stoppedTask = processMemA2A(t, s, st, cfg, stoppedTask.ID)
		if len(h.sentCalls()) != 0 || stoppedTask.Events[0].Delivery != a2aQueued {
			t.Fatalf("user-stopped assistant was woken: calls=%d task=%+v", len(h.sentCalls()), stoppedTask)
		}

		// 2. Headless assistant whose node returns CodeAgentStopped on wake.
		headlessStopped := a2aRef{target.Machine, "headless-stopped-1"}
		h.mu.Lock()
		h.sessions[target.Machine] = append(h.sessions[target.Machine], proto.Session{
			SessionID: headlessStopped.Session, Assistant: true, Status: proto.StatusOffline, Agent: "claude",
		})
		h.sendErr = &rpc.Error{Code: proto.CodeAgentStopped, Message: "stopped"}
		h.mu.Unlock()
		hsTask, err := s.a2aStart(ctx, st, cfg, caller, headlessStopped, "headless-stop-1", "", "Try wake.", false, nil)
		a2aMust(t, err)
		a2aMust(t, s.a2aProcess(ctx, st, cfg, hsTask))
		waitFor(t, "node CodeAgentStopped records truthful waiting reason", func() bool {
			cur, err := decodeA2A(st.A2AGet(ctx, hsTask.ID))
			return err == nil && cur != nil && cur.Events[0].Delivery == a2aQueued &&
				strings.Contains(cur.Events[0].DeliveryReason, "stopped and cannot be woken automatically")
		})
		h.mu.Lock()
		h.sendErr = nil
		h.mu.Unlock()

		// 3. Non-assistant offline peer session: not woken on kind=message, truthful reason shown.
		peer := a2aRef{"box", "peer-offline-1"}
		h.mu.Lock()
		h.sessions["box"] = append(h.sessions["box"], proto.Session{
			SessionID: peer.Session, Assistant: false, Status: proto.StatusOffline, Agent: "codex",
			SourceKind: proto.SourceRuntime, Capabilities: &proto.SessionCapabilities{Send: true, Read: true},
		})
		h.mu.Unlock()
		beforeCalls := len(h.sentCalls())
		peerTask, err := s.a2aStart(ctx, st, cfg, caller, peer, "peer-off-1", "", "Do not wake non-assistant.", false, nil)
		a2aMust(t, err)
		if !strings.Contains(peerTask.view().WaitingReason, "only wake idle-released assistant conversations") {
			t.Fatalf("non-assistant offline waiting_reason = %q", peerTask.view().WaitingReason)
		}
		peerTask = processMemA2A(t, s, st, cfg, peerTask.ID)
		if len(h.sentCalls()) != beforeCalls || peerTask.Events[0].Delivery != a2aQueued {
			t.Fatalf("non-assistant offline peer was woken: calls=%d->%d task=%+v", beforeCalls, len(h.sentCalls()), peerTask)
		}
	})

	t.Run("reply via task_id wakes idle-released assistant and reports offline or rate-capped state truthfully", func(t *testing.T) {
		s, h, st, cfg, caller, target := a2aAssistantWakeFixture(t)
		now, mu := a2aVirtualClock(s, time.Date(2026, 12, 2, 13, 0, 0, 0, time.UTC))
		ctx := t.Context()

		// Start live, deliver, then target asks a question and gets idle-released.
		h.mu.Lock()
		h.sessions[target.Machine][0].Status = proto.StatusIdle
		h.mu.Unlock()
		tk, err := s.a2aStart(ctx, st, cfg, caller, target, "cont-1", "", "Check config.", false, nil)
		a2aMust(t, err)
		tk = processMemA2A(t, s, st, cfg, tk.ID)
		if tk.State != a2aWorking {
			t.Fatalf("initial state = %s, want working", tk.State)
		}
		if _, err := s.a2aMutate(ctx, st, cfg, a2aSessionCaller(target), tk.ID, func(cur *a2aTask) (bool, error) {
			return a2aReport(cur, target, "cont-ask-1", a2aInput, "Which environment?")
		}); err != nil {
			t.Fatal(err)
		}

		// Target is now idle-released and its computer is offline: replying surfaces offline reason.
		h.mu.Lock()
		h.sessions[target.Machine][0].Status = proto.StatusOffline
		h.down = map[string]bool{target.Machine: true}
		h.mu.Unlock()
		ansArgs, _ := json.Marshal(map[string]any{
			"task_id":    tk.ID,
			"message_id": "cont-ans-1",
			"text":       "Production.",
		})
		res := s.a2aTool(ctx, caller.Ref, "a2a_send", ansArgs)
		if res.IsError {
			t.Fatalf("continue a2a_send failed: %s", resultText(res))
		}
		var view a2aTaskView
		a2aMust(t, json.Unmarshal([]byte(resultText(res)), &view))
		if !view.Disconnected || !strings.Contains(view.WaitingReason, "receiving computer is offline") {
			t.Fatalf("continue offline view = %+v, want Disconnected=true and offline waiting_reason", view)
		}

		// Reconnect computer: idle-released assistant wakes to receive the answer.
		h.mu.Lock()
		h.down = nil
		h.mu.Unlock()
		cur, err := decodeA2A(st.A2AGet(ctx, tk.ID))
		a2aMust(t, err)
		a2aMust(t, s.a2aProcess(ctx, st, cfg, cur))
		waitFor(t, "idle-released assistant woken for task_id answer", func() bool {
			got, err := decodeA2A(st.A2AGet(ctx, tk.ID))
			return err == nil && got != nil && got.State == a2aWorking && len(h.sentCalls()) == 2
		})
		mu.Lock()
		*now = now.Add(a2aWakeCoalesceWindow + time.Second)
		mu.Unlock()
	})
}

func TestA2AFailedWakeCooldownPreservesTruthfulReason(t *testing.T) {
	t.Run("node no-delivery wake failure preserves waiting reason across immediate re-process and retries after cooldown", func(t *testing.T) {
		s, h, st, cfg, caller, target := a2aAssistantWakeFixture(t)
		now, mu := a2aVirtualClock(s, time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC))
		ctx := t.Context()

		h.mu.Lock()
		h.sendErr = &rpc.Error{Code: proto.CodeAgentStopped, Message: "stopped"}
		h.mu.Unlock()

		tk, err := s.a2aStart(ctx, st, cfg, caller, target, "fail-cool-1", "", "Try wake.", false, nil)
		a2aMust(t, err)
		a2aMust(t, s.a2aProcess(ctx, st, cfg, tk))
		waitFor(t, "failed wake records stopped waiting reason and clears in-flight", func() bool {
			cur, err := decodeA2A(st.A2AGet(ctx, tk.ID))
			return err == nil && cur != nil && cur.Events[0].Delivery == a2aQueued && !s.a2aWakes.isInFlight(target)
		})

		cur, err := decodeA2A(st.A2AGet(ctx, tk.ID))
		if err != nil || cur == nil {
			t.Fatalf("load task: %v", err)
		}
		if cur.Events[0].DeliveryReason != a2aAssistantStoppedWaitingReason {
			t.Fatalf("initial failure reason = %q, want %q", cur.Events[0].DeliveryReason, a2aAssistantStoppedWaitingReason)
		}
		if s.a2aWakes.isCoalesced(target, s.a2aWakes.clock()) {
			t.Fatal("failed wake left target marked as coalesced/in-progress")
		}

		// Simulate a2aLoop waking immediately on s.a2aSignal() inside the cooldown window:
		// must NOT hot-loop a second RPC and must NOT overwrite DeliveryReason with "already in progress".
		a2aMust(t, s.a2aProcess(ctx, st, cfg, cur))
		if calls := len(h.sentCalls()); calls != 1 {
			t.Fatalf("sent calls during failure cooldown = %d, want 1", calls)
		}
		afterReprocess, err := decodeA2A(st.A2AGet(ctx, tk.ID))
		if err != nil || afterReprocess == nil {
			t.Fatalf("reload task: %v", err)
		}
		if afterReprocess.Events[0].DeliveryReason != a2aAssistantStoppedWaitingReason {
			t.Fatalf("reason after immediate re-process = %q, want %q", afterReprocess.Events[0].DeliveryReason, a2aAssistantStoppedWaitingReason)
		}

		// A new request planned during the cooldown must also see the truthful failure reason.
		probe := a2aTask{A2ARow: db.A2ARow{Owner: caller.Owner, TargetMachine: target.Machine, TargetSession: target.Session}}
		sess := s.a2aDecorated(h.sessions[target.Machine][0])
		planned, _, err := s.a2aPlanDelivery(ctx, &probe, sess, s.a2aWakes.clock())
		if err != nil {
			t.Fatalf("a2aPlanDelivery: %v", err)
		}
		if planned != a2aAssistantStoppedWaitingReason {
			t.Fatalf("a2aPlanDelivery during cooldown = %q, want %q", planned, a2aAssistantStoppedWaitingReason)
		}

		// Once cooldown expires and the node accepts wakes again, retry succeeds.
		h.mu.Lock()
		h.sendErr = nil
		h.mu.Unlock()
		mu.Lock()
		*now = now.Add(a2aWakeCoalesceWindow)
		mu.Unlock()
		a2aMust(t, s.a2aProcess(ctx, st, cfg, afterReprocess))
		waitFor(t, "retry wake after cooldown succeeds", func() bool {
			got, err := decodeA2A(st.A2AGet(ctx, tk.ID))
			return err == nil && got != nil && got.State == a2aWorking && got.Events[0].Delivery == a2aDelivered && len(h.sentCalls()) == 2
		})
	})

	t.Run("failed wake model load preserves model-config reason during cooldown and retries after cooldown", func(t *testing.T) {
		_, h, st, cfg, caller, target := a2aAssistantWakeFixture(t)
		ctx := t.Context()
		// Corrupt assistant.model_picks before a fresh Service loads it so a2aAssistantWakeModel fails cleanly.
		a2aMust(t, st.PutSetting(ctx, models.ModelPicksKey, "not-a-map"))
		s := New(Options{Hub: h, Store: func() Store { return st }, Logf: testLogf(t)})
		now, mu := a2aVirtualClock(s, time.Date(2026, 12, 9, 10, 5, 0, 0, time.UTC))

		tk, err := s.a2aStart(ctx, st, cfg, caller, target, "fail-model-1", "", "Wake with unreadable pick.", false, nil)
		a2aMust(t, err)
		a2aMust(t, s.a2aProcess(ctx, st, cfg, tk))
		cur, err := decodeA2A(st.A2AGet(ctx, tk.ID))
		if err != nil || cur == nil {
			t.Fatal(err)
		}
		const wantReason = "The receiving assistant conversation's model configuration could not be loaded for wake; waiting for it to become live and idle."
		if cur.Events[0].DeliveryReason != wantReason {
			t.Fatalf("model failure reason = %q, want %q", cur.Events[0].DeliveryReason, wantReason)
		}

		// Re-process 1s later (inside cooldown): must preserve model failure reason and not claim wake in progress.
		mu.Lock()
		*now = now.Add(time.Second)
		mu.Unlock()
		a2aMust(t, s.a2aProcess(ctx, st, cfg, cur))
		cur, err = decodeA2A(st.A2AGet(ctx, tk.ID))
		if err != nil || cur == nil {
			t.Fatal(err)
		}
		if cur.Events[0].DeliveryReason != wantReason {
			t.Fatalf("model failure reason after 1s tick = %q, want %q", cur.Events[0].DeliveryReason, wantReason)
		}

		// Fix model picks and advance past cooldown: wake succeeds.
		a2aMust(t, st.PutSetting(ctx, models.ModelPicksKey, map[string]models.ModelPick{}))
		mu.Lock()
		*now = now.Add(a2aWakeCoalesceWindow)
		mu.Unlock()
		a2aMust(t, s.a2aProcess(ctx, st, cfg, cur))
		waitFor(t, "retry wake after model fix succeeds", func() bool {
			got, err := decodeA2A(st.A2AGet(ctx, tk.ID))
			return err == nil && got != nil && got.State == a2aWorking && got.Events[0].Delivery == a2aDelivered && len(h.sentCalls()) == 1
		})
	})

	t.Run("aborted pre-launch a2aSave conflict does not install cooldown or claim wake in progress", func(t *testing.T) {
		s, h, st, cfg, caller, target := a2aAssistantWakeFixture(t)
		_, _ = a2aVirtualClock(s, time.Date(2026, 12, 9, 10, 10, 0, 0, time.UTC))
		ctx := t.Context()

		tk, err := s.a2aStart(ctx, st, cfg, caller, target, "save-conflict-1", "", "Wake with stale rev.", false, nil)
		a2aMust(t, err)
		// Advance the stored revision so the stale copy hits errA2AConflict in a2aSave before launching the wake RPC.
		fresh, err := decodeA2A(st.A2AGet(ctx, tk.ID))
		if err != nil || fresh == nil {
			t.Fatal(err)
		}
		fresh.Events[0].WaitingSince = time.Now().UTC()
		a2aMust(t, s.a2aSave(ctx, st, fresh))
		stale := *tk
		stale.Events = append([]a2aEvent(nil), tk.Events...)
		stale.Events[0].WaitingSince = fresh.Events[0].WaitingSince

		if err := s.a2aProcess(ctx, st, cfg, &stale); !errors.Is(err, errA2AConflict) {
			t.Fatalf("stale a2aProcess err = %v, want errA2AConflict", err)
		}
		if len(h.sentCalls()) != 0 {
			t.Fatalf("aborted save sent %d wake calls, want 0", len(h.sentCalls()))
		}
		if s.a2aWakes.isCoalesced(target, s.a2aWakes.clock()) {
			t.Fatal("aborted save left target marked coalesced")
		}

		// Reloading and processing immediately (without advancing the clock) must launch the wake right away.
		reloaded, err := decodeA2A(st.A2AGet(ctx, tk.ID))
		if err != nil || reloaded == nil {
			t.Fatal(err)
		}
		a2aMust(t, s.a2aProcess(ctx, st, cfg, reloaded))
		waitFor(t, "immediate retry after save conflict wakes assistant", func() bool {
			got, err := decodeA2A(st.A2AGet(ctx, tk.ID))
			return err == nil && got != nil && got.State == a2aWorking && got.Events[0].Delivery == a2aDelivered && len(h.sentCalls()) == 1
		})
	})
}
