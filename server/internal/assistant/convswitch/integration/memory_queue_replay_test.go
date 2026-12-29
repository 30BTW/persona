package integration_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type memoryQueueReplayStore struct {
	*switchHealthMemStore
	todoMu       sync.Mutex
	todoRows     map[string]db.TodoStateRow
	todoErr      map[string]error
	plans        map[string]db.TaskPlanRow
	feeds        []db.FeedRow
	receiptHash  map[[3]string][sha256.Size]byte
	pendingHO    map[string]json.RawMessage
	lastEnqueued json.RawMessage
	enqueuedCh   chan struct{}
}

func newMemoryQueueReplayStore() *memoryQueueReplayStore {
	return &memoryQueueReplayStore{
		switchHealthMemStore: newSwitchHealthMemStore(),
		todoRows:             map[string]db.TodoStateRow{},
		todoErr:              map[string]error{},
		plans:                map[string]db.TaskPlanRow{},
		receiptHash:          map[[3]string][sha256.Size]byte{},
		pendingHO:            map[string]json.RawMessage{},
		enqueuedCh:           make(chan struct{}, 16),
	}
}

func (s *memoryQueueReplayStore) setTodoOpen(id string) {
	s.todoMu.Lock()
	defer s.todoMu.Unlock()
	delete(s.todoErr, id)
	s.todoRows[id] = db.TodoStateRow{
		State: db.TodoStateRecord{Lifecycle: "open"},
	}
}

func (s *memoryQueueReplayStore) setTodoClosed(id string) {
	s.todoMu.Lock()
	defer s.todoMu.Unlock()
	delete(s.todoErr, id)
	s.todoRows[id] = db.TodoStateRow{
		State: db.TodoStateRecord{Lifecycle: "closed"},
	}
}

func (s *memoryQueueReplayStore) setTodoUnknownError(id string, err error) {
	s.todoMu.Lock()
	defer s.todoMu.Unlock()
	delete(s.todoRows, id)
	s.todoErr[id] = err
}

func (s *memoryQueueReplayStore) ReadTodoState(_ context.Context, id string) (db.TodoStateRow, error) {
	s.todoMu.Lock()
	defer s.todoMu.Unlock()
	if err := s.todoErr[id]; err != nil {
		return db.TodoStateRow{}, err
	}
	return s.todoRows[id], nil
}

func (s *memoryQueueReplayStore) ConversationInputReceipt(_ context.Context, machine, sid, clientID string, body json.RawMessage) (string, error) {
	s.swMu.Lock()
	defer s.swMu.Unlock()
	key := [3]string{machine, sid, clientID}
	seen := s.receipts[key]
	if seen == "" {
		return "", nil
	}
	sum := sha256.Sum256(body)
	if old, ok := s.receiptHash[key]; ok && !bytes.Equal(old[:], sum[:]) {
		return "", db.ErrMessageIdentityReused
	}
	return seen, nil
}

func (s *memoryQueueReplayStore) EnqueueConversationInput(ctx context.Context, machine, sid, clientID string, epoch int64, payload json.RawMessage) error {
	s.swMu.Lock()
	key := [3]string{machine, sid, clientID}
	first := s.receipts[key] == ""
	if first {
		s.lastEnqueued = append(json.RawMessage(nil), payload...)
	}
	s.swMu.Unlock()
	err := s.switchHealthMemStore.EnqueueConversationInput(ctx, machine, sid, clientID, epoch, payload)
	if err == nil && first {
		select {
		case s.enqueuedCh <- struct{}{}:
		default:
		}
	}
	return err
}

func (s *memoryQueueReplayStore) recordReceiptBody(machine, sid, clientID string, body json.RawMessage) {
	s.swMu.Lock()
	defer s.swMu.Unlock()
	s.receiptHash[[3]string{machine, sid, clientID}] = sha256.Sum256(body)
}

func (s *memoryQueueReplayStore) ConversationPendingHandoff(_ context.Context, _, _, segID string) (json.RawMessage, error) {
	s.todoMu.Lock()
	defer s.todoMu.Unlock()
	return append(json.RawMessage(nil), s.pendingHO[segID]...), nil
}

func (s *memoryQueueReplayStore) CreateTaskPlan(_ context.Context, row db.TaskPlanRow) error {
	s.todoMu.Lock()
	defer s.todoMu.Unlock()
	row.Tasks = append(json.RawMessage(nil), row.Tasks...)
	s.plans[row.ID] = row
	return nil
}

