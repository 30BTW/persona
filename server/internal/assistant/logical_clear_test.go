//go:build !assistant_shard || assistant_fleet

package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"github.com/nwverse/persona/server/internal/testkit"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/schedule"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type clearTestDevices struct {
	*fleetDevs
	announced bool
}

func (d clearTestDevices) NodeAnnounced(machine, capability string) bool {
	return d.announced && machine == "server" && capability == nodeproto.AssistantSegmentClear
}

func clearTestFixture(t *testing.T, status string, announced bool) (*Service, *db.DB, clearTestDevices) {
	t.Helper()
	s, _, d, oldHistory := historyFixture(t)
	devices := clearTestDevices{fleetDevs: newFleetDevs(), announced: announced}
	node := devices.add("server", "Fixture")
	devices.setSessions("server", []proto.Session{
		{SessionID: "lead-chat", Assistant: true, Cwd: "/home/u/.persona/assistant", Agent: "codex", Launcher: "codex", Model: "test-model", PermissionMode: "default", Status: status},
		{SessionID: "side-chat", Assistant: true, Cwd: "/home/u/.persona/assistant", Agent: "codex", Launcher: "codex", Status: proto.StatusIdle},
		{SessionID: "empty-chat", Assistant: true, Cwd: "/home/u/.persona/assistant", Agent: "codex", Launcher: "codex", Model: "test-model", Status: proto.StatusIdle},
	})
	s.devs = &logicalDevices{Devices: devices, s: s}
	node.call = func(method string, raw json.RawMessage) (any, error) {
		var p struct {
			Session string `json:"session_id"`
		}
		_ = json.Unmarshal(raw, &p)
		switch method {
		case DeviceSessionItems:
			if p.Session == "empty-chat" {
				return historyPage{History: "empty", Items: []proto.Item{}}, nil
			}
			return oldHistory.page("server", raw)
		case "session.item":
			return oldHistory.items[0], nil
		case "assistant.segment.turn":
			state := map[string]any{"status": status}
			if status == proto.StatusWorking {
				state["turn_id"], state["expires_at"] = "running-turn", time.Now().Add(time.Minute)
			}
			return state, nil
		case "assistant.segment.interrupt":
			return map[string]any{"settled": true, "status": proto.StatusIdle}, nil
		case "assistant.segment.check":
			return segmentTarget{Registered: true, Engine: "codex", SupervisionPolicy: true, Prepare: true}, nil
		case "assistant.segment.prepare":
			return map[string]any{"session_id": "empty-chat", "prepared": true}, nil
		case "assistant.prepare":
			return map[string]string{"cwd": "/example/assistant"}, nil
		default:
			return map[string]bool{"ok": true}, nil
		}
	}
	return s, d, devices
}

func clearTestPost(t *testing.T, s *Service, id, token string) (int, map[string]any) {
	t.Helper()
	p, err := json.Marshal(map[string]any{"machine_id": "server", "operation_id": "my-clear", "expected_epoch": 1, "confirmation_token": token})
	if err != nil {
		t.Fatal(err)
	}
	status, raw := conversationSwitchTestCall(t, s, http.MethodPost, "/api/v1/assistant/conversations/"+id+"/clear", "", string(p))
	var out map[string]any
	_ = json.Unmarshal(raw, &out)
	return status, out
}

