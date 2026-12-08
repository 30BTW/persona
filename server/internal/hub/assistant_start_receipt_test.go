package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/rpc"
)

// startRequest posts a new conversation's start (its first message), with op as X-Persona-Op-Id when set.
func startRequest(t *testing.T, ctx context.Context, handler http.Handler, token, op string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequestWithContext(ctx, http.MethodPost, "https://hub.example.com/api/v1/assistant/conversations",
		strings.NewReader(`{"prompt":"Plan a weekend trip.","main":true}`))
	r.RemoteAddr = "127.0.0.1:12345"
	r.Header.Set("Authorization", "Bearer "+token)
	if op != "" {
		r.Header.Set("X-Persona-Op-Id", op)
	}
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	var out map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
		t.Fatalf("response %d: %s", w.Code, w.Body.String())
	}
	return w.Code, out
}

func startedSession(id string) assistantwire.HTTPResponse {
	return assistantwire.HTTPResponse{Status: 200, Header: map[string][]string{"Content-Type": {"application/json"}},
		Body: []byte(`{"session":{"machine_id":"m1","session_id":"` + id + `"}}`)}
}

func receiptStates(s *receiptStore) map[string]string {
	s.ops.mu.Lock()
	defer s.ops.mu.Unlock()
	states := map[string]string{}
	for id, op := range s.ops.ops {
		states[id] = op.State
	}
	return states
}

// #1349: the same op id starts one conversation, however often it is asked, and gets the first answer back; a caller
// that went away before the answer still has its start finished and recorded.
func TestAssistantStartReceipt(t *testing.T) {
	h := newTestHub(t)
	store := &receiptStore{memStore: newMemStore(), ops: &clientOpsStore{ops: map[string]db.ClientOp{}}}
	h.store = store
	manager, _ := connectInboxManager(t, h)
	var starts atomic.Int32
	arrived, finish := make(chan struct{}, 1), make(chan struct{})
	manager.mu.Lock()
	manager.http = func(_ context.Context, r assistantwire.HTTPRequest) (any, error) {
		if r.Path != "/api/v1/assistant/conversations" {
			return assistantwire.HTTPResponse{Status: 404, Body: []byte(`{}`)}, nil
		}
		n := starts.Add(1)
		if n == 1 {
			arrived <- struct{}{}
			<-finish
		}
		return startedSession("s" + string(rune('0'+n))), nil
	}
	manager.mu.Unlock()
	mux := h.routes()
	const op = "00000000-0000-4000-8000-000000001349"

	// The first: the app goes away while the assistant starts it.
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		r := httptest.NewRequestWithContext(ctx, http.MethodPost, "https://hub.example.com/api/v1/assistant/conversations",
			strings.NewReader(`{"prompt":"Plan a weekend trip.","main":true}`))
		r.RemoteAddr = "127.0.0.1:12345"
		r.Header.Set("Authorization", "Bearer "+h.cfg.Token)
		r.Header.Set("X-Persona-Op-Id", op)
		mux.ServeHTTP(httptest.NewRecorder(), r)
	}()
	<-arrived
	cancel()
	close(finish)
	<-done
	if got := receiptStates(store); got[op] != "done" {
		t.Fatalf("receipt after the caller went away = %v", got)
	}

	// Asked again: the first answer, nothing started.
	for range 2 {
		code, out := startRequest(t, context.Background(), mux, h.cfg.Token, op)
		session, _ := out["session"].(map[string]any)
		if code != 200 || session["session_id"] != "s1" {
			t.Fatalf("repeat: %d %v", code, out)
		}
	}
	if n := starts.Load(); n != 1 {
		t.Fatalf("started %d times", n)
	}

	// Without an op id nothing changes: each request starts one.
	for range 2 {
		if code, out := startRequest(t, context.Background(), mux, h.cfg.Token, ""); code != 200 {
			t.Fatalf("without op id: %d %v", code, out)
		}
	}
	if n := starts.Load(); n != 3 {
		t.Fatalf("without op id: started %d times in all", n)
	}
}