func (s *memoryQueueReplayStore) TaskPlan(_ context.Context, id string) (*db.TaskPlanRow, error) {
	s.todoMu.Lock()
	defer s.todoMu.Unlock()
	row, ok := s.plans[id]
	if !ok {
		return nil, nil
	}
	row.Tasks = append(json.RawMessage(nil), row.Tasks...)
	return &row, nil
}

func (s *memoryQueueReplayStore) TaskPlansByID(_ context.Context, ids []string) ([]db.TaskPlanRow, error) {
	s.todoMu.Lock()
	defer s.todoMu.Unlock()
	out := make([]db.TaskPlanRow, 0, len(ids))
	for _, id := range ids {
		if row, ok := s.plans[id]; ok {
			row.Tasks = append(json.RawMessage(nil), row.Tasks...)
			out = append(out, row)
		}
	}
	return out, nil
}

func (s *memoryQueueReplayStore) TaskPlans(_ context.Context, state string) ([]db.TaskPlanRow, error) {
	s.todoMu.Lock()
	defer s.todoMu.Unlock()
	var out []db.TaskPlanRow
	for _, row := range s.plans {
		if state == "" || row.State == state {
			row.Tasks = append(json.RawMessage(nil), row.Tasks...)
			out = append(out, row)
		}
	}
	return out, nil
}

func (s *memoryQueueReplayStore) UpdateTaskPlan(_ context.Context, id, from, to string, tasks json.RawMessage, at time.Time) (bool, error) {
	s.todoMu.Lock()
	defer s.todoMu.Unlock()
	row, ok := s.plans[id]
	if !ok || (from != "" && row.State != from) {
		return false, nil
	}
	row.State = to
	row.Tasks = append(json.RawMessage(nil), tasks...)
	row.UpdatedAt = at
	s.plans[id] = row
	return true, nil
}

func (s *memoryQueueReplayStore) AppendFeed(_ context.Context, row db.FeedRow) error {
	s.todoMu.Lock()
	defer s.todoMu.Unlock()
	row.Body = append(json.RawMessage(nil), row.Body...)
	s.feeds = append(s.feeds, row)
	return nil
}

func (s *memoryQueueReplayStore) Feed(_ context.Context, conv string, _ time.Time, _ int) ([]db.FeedRow, error) {
	s.todoMu.Lock()
	defer s.todoMu.Unlock()
	var out []db.FeedRow
	for _, f := range s.feeds {
		if conv == "" || f.Conversation == conv {
			out = append(out, f)
		}
	}
	return out, nil
}

func (s *memoryQueueReplayStore) FeedItem(_ context.Context, id string) (*db.FeedRow, error) {
	s.todoMu.Lock()
	defer s.todoMu.Unlock()
	for _, f := range s.feeds {
		if f.ID == id {
			cp := f
			return &cp, nil
		}
	}
	return nil, nil
}

func (s *memoryQueueReplayStore) MarkFeedSent(_ context.Context, _ string, _ string, _ time.Time, _ json.RawMessage) ([]db.FeedRow, error) {
	return nil, nil
}

func (s *memoryQueueReplayStore) FeedByRef(_ context.Context, _ string, _ []string, _ int) ([]db.FeedRow, error) {
	return nil, nil
}

// receiptRecordingStore captures the canonical receipt identity passed to
// ConversationInputReceipt on the first miss, mirroring Postgres payload_hash.
type receiptRecordingStore struct {
	*memoryQueueReplayStore
	pendingHash map[[3]string][sha256.Size]byte
}

func newReceiptRecordingStore() *receiptRecordingStore {
	return &receiptRecordingStore{
		memoryQueueReplayStore: newMemoryQueueReplayStore(),
		pendingHash:            map[[3]string][sha256.Size]byte{},
	}
}

func (s *receiptRecordingStore) ConversationInputReceipt(ctx context.Context, machine, sid, clientID string, body json.RawMessage) (string, error) {
	seen, err := s.memoryQueueReplayStore.ConversationInputReceipt(ctx, machine, sid, clientID, body)
	if err == nil && seen == "" {
		s.swMu.Lock()
		s.pendingHash[[3]string{machine, sid, clientID}] = sha256.Sum256(body)
		s.swMu.Unlock()
	}
	return seen, err
}

func (s *receiptRecordingStore) EnqueueConversationInput(ctx context.Context, machine, sid, clientID string, epoch int64, payload json.RawMessage) error {
	s.swMu.Lock()
	key := [3]string{machine, sid, clientID}
	if s.receipts[key] == "" {
		if h, ok := s.pendingHash[key]; ok {
			s.receiptHash[key] = h
		} else {
			s.receiptHash[key] = sha256.Sum256(payload)
		}
	}
	s.swMu.Unlock()
	return s.memoryQueueReplayStore.EnqueueConversationInput(ctx, machine, sid, clientID, epoch, payload)
}