func TestDirectionClearHTTP(t *testing.T) {
	t.Run("idle preserves the public identity", func(t *testing.T) {
		s, d, devices := clearTestFixture(t, proto.StatusIdle, true)
		status, out := clearTestPost(t, s, "lead-chat", "")
		if status != http.StatusOK || out["phase"] != "accepted" {
			t.Fatalf("idle clear HTTP %d: %v", status, out)
		}
		c, err := d.LogicalConversation(t.Context(), "server", "lead-chat")
		if err != nil || c == nil {
			t.Fatalf("logical conversation: %+v %v", c, err)
		}
		a, ok := c.Active()
		if !ok || c.Epoch != 2 || c.SessionID != "lead-chat" || a.SessionID != "empty-chat" || !s.isLeader(t.Context(), c.SessionID) {
			t.Fatalf("clear lost the direction or its new segment: %+v", c)
		}
		status, out = clearTestPost(t, s, "lead-chat", "")
		if status != http.StatusOK || out["phase"] != "accepted" || len(devices.callsTo("server", "assistant.segment.prepare")) != 1 {
			t.Fatalf("replayed clear HTTP %d: %v", status, out)
		}
	})
	t.Run("busy requires confirmation for the reported turn", func(t *testing.T) {
		s, _, devices := clearTestFixture(t, proto.StatusWorking, true)
		status, out := clearTestPost(t, s, "lead-chat", "")
		state, _ := out["state"].(map[string]any)
		token, _ := out["confirmation_token"].(string)
		if status != http.StatusConflict || out["code"] != "segment_confirmation_required" || state["turn_id"] != "running-turn" || token == "" {
			t.Fatalf("preflight HTTP %d: %v", status, out)
		}
		if calls := devices.callsTo("server", "assistant.segment.interrupt"); len(calls) != 0 {
			t.Fatalf("preflight interrupted a turn: %s", calls)
		}
		status, out = clearTestPost(t, s, "lead-chat", token)
		calls := devices.callsTo("server", "assistant.segment.interrupt")
		if status != http.StatusOK || out["phase"] != "accepted" || len(calls) != 1 || !strings.Contains(string(calls[0]), `"expected_turn_id":"running-turn"`) {
			t.Fatalf("confirmed clear HTTP %d %v; interrupt calls %s", status, out, calls)
		}
		if calls := devices.callsTo("server", "session.interrupt"); len(calls) != 0 {
			t.Fatalf("clear used ordinary stop: %s", calls)
		}
	})
	t.Run("old node rejects the direction and ordinary chats are ineligible", func(t *testing.T) {
		s, _, devices := clearTestFixture(t, proto.StatusIdle, false)
		status, out := clearTestPost(t, s, "lead-chat", "")
		if status != http.StatusConflict || out["code"] != "segment_clear_unsupported" {
			t.Fatalf("old-node HTTP %d: %v", status, out)
		}
		status, out = clearTestPost(t, s, "side-chat", "")
		if status != http.StatusConflict || out["code"] != "segment_clear_ineligible" {
			t.Fatalf("ordinary conversation HTTP %d: %v", status, out)
		}
		if calls := devices.callsTo("server", "assistant.segment.turn"); len(calls) != 0 {
			t.Fatalf("ineligible requests reached the Node: %s", calls)
		}
	})
}

func clearTestWrapNode(devices clearTestDevices, wrap func(func(string, json.RawMessage) (any, error), string, json.RawMessage) (any, error)) {
	devices.mu.Lock()
	defer devices.mu.Unlock()
	node := devices.machines["server"]
	previous := node.call
	node.call = func(method string, raw json.RawMessage) (any, error) { return wrap(previous, method, raw) }
}

func TestDirectionClearRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, code string
		state      map[string]any
		refuse     bool
	}{
		{name: "changed turn", code: "segment_turn_changed", state: map[string]any{"status": "working", "turn_id": "next-turn"}},
		{name: "blocked interaction", code: "segment_interaction_pending", state: map[string]any{"status": "blocked"}},
		{name: "unpreservable background work", code: "segment_background_work", refuse: true},
		{name: "unconfirmed interrupt", code: "segment_interrupt_unconfirmed", refuse: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, _, devices := clearTestFixture(t, proto.StatusWorking, true)
			_, preflight := clearTestPost(t, s, "lead-chat", "")
			token, _ := preflight["confirmation_token"].(string)
			if token == "" {
				t.Fatalf("no confirmation: %v", preflight)
			}
			clearTestWrapNode(devices, func(previous func(string, json.RawMessage) (any, error), method string, raw json.RawMessage) (any, error) {
				if method == "assistant.segment.interrupt" && tc.refuse {
					return nil, &rpc.Error{Code: tc.code, Data: json.RawMessage(`{"status":"working","turn_id":"running-turn"}`)}
				}
				if method == "assistant.segment.turn" && tc.state != nil {
					return tc.state, nil
				}
				return previous(method, raw)
			})
			status, out := clearTestPost(t, s, "lead-chat", token)
			if status != http.StatusConflict || out["code"] != tc.code || out["state"] == nil || len(devices.callsTo("server", "assistant.segment.prepare")) != 0 {
				t.Fatalf("clear refused %d: %v", status, out)
			}
			if !tc.refuse && len(devices.callsTo("server", "assistant.segment.interrupt")) != 0 {
				t.Fatal("manager interrupted a blocked or changed turn")
			}
		})
	}
	t.Run("expired confirmation", func(t *testing.T) {
		s, _, devices := clearTestFixture(t, proto.StatusWorking, true)
		status, out := clearTestPost(t, s, "lead-chat", "invalid-or-expired")
		if status != http.StatusConflict || out["code"] != "segment_confirmation_expired" || out["state"] == nil || len(devices.callsTo("server", "assistant.segment.interrupt")) != 0 {
			t.Fatalf("expired confirmation HTTP %d: %v", status, out)
		}
	})
}