// Offline nothing reached the assistant: no receipt, and the same op id starts it once the assistant is back.
func TestAssistantStartOfflineKeepsNoReceipt(t *testing.T) {
	h := newTestHub(t)
	store := &receiptStore{memStore: newMemStore(), ops: &clientOpsStore{ops: map[string]db.ClientOp{}}}
	h.store = store
	mux := h.routes()
	const op = "00000000-0000-4000-8000-000000001350"
	if code, out := startRequest(t, context.Background(), mux, h.cfg.Token, op); code != 503 || out["code"] != assistantwire.CodeAssistantOffline {
		t.Fatalf("offline: %d %v", code, out)
	}
	if got := receiptStates(store); len(got) != 0 {
		t.Fatalf("offline kept a receipt: %v", got)
	}
	manager, _ := connectInboxManager(t, h)
	var starts atomic.Int32
	manager.mu.Lock()
	manager.http = func(context.Context, assistantwire.HTTPRequest) (any, error) {
		starts.Add(1)
		return startedSession("s1"), nil
	}
	manager.mu.Unlock()
	for range 2 {
		if code, out := startRequest(t, context.Background(), mux, h.cfg.Token, op); code != 200 {
			t.Fatalf("back online: %d %v", code, out)
		}
	}
	if n := starts.Load(); n != 1 {
		t.Fatalf("started %d times", n)
	}
}