func todoBoundEntry(id, text, ref string) proto.AssistantEntry {
	return proto.AssistantEntry{
		ID:   proto.AssistantEntryID(memoryapp.ExtensionEntryIDPrefix + id),
		Text: text,
		When: &proto.AssistantEntryWhen{
			Mode: "limited",
			End: &proto.AssistantEntryWhenEnd{
				Event: "todo_closed",
				Ref:   ref,
			},
		},
	}
}

func plainMemoryEntry(id, text string) proto.AssistantEntry {
	return proto.AssistantEntry{
		ID:   proto.AssistantEntryID(memoryapp.ExtensionEntryIDPrefix + id),
		Text: text,
	}
}

func newMemoryQueueConversation(phase string) *db.LogicalConversation {
	return &db.LogicalConversation{
		MachineID: "server",
		SessionID: "chat",
		Epoch:     1,
		Segments: []logwire.Segment{
			makeTestSegment("seg-1", 1, "server", "chat", "claude", "claude", "", "", "h1", "active"),
		},
		Switch: &db.ConversationSwitch{
			OperationID:   "op-mem-queue",
			ExpectedEpoch: 1,
			SourceSegment: "seg-1",
			Phase:         phase,
			Request:       json.RawMessage(`{"launcher":"codex"}`),
			CreatedAt:     time.Now(),
		},
	}
}

func TestQueuedMemoryReceiptStableAcrossTodoStateChanges(t *testing.T) {
	ctx := t.Context()
	st := newReceiptRecordingStore()
	st.putConv(newMemoryQueueConversation("preparing"))
	hub := newSwitchHealthTestHub(proto.LauncherCheck{OK: true})
	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
	})

	todoEntry := todoBoundEntry("mem-todo-1", "bound to todo-1 only", "todo-1")
	plainEntry := plainMemoryEntry("mem-plain-1", "always valid rule")
	lookup := memoryapp.TodoStateLookup(st, func(context.Context) *time.Location { return time.UTC })

	st.setTodoOpen("todo-1")
	d1 := memoryapp.NewDispatch([]proto.AssistantEntry{todoEntry, plainEntry}, nil, "English", nil).WithTodoState(lookup)
	send := func(d *memoryapp.Dispatch, prefix, clientID string) (map[string]any, error) {
		var reply map[string]any
		callCtx := ctx
		text := prefix
		if d != nil {
			callCtx = d.Bind(ctx)
			text = prefix + "\n\n" + d.Slot()
		}
		err := svc.Call(callCtx, "server", assistant.DeviceSessionSend, map[string]any{
			"session_id":    "chat",
			"client_msg_id": clientID,
			"text":          text,
		}, &reply)
		return reply, err
	}

	reply, err := send(d1, "deliver task prompt", "msg-todo-receipt-1")
	if err != nil {
		t.Fatalf("initial enqueue failed: %v", err)
	}
	if queued, _ := reply["queued"].(bool); !queued {
		t.Fatalf("expected queued reply, got %+v", reply)
	}

	// Retry same client_msg_id after to-do closes, using the same Dispatch.
	st.setTodoClosed("todo-1")
	reply, err = send(d1, "deliver task prompt", "msg-todo-receipt-1")
	if err != nil {
		t.Fatalf("retry after to-do closed must not fail with message_identity_reused: %v", err)
	}
	if dup, _ := reply["duplicate"].(bool); !dup {
		t.Fatalf("expected duplicate reply after close, got %+v", reply)
	}

	// Retry same client_msg_id after to-do becomes unknown, with a fresh Dispatch (new random slot).
	st.setTodoUnknownError("todo-1", errors.New("transient store read failure"))
	d2 := memoryapp.NewDispatch([]proto.AssistantEntry{todoEntry, plainEntry}, nil, "English", nil).WithTodoState(lookup)
	reply, err = send(d2, "deliver task prompt", "msg-todo-receipt-1")
	if err != nil {
		t.Fatalf("retry with fresh dispatch while unknown failed: %v", err)
	}
	if dup, _ := reply["duplicate"].(bool); !dup {
		t.Fatalf("expected duplicate reply while unknown, got %+v", reply)
	}

	// Retry same client_msg_id after fresh handoff drops the closed to-do entry completely (slot == "").
	d3 := memoryapp.NewDispatch([]proto.AssistantEntry{plainEntry}, nil, "English", nil).WithTodoState(lookup)
	reply, err = send(d3, "deliver task prompt", "msg-todo-receipt-1")
	if err != nil {
		t.Fatalf("retry with plain-only dispatch after close failed: %v", err)
	}
	if dup, _ := reply["duplicate"].(bool); !dup {
		t.Fatalf("expected duplicate reply for plain-only dispatch, got %+v", reply)
	}

	// Genuine identity reuse with different task text must still fail with message_identity_reused.
	_, err = send(d1, "different task prompt", "msg-todo-receipt-1")
	var re *rpc.Error
	if !errors.As(err, &re) || re.Code != "message_identity_reused" {
		t.Fatalf("different text with same client_msg_id = %v, want message_identity_reused", err)
	}
}