func TestDirectionClearFreezesDeliveriesAndFollowups(t *testing.T) {
	ctx := t.Context()
	s, d, devices := clearTestFixture(t, proto.StatusIdle, true)
	now := time.Now().UTC()
	const followup = "due-followup"
	sc, err := s.schedule().LockedSchedule(ctx)
	if err != nil {
		t.Fatal(err)
	}
	err = s.schedule().SaveLocked(sc, []schedule.Task{{ID: followup, MachineID: "server", SessionID: "lead-chat", Title: "Check pending work", Prompt: "Continue the follow-up", Repeat: schedule.RepeatOnce, Enabled: true, At: now}})
	sc.Mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	var preparing atomic.Bool
	clearTestWrapNode(devices, func(previous func(string, json.RawMessage) (any, error), method string, raw json.RawMessage) (any, error) {
		if method == "assistant.segment.prepare" && !preparing.Swap(true) {
			return nil, rpc.ErrClosed
		}
		if method == "assistant.segment.receipt" && !preparing.Load() {
			return map[string]any{"session_id": "empty-chat", "prepared": true}, nil
		}
		return previous(method, raw)
	})
	status, out := clearTestPost(t, s, "lead-chat", "")
	if status != http.StatusAccepted || out["phase"] != "in_doubt" {
		t.Fatalf("clear receipt was lost: HTTP %d %v", status, out)
	}
	p := map[string]any{"session_id": "lead-chat", "text": "message while clearing", "client_msg_id": "held-message"}
	var queued logicalQueuedReply
	if err := s.call(ctx, "server", DeviceAssistantSend, p, &queued); err != nil || !queued.Queued {
		t.Fatalf("input was not held: %+v %v", queued, err)
	}
	s.schedule().RunDue(ctx, now.Add(time.Second))
	sc.Inflight.Wait()
	sc, err = s.schedule().LockedSchedule(ctx)
	if err != nil {
		t.Fatal(err)
	}
	i := sc.IndexLocked(followup)
	stillDue := i >= 0 && sc.Tasks[i].Enabled && sc.Tasks[i].LastRun.IsZero()
	sc.Mu.Unlock()
	if !stillDue || len(devices.callsTo("server", DeviceAssistantSend)) != 0 {
		t.Fatalf("follow-up was consumed or something sent before activation: due=%v sends=%s", stillDue, devices.callsTo("server", DeviceAssistantSend))
	}
	preparing.Store(false)
	status, out = clearTestPost(t, s, "lead-chat", "")
	if status != http.StatusOK || out["phase"] != "accepted" {
		t.Fatalf("recovered clear HTTP %d %v", status, out)
	}
	c, err := d.LogicalConversation(ctx, "server", "lead-chat")
	if err != nil || c == nil || c.Epoch != 2 {
		t.Fatalf("recovered root: %+v %v", c, err)
	}
	calls := devices.callsTo("server", DeviceAssistantSend)
	if len(calls) != 1 || !strings.Contains(string(calls[0]), `"session_id":"empty-chat"`) || !strings.Contains(string(calls[0]), `"text":"message while clearing"`) {
		t.Fatalf("held message did not reach the empty segment exactly once: %s", calls)
	}
	s.schedule().RunDue(ctx, now.Add(2*time.Second))
	sc.Inflight.Wait()
	calls = devices.callsTo("server", DeviceAssistantSend)
	if len(calls) != 2 || !strings.Contains(string(calls[1]), `"session_id":"empty-chat"`) || !strings.Contains(string(calls[1]), "Continue the follow-up") {
		t.Fatalf("follow-up did not reach the new physical segment: %s", calls)
	}
}