// The link dropping while an older assistant (without CapabilityAssistantStartOpID) has the start: it may have started,
// so the app is told so and the receipt stays unknown; the same op id never starts it again on an older manager.
func TestAssistantStartCutOffStaysUnknown(t *testing.T) {
	h := newTestHub(t)
	store := &receiptStore{memStore: newMemStore(), ops: &clientOpsStore{ops: map[string]db.ClientOp{}}}
	h.store = store
	manager, link := connectInboxManager(t, h)
	got := make(chan struct{}, 1)
	var starts atomic.Int32
	manager.mu.Lock()
	manager.http = func(ctx context.Context, _ assistantwire.HTTPRequest) (any, error) {
		starts.Add(1)
		got <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	manager.mu.Unlock()
	go func() {
		<-got
		_ = link.ws.CloseNow()
	}()
	mux := h.routes()
	const op = "00000000-0000-4000-8000-000000001351"
	if code, out := startRequest(t, context.Background(), mux, h.cfg.Token, op); code != 502 || out["code"] != assistantwire.CodeAssistantInDoubt || out["delivered"] != "unknown" {
		t.Fatalf("cut off: %d %v", code, out)
	}
	if got := receiptStates(store); got[op] != "unknown" {
		t.Fatalf("receipt = %v", got)
	}
	connectInboxManager(t, h)
	if code, out := startRequest(t, context.Background(), mux, h.cfg.Token, op); code != 502 || out["code"] != assistantwire.CodeAssistantInDoubt {
		t.Fatalf("asked again: %d %v", code, out)
	}
	if n := starts.Load(); n != 1 {
		t.Fatalf("started %d times", n)
	}
}

// #13360: the manager there but the assistant's computer not (its node restarting): the manager answers that the node
// got nothing (503 node_unreachable, delivered "none", retryable), so nothing started and no receipt is kept. The same
// op id reaches the manager again once the computer is back and gets the new answer, which is kept from then on. A
// refusal that is not retryable keeps its receipt: asked again, the stored answer comes back without the manager.
func TestAssistantStartNodeUnreachableKeepsNoReceipt(t *testing.T) {
	h := newTestHub(t)
	store := &receiptStore{memStore: newMemStore(), ops: &clientOpsStore{ops: map[string]db.ClientOp{}}}
	h.store = store
	manager, _ := connectInboxManager(t, h)
	var starts atomic.Int32
	var answer atomic.Value
	answer.Store(assistantwire.HTTPResponse{Status: http.StatusServiceUnavailable, Header: map[string][]string{"Content-Type": {"application/json"}},
		Body: []byte(`{"code":"node_unreachable","delivered":"none","retryable":true,"error":"machine is offline"}`)})
	manager.mu.Lock()
	manager.http = func(_ context.Context, r assistantwire.HTTPRequest) (any, error) {
		if r.Path != "/api/v1/assistant/conversations" {
			return assistantwire.HTTPResponse{Status: 404, Body: []byte(`{}`)}, nil
		}
		starts.Add(1)
		return answer.Load(), nil
	}
	manager.mu.Unlock()
	mux := h.routes()
	const op = "00000000-0000-4000-8000-000000013360"
	for i := range 2 { // the node away: each try reaches the manager
		code, out := startRequest(t, context.Background(), mux, h.cfg.Token, op)
		if code != http.StatusServiceUnavailable || out["code"] != "node_unreachable" || out["delivered"] != "none" {
			t.Fatalf("node away, try %d: %d %v", i+1, code, out)
		}
		if got := receiptStates(store); len(got) != 0 {
			t.Fatalf("node away, try %d kept a receipt: %v", i+1, got)
		}
		if n := starts.Load(); n != int32(i+1) {
			t.Fatalf("node away, try %d: the manager was asked %d times", i+1, n)
		}
	}
	answer.Store(startedSession("s1")) // the node back
	for range 2 {
		code, out := startRequest(t, context.Background(), mux, h.cfg.Token, op)
		if session, _ := out["session"].(map[string]any); code != http.StatusOK || session["session_id"] != "s1" {
			t.Fatalf("node back: %d %v", code, out)
		}
	}
	if n := starts.Load(); n != 3 {
		t.Fatalf("the manager was asked %d times, want 3 (two refused, one started)", n)
	}
	if got := receiptStates(store); got[op] != "done" {
		t.Fatalf("receipt after the start = %v", got)
	}

	const busyOp = "00000000-0000-4000-8000-000000013361"
	answer.Store(assistantwire.HTTPResponse{Status: http.StatusConflict, Header: map[string][]string{"Content-Type": {"application/json"}},
		Body: []byte(`{"code":"conversation_busy","delivered":"none","retryable":false,"error":"busy"}`)})
	for range 2 {
		if code, out := startRequest(t, context.Background(), mux, h.cfg.Token, busyOp); code != http.StatusConflict || out["code"] != "conversation_busy" {
			t.Fatalf("busy: %d %v", code, out)
		}
	}
	if n := starts.Load(); n != 4 {
		t.Fatalf("a refusal that is not retryable reached the manager %d times in all, want 4", n)
	}
	if got := receiptStates(store); got[busyOp] != "failed" {
		t.Fatalf("receipt of the busy refusal = %v", got)
	}
}

// #23538: when the manager advertises CapabilityAssistantStartOpID, a start cut off on the way to the manager
// (502 assistant_in_doubt) keeps no hub receipt so retrying with the same X-Persona-Op-Id reaches the manager,
// reconciles to the original started session, and records the done receipt for both full and extension callers.
func TestAssistantStartCutOffReconcilesWhenManagerSupportsOpID(t *testing.T) {
	for _, tc := range []struct {
		name string
		ext  bool
	}{
		{"full", false},
		{"extension", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHub(t)
			store := &receiptStore{memStore: newMemStore(), ops: &clientOpsStore{ops: map[string]db.ClientOp{}}}
			h.store = store
			manager, link := connectInboxManager(t, h)
			if err := link.call(assistantwire.MethodHello, map[string]any{
				"id":           assistantwire.AssistantID,
				"capabilities": []string{assistantwire.CapabilityAssistantStartOpID},
			}, nil); err != nil {
				t.Fatal(err)
			}
			got := make(chan struct{}, 1)
			var starts atomic.Int32
			manager.mu.Lock()
			manager.http = func(ctx context.Context, r assistantwire.HTTPRequest) (any, error) {
				starts.Add(1)
				got <- struct{}{}
				<-ctx.Done()
				return nil, ctx.Err()
			}
			manager.mu.Unlock()
			go func() {
				<-got
				_ = link.ws.CloseNow()
			}()

			const op = "00000000-0000-4000-8000-000000023538"
			doStart := func(handler http.HandlerFunc) (int, map[string]any) {
				r := httptest.NewRequest(http.MethodPost, "https://hub.example.com/api/v1/assistant/conversations",
					strings.NewReader(`{"prompt":"Investigate deploy.","report_tasks":true}`))
				r.RemoteAddr = "127.0.0.1:12345"
				r.Header.Set("X-Persona-Op-Id", op)
				if tc.ext {
					r = r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{
						ID: "extension:lark", Role: roleExtension, Extension: "lark", Manager: assistantwire.AssistantID,
					}))
				} else {
					r = r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{
						ID: "dev_phone", Role: roleFull,
					}))
				}
				w := httptest.NewRecorder()
				handler(w, r)
				var out map[string]any
				if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
					t.Fatalf("response %d: %s", w.Code, w.Body.String())
				}
				return w.Code, out
			}

			startHandler := h.startConversationOnce()
			if code, out := doStart(startHandler); code != http.StatusBadGateway || out["code"] != assistantwire.CodeAssistantInDoubt || out["delivered"] != "unknown" {
				t.Fatalf("cut off: %d %v", code, out)
			}
			if got := receiptStates(store); len(got) != 0 {
				t.Fatalf("capable manager kept in-doubt receipt: %v", got)
			}

			manager2, link2 := connectInboxManager(t, h)
			if err := link2.call(assistantwire.MethodHello, map[string]any{
				"id":           assistantwire.AssistantID,
				"capabilities": []string{assistantwire.CapabilityAssistantStartOpID},
			}, nil); err != nil {
				t.Fatal(err)
			}
			var forwardedOp atomic.Value
			manager2.mu.Lock()
			manager2.http = func(_ context.Context, r assistantwire.HTTPRequest) (any, error) {
				starts.Add(1)
				if vals := http.Header(r.Header).Values("X-Persona-Op-Id"); len(vals) > 0 {
					forwardedOp.Store(vals[0])
				}
				return startedSession("s-reconciled"), nil
			}
			manager2.mu.Unlock()

			// Retry reaches the manager with X-Persona-Op-Id and reconciles to the started session.
			if code, out := doStart(startHandler); code != http.StatusOK {
				t.Fatalf("retry: %d %v", code, out)
			} else if sess, _ := out["session"].(map[string]any); sess["session_id"] != "s-reconciled" {
				t.Fatalf("retry session = %v", out)
			}
			if gotOp, _ := forwardedOp.Load().(string); !strings.EqualFold(gotOp, op) {
				t.Fatalf("forwarded X-Persona-Op-Id = %q, want %q", gotOp, op)
			}
			if got := receiptStates(store); got[op] != "done" {
				t.Fatalf("receipt after reconciliation = %v", got)
			}

			// Repeat after reconciliation replays from hub receipt without hitting the manager again.
			if code, out := doStart(startHandler); code != http.StatusOK {
				t.Fatalf("repeat: %d %v", code, out)
			} else if sess, _ := out["session"].(map[string]any); sess["session_id"] != "s-reconciled" {
				t.Fatalf("repeat session = %v", out)
			}
			if n := starts.Load(); n != 2 {
				t.Fatalf("manager calls = %d, want 2 (one cut off, one reconciled)", n)
			}
		})
	}
}