func TestQueuedMemoryReceiptStableWhenAllMemoryDisappears(t *testing.T) {
	ctx := t.Context()
	cases := []struct {
		name      string
		withSlot  func(slot string) string
		noMemory  string
		different string
	}{
		{
			name:      "trailing_memory_block",
			withSlot:  func(slot string) string { return "deliver task prompt\n\n" + slot },
			noMemory:  "deliver task prompt",
			different: "deliver different prompt",
		},
		{
			name:      "middle_memory_block_before_rules",
			withSlot:  func(slot string) string { return "deliver task prompt\n\n" + slot + "\n\nframework instructions" },
			noMemory:  "deliver task prompt\n\nframework instructions",
			different: "deliver different prompt\n\nframework instructions",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st := newReceiptRecordingStore()
			st.putConv(newMemoryQueueConversation("preparing"))
			hub := newSwitchHealthTestHub(proto.LauncherCheck{OK: true})
			svc := assistant.New(assistant.Options{
				Hub:     hub,
				Store:   func() assistant.Store { return st },
				Modules: []modapi.Module{},
			})

			todoEntry := todoBoundEntry("mem-todo-only", "only todo bound memory", "todo-only")
			lookup := memoryapp.TodoStateLookup(st, func(context.Context) *time.Location { return time.UTC })

			send := func(d *memoryapp.Dispatch, text, clientID string) (map[string]any, error) {
				var reply map[string]any
				callCtx := ctx
				if d != nil {
					callCtx = d.Bind(ctx)
				}
				err := svc.Call(callCtx, "server", assistant.DeviceSessionSend, map[string]any{
					"session_id":    "chat",
					"client_msg_id": clientID,
					"text":          text,
				}, &reply)
				return reply, err
			}

			// Initial enqueue carries only to-do-bound memory with "\n\n" + slot.
			st.setTodoOpen("todo-only")
			d1 := memoryapp.NewDispatch([]proto.AssistantEntry{todoEntry}, nil, "English", nil).WithTodoState(lookup)
			reply, err := send(d1, tc.withSlot(d1.Slot()), "msg-all-disappear-"+tc.name)
			if err != nil {
				t.Fatalf("initial enqueue failed: %v", err)
			}
			if queued, _ := reply["queued"].(bool); !queued {
				t.Fatalf("expected queued reply, got %+v", reply)
			}

			// Retry same client_msg_id when the entire memory dispatch disappears (no dispatch, no "\n\n" + slot).
			reply, err = send(nil, tc.noMemory, "msg-all-disappear-"+tc.name)
			if err != nil {
				t.Fatalf("retry when all memory disappears must not fail with message_identity_reused: %v", err)
			}
			if dup, _ := reply["duplicate"].(bool); !dup {
				t.Fatalf("expected duplicate reply when dispatch disappears, got %+v", reply)
			}

			// Reverse order: initial enqueue without dispatch, retry with todo-only dispatch.
			reply, err = send(nil, tc.noMemory, "msg-all-reappear-"+tc.name)
			if err != nil {
				t.Fatalf("initial no-memory enqueue failed: %v", err)
			}
			if queued, _ := reply["queued"].(bool); !queued {
				t.Fatalf("expected queued reply, got %+v", reply)
			}
			d2 := memoryapp.NewDispatch([]proto.AssistantEntry{todoEntry}, nil, "English", nil).WithTodoState(lookup)
			reply, err = send(d2, tc.withSlot(d2.Slot()), "msg-all-reappear-"+tc.name)
			if err != nil {
				t.Fatalf("retry when todo-only dispatch appears must not fail with message_identity_reused: %v", err)
			}
			if dup, _ := reply["duplicate"].(bool); !dup {
				t.Fatalf("expected duplicate reply when dispatch appears, got %+v", reply)
			}

			// Genuine identity reuse with different task text must still fail.
			_, err = send(nil, tc.different, "msg-all-disappear-"+tc.name)
			var re *rpc.Error
			if !errors.As(err, &re) || re.Code != "message_identity_reused" {
				t.Fatalf("different text with same client_msg_id = %v, want message_identity_reused", err)
			}
		})
	}
}