func TestDirectionClearFeedBoundary(t *testing.T) {
	s, _, _ := clearTestFixture(t, proto.StatusIdle, true)
	put := func(id string) {
		t.Helper()
		if added, err := s.appendFeedOnce(context.Background(), id, "lead-chat", feedNotice, "", noticeBody{Text: id}); err != nil || !added {
			t.Fatalf("seed feed %s: %v", id, err)
		}
	}
	put("before-clear")
	if status, out := clearTestPost(t, s, "lead-chat", ""); status != http.StatusOK {
		t.Fatalf("clear HTTP %d: %v", status, out)
	}
	put("after-clear")
	for _, tc := range []struct{ query, want, absent string }{
		{"", "after-clear", "before-clear"},
		{"?paginate=1", "after-clear", "before-clear"},
		{"?paginate=1&before_clear=1", "before-clear", "after-clear"},
	} {
		status, body := conversationSwitchTestCall(t, s, http.MethodGet, "/api/v1/assistant/conversations/lead-chat/feed"+tc.query, "", "")
		if status != http.StatusOK || !strings.Contains(string(body), tc.want) || strings.Contains(string(body), tc.absent) {
			t.Errorf("feed %s HTTP %d: %s", tc.query, status, body)
		}
	}
}

func TestDirectionClearConcurrentRetry(t *testing.T) {
	s, d, devices := clearTestFixture(t, proto.StatusIdle, true)
	started, unblock := make(chan struct{}), make(chan struct{})
	var release sync.Once
	defer release.Do(func() { close(unblock) })
	clearTestWrapNode(devices, func(previous func(string, json.RawMessage) (any, error), method string, raw json.RawMessage) (any, error) {
		if method == "assistant.segment.retire" && !strings.Contains(string(raw), "superseded_at_epoch") {
			select {
			case <-started:
				return nil, errors.New("duplicate retirement")
			default:
				close(started)
				<-unblock
			}
		}
		return previous(method, raw)
	})
	type reply struct {
		status int
		body   map[string]any
	}
	done := make(chan reply, 1)
	go func() {
		status, out := clearTestPost(t, s, "lead-chat", "")
		done <- reply{status, out}
	}()
	select {
	case <-started:
	case out := <-done:
		t.Fatalf("retirement did not start: %+v", out)
	case <-time.After(5 * time.Second):
		t.Fatal("retirement did not start")
	}
	if status, out := clearTestPost(t, s, "lead-chat", ""); status != http.StatusAccepted || out["phase"] != "prepared" {
		t.Fatalf("concurrent replay HTTP %d: %v", status, out)
	}
	status, body := conversationSwitchTestCall(t, s, http.MethodPost, "/api/v1/assistant/conversations/lead-chat/clear", "", `{"machine_id":"server","operation_id":"competing-clear","expected_epoch":1}`)
	if status != http.StatusConflict || !strings.Contains(string(body), `"code":"busy"`) {
		t.Fatalf("competing operation HTTP %d: %s", status, body)
	}
	release.Do(func() { close(unblock) })
	select {
	case out := <-done:
		if out.status != http.StatusOK || out.body["phase"] != "accepted" {
			t.Fatalf("first request HTTP %d: %v", out.status, out.body)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("activation did not complete")
	}
	if calls := devices.callsTo("server", "assistant.segment.retire"); len(calls) != 2 {
		t.Fatalf("retirement and epoch seal must each run once: %s", calls)
	}
	c, err := d.LogicalConversation(t.Context(), "server", "lead-chat")
	if err != nil || c == nil || c.Epoch != 2 || c.ClearFloorSeq == nil || len(devices.callsTo("server", "assistant.segment.prepare")) != 1 {
		t.Fatalf("no unique activation: %+v %v", c, err)
	}
}

func TestDirectionClearPreservesConversationRelay(t *testing.T) {
	ctx := t.Context()
	s, d, devices := clearTestFixture(t, proto.StatusIdle, true)
	var ready atomic.Bool
	clearTestWrapNode(devices, func(previous func(string, json.RawMessage) (any, error), method string, raw json.RawMessage) (any, error) {
		switch method {
		case "assistant.segment.prepare":
			return nil, rpc.ErrClosed
		case "assistant.segment.receipt":
			if ready.Load() {
				return map[string]any{"session_id": "empty-chat", "prepared": true}, nil
			}
		}
		return previous(method, raw)
	})
	if status, out := clearTestPost(t, s, "lead-chat", ""); status != http.StatusAccepted {
		t.Fatalf("clear did not wait for preparation: %d %v", status, out)
	}
	if reply, err := s.toolConversationSend(ctx, "side-chat", json.RawMessage(`{"id":"lead-chat","text":"Relay during clear"}`)); err != nil || !strings.Contains(reply, "queued") {
		t.Fatalf("relay was not retained: %q %v", reply, err)
	}
	if calls := devices.callsTo("server", DeviceAssistantSend); len(calls) != 0 {
		t.Fatalf("relay reached the old physical session: %s", calls)
	}
	if n := s.queuedFor("lead-chat"); n != 1 {
		t.Fatalf("relay did not remain pending in the public conversation: queued=%d", n)
	}
	pending, err := d.ConversationInputPending(ctx, "server", "lead-chat")
	if err != nil || pending {
		t.Fatalf("relay entered the execution queue before activation: %v %v", pending, err)
	}
	ready.Store(true)
	if status, out := clearTestPost(t, s, "lead-chat", ""); status != http.StatusOK {
		t.Fatalf("clear did not activate: %d %v", status, out)
	}
	waitFor(t, "relay to reach the new segment", func() bool {
		s.logicalSweep(ctx)
		calls := devices.callsTo("server", DeviceAssistantSend)
		if len(calls) > 1 {
			t.Fatalf("relay duplicated: %s", calls)
		}
		return len(calls) == 1 && strings.Contains(string(calls[0]), `"session_id":"empty-chat"`) && strings.Contains(string(calls[0]), "Relay during clear")
	})
}

func TestDirectionClearPreservesSupervisionReport(t *testing.T) {
	testkit.Slow(t, "waits out the relay look gap (about 10 s)")
	ctx := t.Context()
	s, d, devices := clearTestFixture(t, proto.StatusIdle, true)
	superviseTimed(t, s, superviseTimings{gather: 900 * time.Millisecond})
	rows, _ := devices.Sessions("server")
	devices.setSessions("server", append(rows, proto.Session{SessionID: "worker-session", Agent: "claude", Status: proto.StatusIdle}))
	todo, err := s.createTodo(ctx, "Direction work", "", "lead-chat", "")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.superviseTodo(ctx, todo.ID, "lead-chat", []string{"Record the result"}, 30); err != nil {
		t.Fatal(err)
	}
	if err := s.linkTodoAgent(ctx, todo.ID, "server", "worker-session", "Worker", "/example/project", "claude"); err != nil {
		t.Fatal(err)
	}
	const report = "The direction check finished successfully"
	ready := atomic.Bool{}
	var received atomic.Pointer[proto.Item]
	clearTestWrapNode(devices, func(previous func(string, json.RawMessage) (any, error), method string, raw json.RawMessage) (any, error) {
		switch method {
		case "assistant.segment.prepare":
			return nil, rpc.ErrClosed
		case "assistant.segment.receipt":
			if ready.Load() {
				return map[string]any{"session_id": "empty-chat", "prepared": true}, nil
			}
		case DeviceAssistantSend, DeviceSessionItems:
			var p struct {
				SessionID string `json:"session_id"`
				Text      string `json:"text"`
			}
			if err := json.Unmarshal(raw, &p); err != nil {
				return nil, err
			}
			if p.SessionID != "empty-chat" {
				break
			}
			if method == DeviceAssistantSend {
				received.Store(&proto.Item{ID: "report-check", Seq: 1, Role: "user", Kind: proto.KindText, Text: p.Text, TS: time.Now()})
				return map[string]any{"session_id": p.SessionID}, nil
			}
			if item := received.Load(); item != nil {
				return map[string]any{"history": "empty", "items": []proto.Item{*item}, "from_seq": 0, "to_seq": 1}, nil
			}
		}
		return previous(method, raw)
	})
	if status, body := clearTestPost(t, s, "lead-chat", ""); status != http.StatusAccepted {
		t.Fatalf("clear did not wait for preparation: %d %v", status, body)
	}
	if reply := s.mcpCall(ctx, "server", "worker-session", "report_to_supervisor", json.RawMessage(`{"kind":"done","text":"The direction check finished successfully"}`), false); reply.IsError {
		t.Fatalf("worker report was refused: %+v", reply)
	}
	// Drive the ordinary supervision digest while the clear still has no target receipt.
	s.sendDigest(ctx)
	if n := s.queuedFor("lead-chat"); n != 1 || len(devices.callsTo("server", DeviceAssistantSend)) != 0 {
		t.Fatalf("supervision report is not held in the relay queue: queued=%d sends=%s", n, devices.callsTo("server", DeviceAssistantSend))
	}
	pending, err := d.ConversationInputPending(ctx, "server", "lead-chat")
	if err != nil || pending {
		t.Fatalf("report entered the execution queue before activation: %v %v", pending, err)
	}
	ready.Store(true)
	if status, body := clearTestPost(t, s, "lead-chat", ""); status != http.StatusOK {
		t.Fatalf("clear did not activate: %d %v", status, body)
	}
	waitFor(t, "worker report to reach the new segment", func() bool {
		s.logicalSweep(ctx)
		item := received.Load()
		return item != nil && strings.Contains(item.Text, report)
	})
	// A queued send is confirmed only by its transcript item, at the ordinary relay retry interval.
	ticker := time.NewTicker(100 * time.Millisecond)
	defer ticker.Stop()
	deadline := time.NewTimer(relayLookGap + 5*time.Second)
	defer deadline.Stop()
	for s.queuedFor("lead-chat") != 0 {
		select {
		case <-deadline.C:
			t.Fatal("supervision did not acknowledge the delivered transcript item")
		case <-ticker.C:
			s.drainIfIdle(ctx, "server", "lead-chat")
		}
	}
	calls := devices.callsTo("server", DeviceAssistantSend)
	if len(calls) != 1 || !strings.Contains(string(calls[0]), `"session_id":"empty-chat"`) {
		t.Fatalf("report was not delivered exactly once to the new segment: %s", calls)
	}
	stored, ok := s.todoNow(todo.ID)
	if !ok || stored.DoneAt != nil || stored.Supervision == nil || stored.Supervision.Supervisor != "lead-chat" || stored.Origin != "lead-chat" {
		t.Fatalf("report or clear changed task ownership: %+v", stored)
	}
}

func TestDirectionClearIdleAndBusyStates(t *testing.T) {
	t.Run("at-rest node statuses succeed even with stale hub row or legacy unverified reason", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			rowStatus string
			turnState map[string]any
		}{
			{
				name:      "done node with unknown hub row and legacy reason",
				rowStatus: proto.StatusUnknown,
				turnState: map[string]any{"status": proto.StatusDone, "reason": "segment_turn_unverified"},
			},
			{
				name:      "done node with stale working hub row and legacy reason",
				rowStatus: proto.StatusWorking,
				turnState: map[string]any{"status": proto.StatusDone, "reason": "segment_turn_unverified"},
			},
			{
				name:      "interrupted node with unknown hub row",
				rowStatus: proto.StatusUnknown,
				turnState: map[string]any{"status": proto.StatusInterrupted},
			},
			{
				name:      "offline node with unknown hub row",
				rowStatus: proto.StatusUnknown,
				turnState: map[string]any{"status": proto.StatusOffline},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s, d, devices := clearTestFixture(t, tc.rowStatus, true)
				clearTestWrapNode(devices, func(previous func(string, json.RawMessage) (any, error), method string, raw json.RawMessage) (any, error) {
					if method == "assistant.segment.turn" {
						return tc.turnState, nil
					}
					return previous(method, raw)
				})
				status, out := clearTestPost(t, s, "lead-chat", "")
				if status != http.StatusOK || out["phase"] != "accepted" {
					t.Fatalf("expected idle clear 200 accepted, got HTTP %d: %v", status, out)
				}
				c, err := d.LogicalConversation(t.Context(), "server", "lead-chat")
				if err != nil || c == nil || c.Epoch != 2 {
					t.Fatalf("expected activated cleared segment, got %+v %v", c, err)
				}
			})
		}
	})

	t.Run("running turn without turn ID still refuses without interrupting", func(t *testing.T) {
		s, _, devices := clearTestFixture(t, proto.StatusWorking, true)
		clearTestWrapNode(devices, func(previous func(string, json.RawMessage) (any, error), method string, raw json.RawMessage) (any, error) {
			if method == "assistant.segment.turn" {
				return map[string]any{"status": proto.StatusWorking, "reason": "segment_turn_unverified"}, nil
			}
			return previous(method, raw)
		})
		status, out := clearTestPost(t, s, "lead-chat", "")
		if status != http.StatusConflict || out["code"] != "segment_turn_unverified" {
			t.Fatalf("expected 409 segment_turn_unverified for working unverified turn, got HTTP %d: %v", status, out)
		}
		if calls := devices.callsTo("server", "assistant.segment.interrupt"); len(calls) != 0 {
			t.Fatalf("must not interrupt unverified running turn: %s", calls)
		}
		if calls := devices.callsTo("server", "session.interrupt"); len(calls) != 0 {
			t.Fatalf("must not send session.interrupt: %s", calls)
		}
		if calls := devices.callsTo("server", "assistant.segment.prepare"); len(calls) != 0 {
			t.Fatalf("must not prepare new segment for running turn: %s", calls)
		}
	})

	t.Run("unknown node status fails closed even when cached hub row is idle", func(t *testing.T) {
		s, _, devices := clearTestFixture(t, proto.StatusIdle, true)
		clearTestWrapNode(devices, func(previous func(string, json.RawMessage) (any, error), method string, raw json.RawMessage) (any, error) {
			if method == "assistant.segment.turn" {
				return map[string]any{"status": proto.StatusUnknown, "reason": "segment_turn_unverified"}, nil
			}
			return previous(method, raw)
		})
		status, out := clearTestPost(t, s, "lead-chat", "")
		if status != http.StatusConflict || out["code"] != "segment_turn_unverified" {
			t.Fatalf("expected fail-closed 409 segment_turn_unverified, got HTTP %d: %v", status, out)
		}
		if calls := devices.callsTo("server", "assistant.segment.prepare"); len(calls) != 0 {
			t.Fatalf("must not prepare new segment when node status is unknown: %s", calls)
		}
	})

	t.Run("background work and non-turn busy states report specific refusal codes", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			mutate func(*proto.Session)
			want   string
		}{
			{
				name:   "background task running",
				mutate: func(row *proto.Session) { row.Background = []proto.BackgroundTask{{ID: "bg-1", Kind: "monitor"}} },
				want:   "segment_background_work",
			},
			{
				name:   "queued input waiting",
				mutate: func(row *proto.Session) { row.Queued = []string{"next message"} },
				want:   "busy",
			},
			{
				name:   "compaction running",
				mutate: func(row *proto.Session) { row.Compaction = &proto.Compaction{State: proto.CompactionRunning} },
				want:   "busy",
			},
			{
				name:   "session starting",
				mutate: func(row *proto.Session) { row.Starting = true },
				want:   "busy",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				s, _, devices := clearTestFixture(t, proto.StatusDone, true)
				rows, _ := devices.Sessions("server")
				for i := range rows {
					if rows[i].SessionID == "lead-chat" {
						tc.mutate(&rows[i])
					}
				}
				devices.setSessions("server", rows)
				clearTestWrapNode(devices, func(previous func(string, json.RawMessage) (any, error), method string, raw json.RawMessage) (any, error) {
					if method == "assistant.segment.turn" {
						return map[string]any{"status": proto.StatusDone, "reason": "segment_turn_unverified"}, nil
					}
					return previous(method, raw)
				})
				status, out := clearTestPost(t, s, "lead-chat", "")
				if status != http.StatusConflict || out["code"] != tc.want {
					t.Fatalf("expected 409 %s, got HTTP %d: %v", tc.want, status, out)
				}
			})
		}
	})
}