// #23538 end-to-end: a real manager's POST /api/v1/assistant/conversations with X-Persona-Op-Id detaches from a
// mid-flight hub-manager bus drop, forwards op_id to assistant.send, persists the started session, and reconciles a
// client's same-op retry without launching a second conversation.
func TestAssistantStartCutOffReconcilesEndToEndWithRealManager(t *testing.T) {
	h := newTestHub(t)
	store := &receiptStore{memStore: newMemStore(), ops: &clientOpsStore{ops: map[string]db.ClientOp{}}}
	h.store = store

	// Wire a fake assistant node whose assistant.send pauses until released so we can drop the hub-manager bus mid-start.
	nodeCtx, nodeCancel := context.WithCancel(context.Background())
	h2nR, h2nW := io.Pipe()
	n2hR, n2hW := io.Pipe()
	hubSide := rpc.New("h", h2nW)
	nodeSide := rpc.New("n", n2hW)
	inNodeSend := make(chan struct{}, 1)
	releaseNodeSend := make(chan struct{})
	var (
		nodeMu       sync.Mutex
		sendCalls    int
		capturedOpID string
		opState      = map[string]string{}
		opSession    = map[string]string{}
	)
	nodeSide.OnRequest = func(_ context.Context, method string, params json.RawMessage) (any, error) {
		var p map[string]any
		_ = json.Unmarshal(params, &p)
		switch method {
		case "assistant.prepare":
			return map[string]any{"cwd": "/home/me/.persona/assistant"}, nil
		case "node.configure":
			return map[string]any{}, nil
		case "start.status":
			op, _ := p["op_id"].(string)
			nodeMu.Lock()
			state := opState[op]
			sid := opSession[op]
			nodeMu.Unlock()
			if state == "" {
				return map[string]any{"state": "unknown"}, nil
			}
			out := map[string]any{"state": state}
			if sid != "" {
				out["session_id"] = sid
			}
			return out, nil
		case "assistant.send":
			nodeMu.Lock()
			sendCalls++
			callNum := sendCalls
			op, _ := p["op_id"].(string)
			if op != "" {
				capturedOpID = op
				opState[op] = "pending"
			}
			nodeMu.Unlock()
			if callNum == 1 {
				inNodeSend <- struct{}{}
				<-releaseNodeSend
			}
			sid := fmt.Sprintf("sess-real-%d", callNum)
			if op != "" {
				nodeMu.Lock()
				opState[op] = "started"
				opSession[op] = sid
				nodeMu.Unlock()
			}
			return map[string]any{"session_id": sid}, nil
		default:
			return map[string]any{}, nil
		}
	}
	go func() { _ = hubSide.Serve(nodeCtx, n2hR) }()
	go func() { _ = nodeSide.Serve(nodeCtx, h2nR) }()
	t.Cleanup(func() { nodeCancel(); _ = h2nW.Close(); _ = n2hW.Close() })

	m := newMachine(h, MachineConfig{ID: "server", Name: "server", Kind: "local"})
	m.peer = hubSide
	h.fleet.mu.Lock()
	h.machines = append(h.machines, m)
	h.byID["server"] = m
	h.fleet.mu.Unlock()

	connectAssistant(t, h)
	if status := h.archiveManagerHas(assistantwire.AssistantID, assistantwire.CapabilityAssistantStartOpID); status != http.StatusOK {
		t.Fatalf("real manager did not advertise %s: status=%d", assistantwire.CapabilityAssistantStartOpID, status)
	}

	const op = "00000000-0000-4000-8000-000000023539"
	const payload = `{"prompt":"Run nightly checks","report_tasks":true}`
	postExt := func(body string) (int, map[string]any) {
		r := httptest.NewRequest(http.MethodPost, "https://hub.example.com/api/v1/assistant/conversations", strings.NewReader(body))
		r.RemoteAddr = "127.0.0.1:12345"
		r.Header.Set("X-Persona-Op-Id", op)
		r = r.WithContext(context.WithValue(r.Context(), principalKey{}, principal{
			ID: "extension:lark", Role: roleExtension, Extension: "lark", Manager: assistantwire.AssistantID,
		}))
		w := httptest.NewRecorder()
		h.startConversationOnce()(w, r)
		var out map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("response %d: %s", w.Code, w.Body.String())
		}
		return w.Code, out
	}

	firstDone := make(chan struct {
		code int
		out  map[string]any
	}, 1)
	go func() {
		code, out := postExt(payload)
		firstDone <- struct {
			code int
			out  map[string]any
		}{code, out}
	}()

	// Wait until assistant.send is in flight on the node, then sever the hub-manager bus connection.
	select {
	case <-inNodeSend:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for assistant.send to reach node")
	}
	firstConn := h.busConnOf(assistantwire.AssistantID)
	if firstConn == nil {
		t.Fatal("expected connected manager before drop")
	}
	_ = firstConn.ws.CloseNow()

	first := <-firstDone
	if first.code != http.StatusBadGateway || first.out["code"] != assistantwire.CodeAssistantInDoubt || first.out["delivered"] != "unknown" {
		t.Fatalf("first cut-off start = %d %v, want 502 assistant_in_doubt", first.code, first.out)
	}
	if got := receiptStates(store); len(got) != 0 {
		t.Fatalf("in-doubt receipt was not released: %v", got)
	}

	// Let the node finish the original start while BusHub reconnects to the hub.
	close(releaseNodeSend)
	eventually(t, 5*time.Second, "manager reconnected", func() bool {
		c := h.busConnOf(assistantwire.AssistantID)
		return c != nil && c != firstConn && h.archiveManagerHas(assistantwire.AssistantID, assistantwire.CapabilityAssistantStartOpID) == http.StatusOK
	})

	// Retry with the same X-Persona-Op-Id: reconciles to sess-real-1 without starting a second conversation.
	code, out := postExt(payload)
	if code != http.StatusOK {
		t.Fatalf("reconciled retry = %d %v, want 200", code, out)
	}
	sess, _ := out["session"].(map[string]any)
	if sess["session_id"] != "sess-real-1" || sess["machine_id"] != "server" {
		t.Fatalf("reconciled session = %v, want server/sess-real-1", out)
	}
	if got := receiptStates(store); got[op] != "done" {
		t.Fatalf("hub receipt after reconciliation = %v, want done", got)
	}

	nodeMu.Lock()
	gotCalls, gotOp := sendCalls, capturedOpID
	nodeMu.Unlock()
	if gotCalls != 1 {
		t.Fatalf("node assistant.send called %d times, want 1", gotCalls)
	}
	if gotOp != op {
		t.Fatalf("node assistant.send op_id = %q, want %q", gotOp, op)
	}

	// Reusing the same op id with a different payload must still be rejected with 409 op_id_reused.
	codeConflict, outConflict := postExt(`{"prompt":"Different prompt","report_tasks":true}`)
	if codeConflict != http.StatusConflict || outConflict["code"] != "op_id_reused" {
		t.Fatalf("reused op id with different payload = %d %v, want 409 op_id_reused", codeConflict, outConflict)
	}
}