type realHandoffMemoryExt struct {
	assistant.ExtensionTools
	mu    sync.Mutex
	gen   uint64
	reads []extmgr.MemorySourceRead
}

func (f *realHandoffMemoryExt) MemorySourceReads(_ context.Context, _ extmgr.MemoryReadBounds) []extmgr.MemorySourceRead {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]extmgr.MemorySourceRead, len(f.reads))
	copy(out, f.reads)
	return out
}

func (f *realHandoffMemoryExt) MemorySourcesGeneration() uint64 {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gen
}

type realHandoffReplayHub struct {
	*switchHealthTestHub
	startDeferred bool
	startedCh     chan map[string]any
}

func newRealHandoffReplayHub(startDeferred bool) *realHandoffReplayHub {
	base := newSwitchHealthTestHub(proto.LauncherCheck{OK: true}, "conv1", "chat")
	base.handoffTestHub.launchers = []proto.Launcher{
		{Name: "claude", Source: "builtin", Agent: "claude", Assistant: true, SupervisionPolicy: true},
		{Name: "codex", Source: "builtin", Agent: "codex", Assistant: true, SupervisionPolicy: true},
		{Name: "agy", Source: proto.HostAgy, Agent: "agy", BuiltinCompanion: true, Assistant: true, SupervisionPolicy: true},
	}
	return &realHandoffReplayHub{
		switchHealthTestHub: base,
		startDeferred:       startDeferred,
		startedCh:           make(chan map[string]any, 8),
	}
}

func (h *realHandoffReplayHub) Hello(ctx context.Context) (assistant.Hello, error) {
	hello, err := h.switchHealthTestHub.Hello(ctx)
	hello.Locale = "en-US"
	hello.Assistant.MachineID = "server"
	hello.Assistant.Machines = []string{"server"}
	hello.Assistant.Launcher = "claude"
	return hello, err
}

func (h *realHandoffReplayHub) DeviceCall(ctx context.Context, p assistant.DeviceCall) (json.RawMessage, error) {
	switch p.Method {
	case assistant.DeviceDevicesList:
		return json.Marshal(map[string]any{
			"devices": []assistantwire.Device{{
				ID: "server", Name: "Server", Online: true, Reachable: true,
			}},
		})
	case assistant.DeviceSessionStart:
		var req map[string]any
		_ = json.Unmarshal(p.Params, &req)
		select {
		case h.startedCh <- req:
		default:
		}
		sid := "imm-worker-1"
		starting := false
		agent := "claude"
		if h.startDeferred {
			sid = "chat"
			starting = true
			agent = "agy"
		}
		sess := proto.Session{
			MachineID: p.Device,
			SessionID: sid,
			Agent:     agent,
			Launcher:  agent,
			Starting:  starting,
			Status:    proto.StatusIdle,
		}
		h.mu.Lock()
		h.sessions[[2]string{p.Device, sid}] = sess
		h.mu.Unlock()
		return json.Marshal(map[string]any{"session": sess})
	}
	return h.switchHealthTestHub.DeviceCall(ctx, p)
}