func TestDirectionClearFeedViewBoundary(t *testing.T) {
	ctx := t.Context()
	s, d, _ := clearTestFixture(t, proto.StatusIdle, true)
	put := func(id string) string {
		t.Helper()
		at := time.Now().UTC()
		data, err := json.Marshal(map[string]any{"fallback": id, "sections": []any{}})
		if err != nil {
			t.Fatal(err)
		}
		if err := d.CreateAssistantView(ctx, db.AssistantViewRow{ID: id, Conversation: "lead-chat", MachineID: "server", View: data, Version: 1, CreatedAt: at, UpdatedAt: at},
			db.FeedRow{ID: id + "-feed", Conversation: "lead-chat", Kind: "view", Ref: id, At: at}); err != nil {
			t.Fatal(err)
		}
		key := wire.AssistantBlockKey(id+"-item", 0)
		if _, err := d.RegisterAssistantViewBlock(ctx, db.AssistantViewBlockRow{Conversation: "lead-chat", Key: key, MachineID: "server", ItemID: id + "-item", View: data, CreatedAt: at}); err != nil {
			t.Fatal(err)
		}
		for _, target := range []string{id, key} {
			_, created, err := d.BeginAssistantViewAction(ctx, db.AssistantViewActionRow{Conversation: "lead-chat", Key: target, Action: "confirm", ClientMsgID: target + "-input", MessageID: target + "-reply", MachineID: "server", Text: "Confirm", At: at}, 1)
			if err != nil || !created {
				t.Fatalf("seed view action %s: %v (%v)", target, created, err)
			}
		}
		return key
	}
	before := put("view-before-clear")
	if status, out := clearTestPost(t, s, "lead-chat", ""); status != http.StatusOK {
		t.Fatalf("clear HTTP %d: %v", status, out)
	}
	after := put("view-after-clear")
	for _, c := range []struct{ path, want, absent, block, otherBlock string }{
		{"", "view-after-clear", "view-before-clear", after, before},
		{"?paginate=1&before_clear=1", "view-before-clear", "view-after-clear", before, after},
	} {
		status, body := conversationSwitchTestCall(t, s, http.MethodGet, "/api/v1/assistant/conversations/lead-chat/feed"+c.path, "", "")
		var snapshot struct {
			Views   map[string]json.RawMessage `json:"views"`
			Actions map[string]json.RawMessage `json:"view_actions"`
			Blocks  []string                   `json:"view_blocks"`
		}
		if err := json.Unmarshal(body, &snapshot); err != nil || status != http.StatusOK {
			t.Fatalf("feed HTTP %d: %s (%v)", status, body, err)
		}
		if len(snapshot.Actions) != 2 || snapshot.Actions[c.want] == nil || snapshot.Actions[c.block] == nil {
			t.Errorf("feed %q exposed actions from the wrong side of the boundary: %s", c.path, body)
		}
		if !strings.Contains(string(snapshot.Views[c.want]), c.want) || snapshot.Views[c.absent] != nil || len(snapshot.Blocks) != 1 || snapshot.Blocks[0] != c.block {
			t.Errorf("feed %q did not honor the clear boundary: %s (unexpected block %s)", c.path, body, c.otherBlock)
		}
	}
}

