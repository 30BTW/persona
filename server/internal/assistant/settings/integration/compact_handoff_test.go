package integration_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

type compactHandoffStore struct {
	*platformtest.MemStore
	mu          sync.Mutex
	todos       []db.TodoRow
	agents      []db.TodoAgentRow
	supervision map[string]db.TodoSupervisionRow
}

func newCompactHandoffStore(now time.Time) *compactHandoffStore {
	return &compactHandoffStore{
		MemStore: &platformtest.MemStore{},
		todos: []db.TodoRow{
			{ID: "todo_origin", Title: "Origin Task", Origin: "owner-main", CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
			{ID: "todo_receive", Title: "Verification Task", Origin: "owner-main", CreatedAt: now.Add(-time.Hour), UpdatedAt: now},
		},
		agents: []db.TodoAgentRow{
			{TodoID: "todo_origin", MachineID: "box", SessionID: "origin-a", Cwd: "/code/app", Agent: "codex", LinkedAt: now.Add(-30 * time.Minute)},
			{TodoID: "todo_receive", MachineID: "box", SessionID: "receiver", Cwd: "/code/app", Agent: "claude", LinkedAt: now.Add(-30 * time.Minute)},
		},
		supervision: map[string]db.TodoSupervisionRow{
			"todo_origin":  {TodoID: "todo_origin", Supervisor: "owner-main", SupervisorSource: "explicit", DoneWhen: []string{"Verify"}, Reviews: json.RawMessage(`[]`), UpdatedAt: now},
			"todo_receive": {TodoID: "todo_receive", Supervisor: "owner-main", SupervisorSource: "explicit", DoneWhen: []string{"Run checks"}, Reviews: json.RawMessage(`[]`), UpdatedAt: now},
		},
	}
}

func (s *compactHandoffStore) ListTodos(context.Context) ([]db.TodoRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.todos), nil
}
func (s *compactHandoffStore) ListAllTodoSpaces(context.Context) ([]db.TodoSpaceRow, error) {
	return nil, nil
}
func (s *compactHandoffStore) ListAllTodoAgents(context.Context) ([]db.TodoAgentRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.agents), nil
}
func (s *compactHandoffStore) ListTodoSupervision(context.Context) ([]db.TodoSupervisionRow, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]db.TodoSupervisionRow, 0, len(s.supervision))
	for _, row := range s.supervision {
		out = append(out, row)
	}
	return out, nil
}
func (s *compactHandoffStore) PutTodoSupervision(_ context.Context, r db.TodoSupervisionRow) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.supervision[r.TodoID] = r
	return nil
}
func (s *compactHandoffStore) ListTodoDecisions(context.Context, string, bool) ([]db.TodoDecisionRow, error) {
	return nil, nil
}
func (s *compactHandoffStore) InsertTodoDecision(context.Context, db.TodoDecisionRow) (bool, error) {
	return false, nil
}
func (s *compactHandoffStore) ReviewTodo(context.Context, string, string, bool, time.Time, *db.TodoSupervisionRow, *db.FeedRow, db.TodoReviewGuard, func() error) (*db.TodoRow, bool, error) {
	return nil, false, nil
}
func (s *compactHandoffStore) LinkTodoReviewer(context.Context, string, string, string, string, string, string, string, time.Time) error {
	return nil
}
func (s *compactHandoffStore) CreateTodo(context.Context, db.TodoRow) error { return nil }
func (s *compactHandoffStore) UpdateTodo(context.Context, string, *string, *string, *bool, time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (s *compactHandoffStore) EditTodo(context.Context, string, db.TodoEdit, time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (s *compactHandoffStore) SeeTodo(context.Context, string, *time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (s *compactHandoffStore) AutoSeeTodo(context.Context, string, time.Time, *time.Time, time.Time) (*db.TodoRow, bool, error) {
	return nil, false, nil
}
func (s *compactHandoffStore) RestoreTodo(context.Context, string, time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (s *compactHandoffStore) SetTodoSomeday(context.Context, string, *time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (s *compactHandoffStore) ClaimTodoReminder(context.Context, string, time.Time, time.Time) (bool, error) {
	return false, nil
}
func (s *compactHandoffStore) RetitleTodo(context.Context, string, string, string, time.Time) (*db.TodoRow, bool, error) {
	return nil, false, nil
}
func (s *compactHandoffStore) FailTodo(context.Context, string, string, time.Time, ...*db.TodoRun) (*db.TodoRow, error) {
	return nil, nil
}
func (s *compactHandoffStore) AutoDoneTodo(context.Context, string, string, time.Time, time.Time, func() error, ...*db.TodoRun) (*db.TodoRow, bool, error) {
	return nil, false, nil
}
func (s *compactHandoffStore) RetryTodo(context.Context, string, time.Time, ...time.Time) (*db.TodoRow, *db.TodoRun, error) {
	return nil, nil, nil
}
func (s *compactHandoffStore) DeleteTodo(context.Context, string) error { return nil }
func (s *compactHandoffStore) LinkTodoSpace(context.Context, string, string, string, time.Time, db.KeptLinks) (string, error) {
	return "", nil
}
func (s *compactHandoffStore) UnlinkTodoSpace(context.Context, string, string, string, db.KeptLinks) error {
	return nil
}
func (s *compactHandoffStore) RenameTodoSpace(context.Context, string, string, string, db.KeptLinks) (bool, error) {
	return false, nil
}
func (s *compactHandoffStore) LinkTodoAgentWithSource(context.Context, string, string, string, string, string, string, string, string, string, time.Time, ...*db.TodoRun) ([]string, error) {
	return nil, nil
}
func (s *compactHandoffStore) LinkTodoAgentOfDoneTask(context.Context, string, string, string, string, string, string, string, string, string, time.Time, ...*db.TodoRun) ([]string, error) {
	return nil, nil
}
func (s *compactHandoffStore) AutoLinkUnlinkedTodoAgent(context.Context, string, string, string, string, string, string, string, string, string, time.Time, *db.TodoRun) (bool, []string, error) {
	return false, nil, nil
}
func (s *compactHandoffStore) UnlinkTodoAgent(context.Context, string, string, string) error {
	return nil
}
func (s *compactHandoffStore) UpdateTodoAgentSnapshot(context.Context, string, string, string, string) error {
	return nil
}
func (s *compactHandoffStore) CommitTodoAnswer(context.Context, string, []db.TodoDecisionRow, map[string]any, time.Time) (*db.TodoRow, []db.TodoDecisionRow, error) {
	return nil, nil, nil
}
func (s *compactHandoffStore) SetTodoDecisionSupersedes(context.Context, string, string, string, time.Time) (*db.TodoDecisionRow, time.Time, error) {
	return nil, time.Time{}, nil
}
func (s *compactHandoffStore) ReportConcern(context.Context, db.TodoDecisionRow, string) (*db.TodoRow, bool, error) {
	return nil, false, nil
}
func (s *compactHandoffStore) ListTodoThreads(context.Context) (map[string]db.TodoThread, error) {
	return nil, nil
}
func (s *compactHandoffStore) SetTodoThread(context.Context, string, db.TodoThread, time.Time) error {
	return nil
}
func (s *compactHandoffStore) ClearTodoThread(context.Context, string, time.Time) (bool, error) {
	return false, nil
}
func (s *compactHandoffStore) SetTodoExternalRun(context.Context, string, assistantwire.TodoExternalRun, time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (s *compactHandoffStore) CompareAndSetTodoExternalRun(context.Context, string, db.TodoExternalRunReview, time.Time, *db.TodoExternalRunFollowUp) (*db.TodoRow, error) {
	return nil, nil
}
func (s *compactHandoffStore) GetTodo(context.Context, string) (*db.TodoRow, error) { return nil, nil }
func (s *compactHandoffStore) ClearTodoExternalRun(context.Context, string, time.Time) (*db.TodoRow, error) {
	return nil, nil
}
func (s *compactHandoffStore) ListTodoSources(context.Context) (map[string]db.TodoSource, error) {
	return nil, nil
}
func (s *compactHandoffStore) SetTodoSource(context.Context, string, db.TodoSource) error {
	return nil
}
func (s *compactHandoffStore) StopTodoSourceReport(context.Context, string, time.Time) (bool, error) {
	return false, nil
}
func (s *compactHandoffStore) PlanTodoSourceReport(context.Context, string, string, time.Time, bool, *time.Time) (bool, error) {
	return false, nil
}
func (s *compactHandoffStore) ClaimTodoSourceReport(context.Context, string, time.Time, int) (int, string, bool, bool, error) {
	return 0, "", false, false, nil
}
func (s *compactHandoffStore) ReleaseTodoSourceReport(context.Context, string) error { return nil }
func (s *compactHandoffStore) ClearTodoSourcePlan(context.Context, string) (bool, error) {
	return false, nil
}

type compactHandoffHub struct {
	*fleetTestHub
	mu          sync.Mutex
	onAgentSend func(params map[string]any) (any, error)
	agentSends  []map[string]any
	convNotices []string
	noticeCh    chan string
}

func (h *compactHandoffHub) DeviceCall(ctx context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	if call.Method == assistant.DeviceSessionSend || call.Method == assistant.DeviceSessionSendOnce || call.Method == assistant.DeviceAssistantSend {
		var p map[string]any
		_ = json.Unmarshal(call.Params, &p)
		if call.Device == "server" {
			text, _ := p["text"].(string)
			h.mu.Lock()
			h.convNotices = append(h.convNotices, text)
			h.mu.Unlock()
			if h.noticeCh != nil {
				select {
				case h.noticeCh <- text:
				default:
				}
			}
			return json.RawMessage(`{"ok":true}`), nil
		}
		h.mu.Lock()
		h.agentSends = append(h.agentSends, p)
		fn := h.onAgentSend
		h.mu.Unlock()
		if fn != nil {
			out, err := fn(p)
			if err != nil {
				return nil, err
			}
			raw, mErr := json.Marshal(out)
			return raw, mErr
		}
		return json.RawMessage(`{"ok":true}`), nil
	}
	return h.fleetTestHub.DeviceCall(ctx, call)
}

func (h *compactHandoffHub) notices() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.convNotices)
}

func (h *compactHandoffHub) sends() []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.agentSends)
}

type handoffHarness struct {
	t         *testing.T
	s         *assistant.Service
	hub       *compactHandoffHub
	store     *compactHandoffStore
	originID  string
	receiveID string
}

func newCompactHandoffHarness(t *testing.T) *handoffHarness {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	agentTasks := true
	store := newCompactHandoffStore(now)
	if err := store.PutSetting(ctx, "assistant", assistant.Settings{
		MachineID: "server", Main: "owner-main", AgentTasks: &agentTasks,
	}); err != nil {
		t.Fatal(err)
	}
	baseHub := newFleetTestHub(false,
		assistant.Device{ID: "server", Name: "server", Online: true, Reachable: true},
		assistant.Device{ID: "box", Name: "box", Online: true, Reachable: true},
	)
	baseHub.whole = map[string]bool{"server": true, "box": true}
	hub := &compactHandoffHub{fleetTestHub: baseHub, noticeCh: make(chan string, 32)}
	hub.mu.Lock()
	hub.sessions["server"] = []proto.Session{{
		SessionID: "owner-main", MachineID: "server", Assistant: true,
		Status: proto.StatusIdle, State: proto.StateIdle, UpdatedAt: now,
	}}
	hub.sessions["box"] = []proto.Session{
		{
			SessionID: "origin-a", MachineID: "box", Cwd: "/code/app", Agent: "codex",
			Status: proto.StatusDone, State: proto.StateIdle, UpdatedAt: now,
		},
		{
			SessionID: "receiver", MachineID: "box", Cwd: "/code/app", Agent: "claude",
			Status: proto.StatusWorking, State: proto.StateWorking, UpdatedAt: now,
			ContextTokens: 190_000, ContextWindow: 200_000,
		},
	}
	hub.mu.Unlock()

	s := assistant.New(assistant.Options{
		Hub: hub, Store: func() assistant.Store { return store },
		Devices: &fleetTestDevices{hub: baseHub}, Logf: t.Logf,
	})
	t.Cleanup(s.Close)
	return &handoffHarness{
		t: t, s: s, hub: hub, store: store, originID: "todo_origin", receiveID: "todo_receive",
	}
}

type todoSupervisionView struct {
	Supervision struct {
		State   string `json:"state"`
		Reviews []struct {
			Verdict string `json:"verdict"`
			Handoff *struct {
				ID     string `json:"id"`
				Result string `json:"result"`
				Detail string `json:"detail"`
			} `json:"handoff"`
		} `json:"reviews"`
	} `json:"supervision"`
}

func (h *handoffHarness) getOrigin() todoSupervisionView {
	h.t.Helper()
	rec := assistantHTTPRequest(h.t, h.s, http.MethodGet, "/api/v1/todos/"+h.originID, "", "full", "")
	if rec.Code != http.StatusOK {
		h.t.Fatalf("GET todo = %d: %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Todo todoSupervisionView `json:"todo"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		h.t.Fatalf("decode todo: %v (%s)", err, rec.Body.String())
	}
	return out.Todo
}

func (h *handoffHarness) sendHandoff(head string) (string, bool) {
	h.t.Helper()
	raw, _ := json.Marshal(map[string]any{
		"machine":    "box",
		"session_id": "receiver",
		"text":       "Please verify the change.",
		"handoff": map[string]any{
			"todo_id":           h.originID,
			"receiving_todo_id": h.receiveID,
			"head":              head,
			"check":             "Run verification",
			"until":             "2h",
		},
	})
	res := h.s.Tool(context.Background(), assistant.ToolCall{
		Name: "agent_send", MachineID: "server", SessionID: "owner-main", Arguments: raw,
	})
	return toolText(res), res.IsError
}

func (h *handoffHarness) reportResult(receiptJSON, kind string) (string, bool) {
	h.t.Helper()
	req, _ := json.Marshal(map[string]any{
		"name":       "report_to_supervisor",
		"session_id": "receiver",
		"assistant":  false,
		"args":       json.RawMessage(`{"kind":"` + kind + `","text":"Verification finished.","evidence":["4 passed"],"handoff_receipt":` + receiptJSON + `}`),
	})
	reply, handled, err := h.s.NodeRequest(context.Background(), "box", "mcp.call", req)
	if err != nil || !handled {
		h.t.Fatalf("NodeRequest(report_to_supervisor): handled=%v err=%v", handled, err)
	}
	res := reply.(proto.ToolResult)
	return toolText(res), res.IsError
}

func extractHandoffReceipt(t *testing.T, sentText, originID string) string {
	t.Helper()
	for _, line := range strings.Split(sentText, "\n") {
		var m map[string]any
		if strings.HasPrefix(line, "{") && json.Unmarshal([]byte(line), &m) == nil && m["todo_id"] == originID {
			return line
		}
	}
	t.Fatalf("missing handoff receipt JSON for %s in:\n%s", originID, sentText)
	return ""
}

func waitForNotice(t *testing.T, hub *compactHandoffHub, what, substr string) {
	t.Helper()
	for _, n := range hub.notices() {
		if strings.Contains(n, substr) {
			return
		}
	}
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case n := <-hub.noticeCh:
			if strings.Contains(n, substr) {
				return
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for %s; notices=%v", what, hub.notices())
		}
	}
}

func TestDeferredHandoffPreservesLedgerAndReconcilesDeliveryOutcome(t *testing.T) {
	head := strings.Repeat("a", 40)

	t.Run("queued behind turn records parked handoff and accepts report", func(t *testing.T) {
		h := newCompactHandoffHarness(t)
		h.hub.mu.Lock()
		h.hub.onAgentSend = func(map[string]any) (any, error) {
			return map[string]any{"ok": true, "queued": true}, nil
		}
		h.hub.mu.Unlock()

		out, isErr := h.sendHandoff(head)
		if isErr || !strings.Contains(out, "Handoff ") || !strings.Contains(out, "queued") {
			t.Fatalf("sendHandoff(queued) = (%q, isErr=%v)", out, isErr)
		}
		origin := h.getOrigin()
		if origin.Supervision.State != "parked" || len(origin.Supervision.Reviews) == 0 || origin.Supervision.Reviews[0].Handoff == nil {
			t.Fatalf("origin not parked with handoff ledger: %+v", origin)
		}

		sends := h.hub.sends()
		if len(sends) != 1 {
			t.Fatalf("expected single agent send, got %d", len(sends))
		}
		receipt := extractHandoffReceipt(t, sends[0]["text"].(string), h.originID)
		if repOut, repErr := h.reportResult(receipt, "done"); repErr {
			t.Fatalf("report_to_supervisor rejected valid queued handoff: %s", repOut)
		}
		after := h.getOrigin()
		if after.Supervision.State != "pending_review" || after.Supervision.Reviews[0].Handoff.Result != "received" {
			t.Fatalf("origin after report = %+v", after)
		}
	})

	t.Run("compact_after_turn success keeps parked handoff and accepts report", func(t *testing.T) {
		h := newCompactHandoffHarness(t)
		h.hub.mu.Lock()
		h.hub.onAgentSend = func(map[string]any) (any, error) {
			return map[string]any{"ok": true, "queued": true, "compact_after_turn": true}, nil
		}
		h.hub.mu.Unlock()

		out, isErr := h.sendHandoff(head)
		if isErr || !strings.Contains(out, "Handoff ") || !strings.Contains(out, "compact after the turn") {
			t.Fatalf("sendHandoff(compact_after_turn) = (%q, isErr=%v)", out, isErr)
		}
		sends := h.hub.sends()
		msgID, _ := sends[0]["client_msg_id"].(string)
		receipt := extractHandoffReceipt(t, sends[0]["text"].(string), h.originID)

		okRaw, _ := json.Marshal(nodeproto.CompactDeliveryEvent{
			SessionID: "receiver", ClientMsgID: nodeproto.CompactClientMsgID(msgID), Delivered: true,
		})
		h.s.NodeEvent("box", nodeproto.EventCompactDelivery, okRaw)

		if repOut, repErr := h.reportResult(receipt, "done"); repErr {
			t.Fatalf("report_to_supervisor rejected delivered compact_after_turn handoff: %s", repOut)
		}
		after := h.getOrigin()
		if after.Supervision.State != "pending_review" || after.Supervision.Reviews[0].Handoff.Result != "received" {
			t.Fatalf("origin after report = %+v", after)
		}
	})

	t.Run("compact_after_turn failure reconciles parked handoff even if receiver stopped", func(t *testing.T) {
		h := newCompactHandoffHarness(t)
		h.hub.mu.Lock()
		h.hub.onAgentSend = func(map[string]any) (any, error) {
			return map[string]any{"ok": true, "queued": true, "compact_after_turn": true}, nil
		}
		h.hub.mu.Unlock()

		if out, isErr := h.sendHandoff(head); isErr {
			t.Fatalf("sendHandoff failed: %s", out)
		}
		msgID, _ := h.hub.sends()[0]["client_msg_id"].(string)

		// Even if receiver dropped from the machine list before delivery failed,
		// EventCompactDelivery(delivered=false) must unpark origin with failure.
		h.hub.fleetTestHub.mu.Lock()
		h.hub.fleetTestHub.sessions["box"] = h.hub.fleetTestHub.sessions["box"][:1]
		h.hub.fleetTestHub.mu.Unlock()

		failRaw, _ := json.Marshal(nodeproto.CompactDeliveryEvent{
			SessionID:   "receiver",
			ClientMsgID: nodeproto.CompactClientMsgID(msgID),
			Delivered:   false,
			Error:       "no compaction record within 10m0s",
		})
		h.s.NodeEvent("box", nodeproto.EventCompactDelivery, failRaw)

		after := h.getOrigin()
		if after.Supervision.State != "pending_review" || len(after.Supervision.Reviews) == 0 || after.Supervision.Reviews[0].Handoff == nil {
			t.Fatalf("origin not reconciled to pending_review on delivery failure: %+v", after)
		}
		hd := after.Supervision.Reviews[0].Handoff
		if hd.Result != "failed" || !strings.Contains(hd.Detail, "no compaction record within 10m0s") {
			t.Fatalf("unexpected handoff outcome: %+v", hd)
		}
		waitForNotice(t, h.hub, "supervisor notified of handoff delivery failure", "no compaction record within 10m0s")
	})

	t.Run("compact_after_turn early failure before sendTaskHandoff returns still reconciles", func(t *testing.T) {
		h := newCompactHandoffHarness(t)
		h.hub.mu.Lock()
		h.hub.onAgentSend = func(p map[string]any) (any, error) {
			msgID, _ := p["client_msg_id"].(string)
			failRaw, _ := json.Marshal(nodeproto.CompactDeliveryEvent{
				SessionID:   "receiver",
				ClientMsgID: nodeproto.CompactClientMsgID(msgID),
				Delivered:   false,
				Error:       "the agent stopped before its turn ended",
			})
			h.s.NodeEvent("box", nodeproto.EventCompactDelivery, failRaw)
			return map[string]any{"ok": true, "queued": true, "compact_after_turn": true}, nil
		}
		h.hub.mu.Unlock()

		if out, isErr := h.sendHandoff(head); isErr {
			t.Fatalf("sendHandoff failed: %s", out)
		}
		after := h.getOrigin()
		if after.Supervision.State != "pending_review" || after.Supervision.Reviews[0].Handoff.Result != "failed" ||
			!strings.Contains(after.Supervision.Reviews[0].Handoff.Detail, "stopped before its turn ended") {
			t.Fatalf("early failure was not reconciled onto parked handoff: %+v", after)
		}
	})

	t.Run("unacknowledged reply without ok=true still refuses and does not park", func(t *testing.T) {
		h := newCompactHandoffHarness(t)
		h.hub.mu.Lock()
		h.hub.onAgentSend = func(map[string]any) (any, error) {
			return map[string]any{"queued": true}, nil
		}
		h.hub.mu.Unlock()

		if out, isErr := h.sendHandoff(head); !isErr {
			t.Fatalf("expected unacknowledged reply to fail, got: %s", out)
		}
		origin := h.getOrigin()
		if origin.Supervision.State == "parked" || len(origin.Supervision.Reviews) != 0 {
			t.Fatalf("unacknowledged send must not park handoff: %+v", origin)
		}
	})
}

func TestCompactDeliveryFailureWakesSupervisor(t *testing.T) {
	h := newCompactHandoffHarness(t)

	// Send EventCompactDelivery(delivered=false) on the receiving task and
	// verify the supervisor receives the failure notification immediately.
	failRaw, _ := json.Marshal(nodeproto.CompactDeliveryEvent{
		SessionID:   "receiver",
		ClientMsgID: "m-fail",
		Delivered:   false,
		Error:       "no compaction record within 10m0s",
	})
	h.s.NodeEvent("box", nodeproto.EventCompactDelivery, failRaw)
	waitForNotice(t, h.hub, "supervisor woken on compact delivery failure event", "no compaction record within 10m0s")
}