func TestQueuedMemoryRealHandOffReplayLifecycle(t *testing.T) {
	const (
		todoRef      = "todo-bound-ref"
		todoMemText  = "todo-bound-handoff-rule: keep rollout canary active"
		plainMemText = "plain-handoff-rule: verify health metrics"
	)

	newRealEnv := func(t *testing.T, deferred bool, withPlain bool, standingRules bool) (*assistant.Service, *receiptRecordingStore, *realHandoffReplayHub) {
		t.Helper()
		ctx := t.Context()
		st := newReceiptRecordingStore()
		if deferred {
			st.putConv(newMemoryQueueConversation("preparing"))
		}
		hub := newRealHandoffReplayHub(deferred)
		svc := assistant.New(assistant.Options{
			Hub:     hub,
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
		})
		entries := []wire.MemoryEntry{
			{
				ID:       "handoff-todo-bound",
				Status:   "active",
				Standing: standingRules,
				Domain:   "work",
				Text:     todoMemText,
				When: &wire.MemoryWhen{
					Mode: "limited",
					End:  &wire.MemoryWhenEnd{Event: "todo_closed", Ref: todoRef},
				},
			},
		}
		if withPlain {
			entries = append(entries, wire.MemoryEntry{
				ID:       "handoff-plain",
				Status:   "active",
				Standing: standingRules,
				Domain:   "work",
				Text:     plainMemText,
			})
		}
		svc.SetExtensions(&realHandoffMemoryExt{
			gen: 1,
			reads: []extmgr.MemorySourceRead{{
				Extension: "memory-ext",
				Pages:     []wire.MemoryEntriesResult{{Tagged: true, Entries: entries}},
			}},
		})
		// Enable memory applicability (and optionally standing handoff rules) via the public settings store.
		if err := st.PutSetting(ctx, "assistant", map[string]any{
			"machine_id":              "server",
			"memory_applicability":    true,
			"memory_handoff_standing": standingRules,
		}); err != nil {
			t.Fatalf("put settings: %v", err)
		}
		return svc, st, hub
	}

	startPlanViaRealHandoff := func(t *testing.T, svc *assistant.Service, st *receiptRecordingStore, deferred bool) {
		t.Helper()
		task := map[string]any{
			"title":      "Check rollout health",
			"prompt":     "Verify rollout canary status and report back.",
			"machine":    "server",
			"cwd":        "/tmp",
			"permission": proto.ModeBypass,
			"done_when":  []string{"Rollout health verified"},
		}
		if deferred {
			task["role"] = "leader"
			task["launcher"] = "agy"
		} else {
			task["role"] = "worker"
			task["launcher"] = "claude"
		}
		args, err := json.Marshal(map[string]any{"tasks": []map[string]any{task}})
		if err != nil {
			t.Fatalf("marshal task_plan args: %v", err)
		}
		res := svc.Tool(t.Context(), assistant.ToolCall{
			Name:      "task_plan",
			MachineID: "server",
			SessionID: "conv1",
			Arguments: args,
		})
		if res.IsError {
			msg := ""
			if len(res.Content) > 0 {
				msg = res.Content[0].Text
			}
			t.Fatalf("task_plan tool failed: %s", msg)
		}
		st.todoMu.Lock()
		var planID string
		for id := range st.plans {
			planID = id
		}
		st.todoMu.Unlock()
		if planID == "" {
			t.Fatal("task_plan did not persist a plan")
		}
		startReq := httptest.NewRequest(http.MethodPost, "/api/v1/task-plans/"+planID+"/start", strings.NewReader(`{}`))
		startReq.Header.Set("Content-Type", "application/json")
		startRec := httptest.NewRecorder()
		svc.ServeHTTP(startRec, startReq)
		if startRec.Code != http.StatusOK {
			t.Fatalf("POST start plan = %d: %s", startRec.Code, startRec.Body.String())
		}
	}

	t.Run("queued_replay_via_real_handOffMemory", func(t *testing.T) {
		cases := []struct {
			name           string
			withPlain      bool
			standingRules  bool
			setEnqueue     func(*receiptRecordingStore)
			setReplay      func(*receiptRecordingStore)
			wantTodoMemory bool
		}{
			{
				name:          "unknown_at_enqueue_open_at_replay",
				withPlain:     true,
				standingRules: true,
				setEnqueue: func(st *receiptRecordingStore) {
					st.setTodoUnknownError(todoRef, errors.New("transient store read failure"))
				},
				setReplay:      func(st *receiptRecordingStore) { st.setTodoOpen(todoRef) },
				wantTodoMemory: true,
			},
			{
				name:          "facts_channel_rules_off_unknown_at_enqueue_open_at_replay",
				withPlain:     true,
				standingRules: false,
				setEnqueue: func(st *receiptRecordingStore) {
					st.setTodoUnknownError(todoRef, errors.New("transient store read failure"))
				},
				setReplay:      func(st *receiptRecordingStore) { st.setTodoOpen(todoRef) },
				wantTodoMemory: true,
			},
			{
				name:           "closed_at_enqueue_open_at_replay",
				withPlain:      true,
				standingRules:  true,
				setEnqueue:     func(st *receiptRecordingStore) { st.setTodoClosed(todoRef) },
				setReplay:      func(st *receiptRecordingStore) { st.setTodoOpen(todoRef) },
				wantTodoMemory: true,
			},
			{
				name:           "open_at_enqueue_closed_at_replay",
				withPlain:      true,
				standingRules:  true,
				setEnqueue:     func(st *receiptRecordingStore) { st.setTodoOpen(todoRef) },
				setReplay:      func(st *receiptRecordingStore) { st.setTodoClosed(todoRef) },
				wantTodoMemory: false,
			},
			{
				name:           "todo_only_open_at_enqueue_closed_at_replay",
				withPlain:      false,
				standingRules:  true,
				setEnqueue:     func(st *receiptRecordingStore) { st.setTodoOpen(todoRef) },
				setReplay:      func(st *receiptRecordingStore) { st.setTodoClosed(todoRef) },
				wantTodoMemory: false,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				ctx := t.Context()
				svc, st, hub := newRealEnv(t, true, tc.withPlain, tc.standingRules)
				tc.setEnqueue(st)

				startPlanViaRealHandoff(t, svc, st, true)

				// Wait until the deferred companion activation hits the durable queue.
				select {
				case <-st.enqueuedCh:
				case <-time.After(5 * time.Second):
					t.Fatal("timed out waiting for deferred start activation to enqueue")
				}

				// Flip to-do state before replay and release the switch so Service.Run drains the queue.
				tc.setReplay(st)
				st.mu.Lock()
				st.convs[[2]string{"server", "chat"}].Switch = nil
				st.mu.Unlock()

				runCtx, cancel := context.WithCancel(ctx)
				done := make(chan struct{})
				go func() {
					defer close(done)
					svc.Run(runCtx)
				}()
				t.Cleanup(func() {
					cancel()
					<-done
				})

				var sent recordedSend
				select {
				case sent = <-hub.sendCh:
				case <-time.After(5 * time.Second):
					t.Fatal("timed out waiting for queued handoff replay")
				}

				if gotTodo := strings.Contains(sent.Text, todoMemText); gotTodo != tc.wantTodoMemory {
					t.Fatalf("real handOffMemory replay todo memory present=%v, want %v; text=%q", gotTodo, tc.wantTodoMemory, sent.Text)
				}
				if tc.withPlain && !strings.Contains(sent.Text, plainMemText) {
					t.Fatalf("real handOffMemory replay lost plain memory: %q", sent.Text)
				}
				if !tc.withPlain && !tc.wantTodoMemory && strings.Contains(sent.Text, "\n\n\n\n") {
					t.Fatalf("real handOffMemory replay left collapsed empty-memory separator: %q", sent.Text)
				}
			})
		}
	})

	t.Run("immediate_delivery_via_real_handOffMemory_fails_closed", func(t *testing.T) {
		cases := []struct {
			name     string
			setState func(*receiptRecordingStore)
			wantTodo bool
		}{
			{
				name:     "closed_todo_hidden_on_immediate_delivery",
				setState: func(st *receiptRecordingStore) { st.setTodoClosed(todoRef) },
				wantTodo: false,
			},
			{
				name: "unknown_todo_hidden_on_immediate_delivery",
				setState: func(st *receiptRecordingStore) {
					st.setTodoUnknownError(todoRef, errors.New("transient store read failure"))
				},
				wantTodo: false,
			},
			{
				name:     "open_todo_delivered_on_immediate_delivery",
				setState: func(st *receiptRecordingStore) { st.setTodoOpen(todoRef) },
				wantTodo: true,
			},
		}

		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				svc, st, hub := newRealEnv(t, false, false, true)
				tc.setState(st)
				startPlanViaRealHandoff(t, svc, st, false)

				var req map[string]any
				select {
				case req = <-hub.startedCh:
				case <-time.After(5 * time.Second):
					t.Fatal("timed out waiting for immediate DeviceSessionStart")
				}
				prompt, _ := req["prompt"].(string)
				if gotTodo := strings.Contains(prompt, todoMemText); gotTodo != tc.wantTodo {
					t.Fatalf("immediate delivery todo memory present=%v, want %v; prompt=%q", gotTodo, tc.wantTodo, prompt)
				}
				if !tc.wantTodo && (strings.HasSuffix(prompt, "\n\n") || strings.Contains(prompt, "\n\n\n\n")) {
					t.Fatalf("immediate delivery left dangling separator after hiding todo memory: %q", prompt)
				}
			})
		}
	})
}