func TestDirectionClearFirstContext(t *testing.T) {
	ctx := t.Context()
	s, _, _ := clearTestFixture(t, proto.StatusIdle, true)
	todo, err := s.createTodo(ctx, "Latest direction work", "", "lead-chat", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.createTodo(ctx, "Other direction work", "", "side-chat", ""); err != nil {
		t.Fatal(err)
	}
	if status, out := clearTestPost(t, s, "lead-chat", ""); status != http.StatusOK {
		t.Fatalf("clear HTTP %d: %v", status, out)
	}
	s.directions.mu.Lock()
	if !s.directionsLocked(ctx) {
		s.directions.mu.Unlock()
		t.Fatal("direction settings unavailable")
	}
	s.directions.m["lead-chat"] = &direction{Notes: "Latest direction instruction"}
	s.directions.mu.Unlock()
	s.memoryEntries = &memEntrySource{entries: []proto.AssistantEntry{
		{Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "Respect the current decision", At: time.Now(), Scope: proto.AssistantEntryScope{Executor: "assistant", Personal: true}},
		{Type: "decision", By: "user", Trust: "user_verbatim", Status: "active", Text: "Other project decision", At: time.Now(), Scope: proto.AssistantEntryScope{Executor: "assistant", Project: []string{"other-project"}, Personal: true}},
	}}
	s.live.mu.Lock()
	s.live.snap = &prompts.Snapshot{Tasks: []prompts.SnapshotTask{{Title: "Old cached direction work", Owner: prompts.SnapshotOwner{Origin: "lead-chat"}}}}
	s.live.at = time.Now()
	s.live.mu.Unlock()
	answer, ok, err := s.NodeAnswer(ctx, "server", "assistant.context", json.RawMessage(`{"session_id":"empty-chat","recovery_id":"previous-context"}`))
	if err != nil || !ok {
		t.Fatalf("first context: %+v %t %v", answer, ok, err)
	}
	out := answer.(ContextResult)
	for _, want := range []string{"Latest direction work", "Latest direction instruction", "Respect the current decision"} {
		if !strings.Contains(out.Text, want) {
			t.Fatalf("first context omitted %q: %+v", want, out)
		}
	}
	for _, absent := range []string{"Old cached direction work", "Other direction work", "Other project decision"} {
		if strings.Contains(out.Text, absent) {
			t.Fatalf("first context included %q: %+v", absent, out)
		}
	}
	if out.Recovery != "" {
		t.Fatalf("first context included compaction recovery: %+v", out)
	}
	if stored, found := s.todoNow(todo.ID); !found || stored.Origin != "lead-chat" {
		t.Fatalf("clear moved direction work: %+v", stored)
	}
}
