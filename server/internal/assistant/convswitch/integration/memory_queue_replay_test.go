package integration_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

type memoryQueueReplayStore struct {
	*switchHealthMemStore
	todoMu       sync.Mutex
	todoRows     map[string]db.TodoStateRow
	todoErr      map[string]error
	receiptHash  map[[3]string][sha256.Size]byte
	pendingHO    map[string]json.RawMessage
	lastEnqueued json.RawMessage
}

func newMemoryQueueReplayStore() *memoryQueueReplayStore {
	return &memoryQueueReplayStore{
		switchHealthMemStore: newSwitchHealthMemStore(),
		todoRows:             map[string]db.TodoStateRow{},
		todoErr:              map[string]error{},
		receiptHash:          map[[3]string][sha256.Size]byte{},
		pendingHO:            map[string]json.RawMessage{},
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
	if s.receipts[key] == "" {
		s.lastEnqueued = append(json.RawMessage(nil), payload...)
	}
	s.swMu.Unlock()
	return s.switchHealthMemStore.EnqueueConversationInput(ctx, machine, sid, clientID, epoch, payload)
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
