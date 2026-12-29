package devices

import (
	"context"
	"encoding/json"
	"io"
	"runtime"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/memoryapp"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestDeviceSwitchingQueueRechecksTodoBeforeSend(t *testing.T) {
	cases := []struct {
		name      string
		before    int
		after     int
		wantBound bool
	}{
		{"open becomes closed", memoryapp.TodoStateOpen, memoryapp.TodoStateClosed, false},
		{"open becomes unknown", memoryapp.TodoStateOpen, memoryapp.TodoStateUnknown, false},
		{"closed becomes open", memoryapp.TodoStateClosed, memoryapp.TodoStateOpen, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestDevices(t)
			ctx, cancel := context.WithCancel(t.Context())
			h2nR, h2nW := io.Pipe()
			n2hR, n2hW := io.Pipe()
			hubSide, nodeSide := rpc.New("h", h2nW), rpc.New("n", n2hW)
			received := make(chan string, 1)
			nodeSide.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
				if method == "session.send" {
					var p struct {
						Text string `json:"text"`
					}
					_ = json.Unmarshal(raw, &p)
					received <- p.Text
				}
				return map[string]any{"ok": true}, nil
			}
			go func() { _ = hubSide.Serve(ctx, n2hR) }()
			go func() { _ = nodeSide.Serve(ctx, h2nR) }()
			t.Cleanup(func() { cancel(); _ = h2nW.Close(); _ = n2hW.Close() })

			m := newMachine(h, MachineConfig{ID: "box", Name: "box"})
			m.peer, m.online = hubSide, true
			m.info = proto.NodeInfo{OS: "linux", Version: "test", Protocol: nodeproto.Version, Capabilities: nodeproto.Announced}
			h.addEntry(m)

			var state atomic.Int32
			state.Store(int32(tc.before))
			todoState := func(context.Context, string) int { return int(state.Load()) }
			entries := []proto.AssistantEntry{
				{ID: "plain", Text: "plain memory"},
				{ID: "bound", Text: "bound memory", When: &proto.AssistantEntryWhen{Mode: proto.AssistantEntryApplicabilityLimited,
					End: &proto.AssistantEntryWhenEnd{Event: "todo_closed", Ref: "todo-1"}}},
			}
			d := memoryapp.NewDispatch(entries, nil, "English", nil).WithTodoState(todoState)
			raw, err := json.Marshal(map[string]any{"session_id": "s1", "text": "before " + d.Slot() + " after"})
			if err != nil {
				t.Fatal(err)
			}
			callCtx := memoryapp.DeferDispatch(d.Bind(ctx))
			m.enterSwitching()
			done := make(chan error, 1)
			go func() {
				_, err := h.CallNode(callCtx, "box", "session.send", raw)
				done <- err
			}()
			queued := false
			for i := 0; i < 100000; i++ {
				m.mu.Lock()
				queued = len(m.switching.waiters) == 1
				m.mu.Unlock()
				if queued {
					break
				}
				runtime.Gosched()
			}
			if !queued {
				t.Fatal("send did not queue during the switching window")
			}
			state.Store(int32(tc.after))
			m.exitSwitching()
			if err := <-done; err != nil {
				t.Fatalf("CallNode: %v", err)
			}
			select {
			case text := <-received:
				if !strings.Contains(text, "plain memory") {
					t.Fatalf("unbound memory missing: %q", text)
				}
				if got := strings.Contains(text, "bound memory"); got != tc.wantBound {
					t.Fatalf("bound memory present = %v, want %v: %q", got, tc.wantBound, text)
				}
				if strings.Contains(text, d.Slot()) {
					t.Fatalf("unresolved slot remained: %q", text)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("node did not receive the send")
			}
		})
	}
}

func TestDeviceSwitchingQueueLeavesUnboundMemoryAlone(t *testing.T) {
	h := newTestDevices(t)
	ctx, cancel := context.WithCancel(t.Context())
	h2nR, h2nW := io.Pipe()
	n2hR, n2hW := io.Pipe()
	hubSide, nodeSide := rpc.New("h", h2nW), rpc.New("n", n2hW)
	received := make(chan string, 1)
	nodeSide.OnRequest = func(_ context.Context, method string, raw json.RawMessage) (any, error) {
		if method == "session.send" {
			var p struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(raw, &p)
			received <- p.Text
		}
		return map[string]any{"ok": true}, nil
	}
	go func() { _ = hubSide.Serve(ctx, n2hR) }()
	go func() { _ = nodeSide.Serve(ctx, h2nR) }()
	t.Cleanup(func() { cancel(); _ = h2nW.Close(); _ = n2hW.Close() })

	m := newMachine(h, MachineConfig{ID: "box", Name: "box"})
	m.peer, m.online = hubSide, true
	m.info = proto.NodeInfo{OS: "linux", Version: "test", Protocol: nodeproto.Version, Capabilities: nodeproto.Announced}
	h.addEntry(m)

	d := memoryapp.NewDispatch([]proto.AssistantEntry{{ID: "plain", Text: "plain memory"}}, nil, "English", nil)
	raw, err := json.Marshal(map[string]any{"session_id": "s1", "text": "before " + d.Slot() + " after"})
	if err != nil {
		t.Fatal(err)
	}
	callCtx := memoryapp.DeferDispatch(d.Bind(ctx))
	m.enterSwitching()
	done := make(chan error, 1)
	go func() {
		_, err := h.CallNode(callCtx, "box", "session.send", raw)
		done <- err
	}()
	queued := false
	for i := 0; i < 100000; i++ {
		m.mu.Lock()
		queued = len(m.switching.waiters) == 1
		m.mu.Unlock()
		if queued {
			break
		}
		runtime.Gosched()
	}
	if !queued {
		t.Fatal("send did not queue during the switching window")
	}
	m.exitSwitching()
	if err := <-done; err != nil {
		t.Fatalf("CallNode: %v", err)
	}
	select {
	case text := <-received:
		if !strings.Contains(text, "plain memory") || text != "before "+d.Slot()+" after" {
			t.Fatalf("unbound memory text = %q", text)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("node did not receive the send")
	}
}