func TestQueuedMemoryReplayReevaluatesTodoState(t *testing.T) {
	cases := []struct {
		name           string
		setEnqueue     func(*receiptRecordingStore)
		setReplay      func(*receiptRecordingStore)
		withHandoff    bool
		wantTodoMemory bool
	}{
		{
			name: "unknown_at_enqueue_open_at_replay",
			setEnqueue: func(st *receiptRecordingStore) {
				st.setTodoUnknownError("todo-1", errors.New("transient read failure"))
			},
			setReplay:      func(st *receiptRecordingStore) { st.setTodoOpen("todo-1") },
			wantTodoMemory: true,
		},
		{
			name:           "open_at_enqueue_closed_at_replay",
			setEnqueue:     func(st *receiptRecordingStore) { st.setTodoOpen("todo-1") },
			setReplay:      func(st *receiptRecordingStore) { st.setTodoClosed("todo-1") },
			wantTodoMemory: false,
		},
		{
			name:           "open_at_enqueue_unknown_at_replay",
			setEnqueue:     func(st *receiptRecordingStore) { st.setTodoOpen("todo-1") },
			setReplay:      func(st *receiptRecordingStore) { st.setTodoUnknownError("todo-1", errors.New("store unavailable")) },
			wantTodoMemory: false,
		},
		{
			name:           "open_at_enqueue_closed_at_replay_with_handoff",
			setEnqueue:     func(st *receiptRecordingStore) { st.setTodoOpen("todo-1") },
			setReplay:      func(st *receiptRecordingStore) { st.setTodoClosed("todo-1") },
			withHandoff:    true,
			wantTodoMemory: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			st := newReceiptRecordingStore()
			st.putConv(newMemoryQueueConversation("preparing"))
			hub := newSwitchHealthTestHub(proto.LauncherCheck{OK: true})
			svc := assistant.New(assistant.Options{
				Hub:     hub,
				Store:   func() assistant.Store { return st },
				Modules: []modapi.Module{},
			})

			todoEntry := todoBoundEntry("mem-todo-1", "todo-bound-secret-note", "todo-1")
			plainEntry := plainMemoryEntry("mem-plain-1", "plain-durable-note")
			lookup := memoryapp.TodoStateLookup(st, func(context.Context) *time.Location { return time.UTC })
			d := memoryapp.NewDispatch([]proto.AssistantEntry{todoEntry, plainEntry}, nil, "English", nil).WithTodoState(lookup)
			slot := d.Slot()
			if slot == "" || strings.Contains(slot, "todo-bound-secret-note") {
				t.Fatalf("expected unrendered random slot, got %q", slot)
			}

			tc.setEnqueue(st)
			var reply map[string]any
			if err := svc.Call(d.Bind(ctx), "server", assistant.DeviceSessionSend, map[string]any{
				"session_id":    "chat",
				"client_msg_id": "queued-" + tc.name,
				"text":          "execute task\n\n" + slot,
			}, &reply); err != nil {
				t.Fatalf("enqueue failed: %v", err)
			}
			if queued, _ := reply["queued"].(bool); !queued {
				t.Fatalf("expected queued reply, got %+v", reply)
			}

			// Persisted params.text preview must never leak the raw slot or freeze to-do memory.
			var persisted struct {
				Params map[string]any `json:"params"`
			}
			st.swMu.Lock()
			rawPayload := append(json.RawMessage(nil), st.lastEnqueued...)
			st.swMu.Unlock()
			if err := json.Unmarshal(rawPayload, &persisted); err != nil {
				t.Fatalf("unmarshal persisted payload: %v", err)
			}
			previewText, _ := persisted.Params["text"].(string)
			if strings.Contains(previewText, slot) {
				t.Fatalf("persisted params.text leaked raw slot %q: %q", slot, previewText)
			}
			if strings.Contains(previewText, "todo-bound-secret-note") {
				t.Fatalf("persisted params.text froze to-do-bound memory: %q", previewText)
			}

			// Flip to-do state before replay, then activate the segment so Service.Run drains the queue.
			tc.setReplay(st)
			if tc.withHandoff {
				ho, _ := json.Marshal(map[string]any{
					"from":    "chat",
					"summary": "previous segment handoff summary",
				})
				st.todoMu.Lock()
				st.pendingHO["seg-1"] = ho
				st.todoMu.Unlock()
				st.swMu.Lock()
				st.handoffs["op-mem-queue"] = ho
				st.swMu.Unlock()
			}
			st.mu.Lock()
			c := st.convs[[2]string{"server", "chat"}]
			if tc.withHandoff {
				c.Epoch = 2
				c.Switch.Phase = "active"
			} else {
				c.Switch = nil
			}
			st.mu.Unlock()

			runCtx, cancel := context.WithCancel(ctx)
			done := make(chan struct{})
			go func() {
				defer close(done)
				svc.Run(runCtx)
			}()
			t.Cleanup(func() {
				cancel()
				<-done
			})

			var sent recordedSend
			select {
			case sent = <-hub.sendCh:
			case <-time.After(5 * time.Second):
				t.Fatal("timed out waiting for queued input replay")
			}

			if strings.Contains(sent.Text, slot) {
				t.Fatalf("replayed text still contains raw slot %q: %q", slot, sent.Text)
			}
			if !strings.Contains(sent.Text, "plain-durable-note") {
				t.Fatalf("replayed text lost non-todo memory: %q", sent.Text)
			}
			gotTodo := strings.Contains(sent.Text, "todo-bound-secret-note")
			if gotTodo != tc.wantTodoMemory {
				t.Fatalf("replayed text todo-memory present=%v, want %v; text=%q", gotTodo, tc.wantTodoMemory, sent.Text)
			}
			if tc.withHandoff && !strings.Contains(sent.Text, "previous segment handoff summary") {
				t.Fatalf("replayed text lost switch handoff summary: %q", sent.Text)
			}
		})
	}
}
