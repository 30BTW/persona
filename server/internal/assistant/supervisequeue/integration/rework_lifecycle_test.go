package integration_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/mcpdedup"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestOfflineReworkDoesNotBlockDecisions(t *testing.T) {
	s, _, h := offlineReworkEnv(t)
	entered, release, done := make(chan time.Duration, 1), make(chan struct{}), make(chan bool, 1)
	h.beforeSend = func(ctx context.Context, _ string, _ json.RawMessage) error {
		d, _ := ctx.Deadline()
		entered <- time.Until(d)
		<-release
		return nil
	}
	go func() { _, bad := reviewOfflineTask(t, s, "rework"); done <- bad }()
	select {
	case d := <-entered:
		t.Log("node budget", d.Round(time.Second))
	case <-time.After(3 * time.Second):
		t.Fatal("no call")
	}
	id := arTodoID
	run := func(path, body string) <-chan string {
		out := make(chan string, 1)
		go func() {
			c, cancel := context.WithTimeout(t.Context(), 60*time.Millisecond)
			defer cancel()
			w := httptest.NewRecorder()
			r := httptest.NewRequest("POST", "/api/v1/todos/"+path, strings.NewReader(body)).WithContext(c)
			s.ServeHTTP(w, r)
			out <- fmt.Sprintf("%d expired=%t %s", w.Code, c.Err() != nil, w.Body.String())
		}()
		return out
	}
	batch := func(a string) string {
		return fmt.Sprintf(`{"items":[{"todo_id":%q,"option":"yes"},{"todo_id":"todo_other","option":"yes"}]}`, a)
	}
	a := run(id+"/accept", `{"asked_at":"2026-01-01T00:00:00Z"}`)
	b := run(id+"/accept", `{"asked_at":"2026-01-01T00:00:00Z","option":"yes"}`)
	c := run("decisions/batch", batch(id))
	other := run("decisions/batch", batch("todo_control"))
	select {
	case x := <-other:
		t.Log("control", x)
	case <-time.After(time.Second):
		t.Error("unrelated blocked")
	}
	for i, ch := range []<-chan string{a, b, c} {
		select {
		case x := <-ch:
			if !strings.Contains(x, "expired=false") || i < 2 && !strings.HasPrefix(x, "409") || i == 2 && (!strings.HasPrefix(x, "200") || !strings.Contains(x, "todo_other")) {
				t.Error(x)
			}
		case <-time.After(time.Second):
			t.Error("decision blocked on rework")
		}
	}
	close(release)
	if <-done {
		t.Fatal("send failed")
	}
}

func TestOfflineReworkSurvivesCallerCancellation(t *testing.T) {
	s, st, h := offlineReworkEnv(t)
	c, cancel := context.WithCancel(t.Context())
	defer cancel()
	h.beforeSend = func(ctx context.Context, _ string, _ json.RawMessage) error {
		cancel()
		if ctx.Err() != nil {
			return rpc.NotSent(ctx.Err())
		}
		return nil
	}
	raw, _ := json.Marshal(map[string]string{"todo_id": arTodoID, "verdict": "rework", "note": "Correct the missing totals"})
	r := s.Tool(c, assistant.ToolCall{MachineID: "server", SessionID: arMainConv, Name: "task_review", Arguments: raw})
	st.mu.Lock()
	v := st.supervision[0]
	st.mu.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	if r.IsError || len(h.sends) != 1 || v.Round != 1 {
		t.Fatalf("result=%v sends=%d round=%d", r, len(h.sends), v.Round)
	}
}

func (st *autoReviewStore) EditTodo(ctx context.Context, id string, e db.TodoEdit, now time.Time) (*db.TodoRow, error) {
	if e.CloseGuard != nil {
		if err := e.CloseGuard(); err != nil {
			return nil, err
		}
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	for i := range st.todos {
		if st.todos[i].ID == id {
			r := st.todos[i]
			if err := db.CheckExpectedVersion(e.ExpectedVersion, r.StateRevision); err != nil {
				return nil, err
			}
			e.Apply(&r, now)
			r.StateRevision++
			st.todos[i] = r
			return &r, nil
		}
	}
	return nil, db.ErrTodoNotFound
}

func TestReworkDeliverySurvivesReload(t *testing.T) {
	for _, mode := range []string{"refused", "unknown", "success"} {
		s, st, h := offlineReworkEnv(t)
		switch mode {
		case "refused":
			h.sendErr = rpc.NotSent(context.Canceled)
		case "unknown":
			h.sendErr = context.DeadlineExceeded
		}
		msg, bad := reviewOfflineTask(t, s, "rework")
		cold := assistant.New(assistant.Options{Hub: h, Devices: autoReviewDevices{hub: h}, Store: func() assistant.Store { return st }, Logf: h.logf})
		view := callTodoGet(t, cold, arTodoID)
		t.Log(mode, bad, msg, view)
		want := map[string]string{"refused": "not_sent", "unknown": "unknown", "success": "sent"}[mode]
		if !strings.Contains(view, "rework_delivery: "+want) || !strings.Contains(view, arWorkerSess) {
			t.Error("missing receipt", view)
		}
	}
}

func TestReworkInvalidatedBeforeWrite(t *testing.T) {
	for _, action := range []string{"accepted", "cancelled", "completed", "rework"} {
		t.Run(action, func(t *testing.T) {
			svc, st, h := offlineReworkEnv(t)
			entered, release, done := make(chan struct{}), make(chan struct{}), make(chan bool, 1)
			h.beforeSend = func(ctx context.Context, id string, params json.RawMessage) error {
				if id != arWorkerSess {
					return nil
				}
				select {
				case <-entered:
					return nil
				default:
					close(entered)
				}
				<-release
				// Exercise the transport's pre-write refusal, including the error marker.
				var wire bytes.Buffer
				c, cancel := context.WithTimeout(ctx, time.Second)
				defer cancel()
				err := rpc.New("client", &wire).Call(c, assistant.DeviceSessionSend, params, nil)
				if !errors.Is(err, rpc.ErrNotSent) || wire.Len() != 0 {
					t.Errorf("obsolete RPC wrote %d bytes: %v", wire.Len(), err)
				}
				return err
			}
			go func() { _, failed := reviewOfflineTask(t, svc, "rework"); done <- failed }()
			select {
			case <-entered:
			case <-time.After(3 * time.Second):
				t.Fatal("no send")
			}
			closing := make(chan string, 1)
			go func() {
				if action == "completed" {
					w := httptest.NewRecorder()
					svc.ServeHTTP(w, httptest.NewRequest("PATCH", "/api/v1/todos/"+arTodoID, strings.NewReader(`{"done":true}`)))
					if w.Code != 200 {
						closing <- w.Body.String()
						return
					}
				} else if msg, failed := reviewOfflineTask(t, svc, action); failed {
					closing <- msg
					return
				}
				closing <- ""
			}()
			select {
			case msg := <-closing:
				if msg != "" {
					t.Error(msg)
				}
			case <-time.After(time.Second):
				t.Error("close blocked on node")
			}
			close(release)
			if !<-done {
				t.Error("obsolete send succeeded")
			}
			if action == "rework" {
				if len(h.snapshotSends()) != 1 {
					t.Error("expected only the new rework")
				}
			} else if !autoReviewTodoDone(st) || len(h.snapshotSends()) != 0 {
				t.Error("expected closure without delivery")
			}
		})
	}
}

func TestReworkAcceptanceReportsUnconfirmedWrite(t *testing.T) {
	svc, st, h := offlineReworkEnv(t)
	ar, aw := io.Pipe()
	br, bw := io.Pipe()
	defer aw.Close()
	defer bw.Close()
	client, node := rpc.New("c", aw), rpc.New("n", bw)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	entered, release, seen := make(chan struct{}), make(chan struct{}), make(chan bool, 1)
	node.OnRequest = func(c context.Context, m string, raw json.RawMessage) (any, error) {
		cancel()
		close(entered)
		<-release
		seen <- c.Err() == nil && autoReviewTodoDone(st) && strings.Contains(string(raw), "Correct the missing totals")
		return nil, nil
	}
	go client.Serve(t.Context(), br)
	go node.Serve(t.Context(), ar)
	h.beforeSend = func(c context.Context, id string, params json.RawMessage) error {
		return client.Call(c, assistant.DeviceSessionSend, params, nil)
	}
	raw, _ := json.Marshal(map[string]string{"todo_id": arTodoID, "verdict": "rework", "note": "Correct the missing totals"})
	done := make(chan bool, 1)
	go func() {
		done <- svc.Tool(ctx, assistant.ToolCall{MachineID: "server", SessionID: arMainConv, Name: "task_review", Arguments: raw}).IsError
	}()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("no request")
	}
	msg, bad := reviewOfflineTask(t, svc, "accepted")
	select {
	case failed := <-done:
		if !failed {
			t.Error("lost receipt must not report success")
		}
	case <-time.After(time.Second):
		t.Error("send did not observe closure")
	}
	close(release)
	if bad || !strings.Contains(msg, "unconfirmed") {
		t.Errorf("missing warning: %s", msg)
	}
	select {
	case ok := <-seen:
		if !ok {
			t.Fatal("expected active receiver")
		}
	case <-time.After(time.Second):
		t.Fatal("no receiver")
	}
}

func TestReworkRetryConsumesOneUnsentAttempt(t *testing.T) {
	for _, unknown := range []bool{false, true} {
		t.Run(fmt.Sprintf("unknown=%t", unknown), func(t *testing.T) {
			svc, st, h := offlineReworkEnv(t)
			h.sendErr = rpc.NotSent(context.Canceled)
			if unknown {
				h.sendErr = context.DeadlineExceeded
			}
			if msg, failed := reviewOfflineTask(t, svc, "rework"); !failed {
				t.Fatal(msg)
			}
			h.mu.Lock()
			h.sendErr = nil
			h.mu.Unlock()
			cold := assistant.New(assistant.Options{Hub: h, Devices: autoReviewDevices{hub: h}, Store: func() assistant.Store { return st }, Logf: h.logf})
			view := callTodoGet(t, cold, arTodoID)
			st.mu.Lock()
			var reviews []assistant.TaskReview
			err := json.Unmarshal(st.supervision[0].Reviews, &reviews)
			st.mu.Unlock()
			if err != nil || len(reviews) != 1 || reviews[0].Delivery.Attempt == "" {
				t.Fatal(err, view)
			}
			key := "rework:" + reviews[0].Delivery.Attempt
			if strings.Contains(view, "delivery_review_key="+key) == unknown {
				t.Fatal(view)
			}
			replies := make(chan bool, 2)
			for range 2 {
				go func() {
					_, failed := acceptAutoReview(t, cold, map[string]any{"todo_id": arTodoID, "verdict": "rework", "delivery_review_key": key})
					replies <- failed
				}()
			}
			successes := 0
			for range 2 {
				if !<-replies {
					successes++
				}
			}
			want := 1
			if unknown {
				want = 0
			}
			sends := h.snapshotSends()
			_, round := autoReviewSupervisionState(st)
			if successes != want || len(sends) != want || round != 1 || want == 1 && !strings.Contains(sends[0].Text, "Correct the missing totals") {
				t.Fatalf("successes=%d sends=%v round=%d detail=%s", successes, sends, round, callTodoGet(t, cold, arTodoID))
			}
		})
	}
}

// Simulate loss of the caller after the ledger commits but before dispatch.
type interruptedReworkStore struct{ *autoReviewStore }

func (s interruptedReworkStore) PutTodoSupervision(ctx context.Context, row db.TodoSupervisionRow) error {
	if err := s.autoReviewStore.PutTodoSupervision(ctx, row); err != nil {
		return err
	}
	if row.State == "rework" {
		return context.Canceled
	}
	return nil
}

func TestReworkRestartBeforeDispatch(t *testing.T) {
	_, st, h := offlineReworkEnv(t)
	start := func(store assistant.Store) *assistant.Service {
		return assistant.New(assistant.Options{Hub: h, Devices: autoReviewDevices{hub: h}, Store: func() assistant.Store { return store }, Logf: h.logf})
	}
	if msg, failed := reviewOfflineTask(t, start(interruptedReworkStore{st}), "rework"); !failed || len(h.snapshotSends()) != 0 {
		t.Fatalf("expected interrupted commit: %s", msg)
	}
	cold := start(st)
	view := callTodoGet(t, cold, arTodoID)
	_, tail, ok := strings.Cut(view, "delivery_review_key=")
	if !ok || !strings.Contains(view, "rework_delivery: not_sent") {
		t.Fatal(view)
	}
	key := strings.Fields(tail)[0]
	if msg, failed := acceptAutoReview(t, cold, map[string]any{"todo_id": arTodoID, "verdict": "rework", "delivery_review_key": key}); failed {
		t.Fatal(msg)
	}
	if _, round := autoReviewSupervisionState(st); round != 1 || len(h.snapshotSends()) != 1 {
		t.Fatalf("round %d sends %v", round, h.snapshotSends())
	}
}

func TestReworkRefusalReplayHasOneAttempt(t *testing.T) {
	svc, st, h := offlineReworkEnv(t)
	var attempts atomic.Int32
	h.beforeSend = func(context.Context, string, json.RawMessage) error {
		attempts.Add(1)
		return errors.New("worker has exited")
	}
	raw, _ := json.Marshal(map[string]any{"session_id": arMainConv, "op_id": "review-one", "assistant": true, "name": "task_review", "args": map[string]string{"todo_id": arTodoID, "verdict": "rework", "note": "Correct the missing totals"}})
	for range 2 {
		res, ok, err := svc.NodeRequest(t.Context(), "server", "mcp.call", raw)
		if err != nil || !ok {
			t.Fatal(err)
		}
		r := res.(proto.ToolResult)
		if !r.IsError || len(r.Content) != 1 || strings.Count(r.Content[0].Text, "worker has exited") != 1 {
			t.Fatal(r)
		}
	}
	if _, round := autoReviewSupervisionState(st); round != 1 || attempts.Load() != 1 || len(h.snapshotSends()) != 0 {
		t.Fatalf("round=%d attempts=%d sends=%v", round, attempts.Load(), h.snapshotSends())
	}
}

func TestReworkUnknownRetainsAutoReviewBinding(t *testing.T) {
	now := time.Now()
	seed := autoReviewSeed(t, "pending", "blocking", now.Add(-time.Hour), time.Time{}, now.Add(-time.Minute), assistantwire.AutoReviewOutcomeBlocking, "", 0)
	svc, st, h := newAutoReviewEnv(t, autoReviewAcceptWorker(now), nil, seed)
	h.sendErr = context.DeadlineExceeded
	if msg, failed := reviewOfflineTask(t, svc, "rework"); !failed || !strings.Contains(msg, "unconfirmed") {
		t.Fatal(msg)
	}
	ar, ok := st.persistedAutoReview(arTodoID)
	if !ok || ar["rework_dispatch"] == nil || ar["rework_dispatched_at"] != nil {
		t.Fatalf("expected pending without receipt: %v", ar)
	}
}

func TestReworkCallerDetachesThenReplaysOperation(t *testing.T) {
	svc, st, h := offlineReworkEnv(t)
	d := mcpdedup.New(mcpdedup.WithDetachGrace(10 * time.Millisecond))
	caller, cancel := context.WithCancel(t.Context())
	defer cancel()
	args, _ := json.Marshal(map[string]string{"todo_id": arTodoID, "verdict": "rework", "note": "Correct the missing totals"})
	req := mcpdedup.NewRequest(arMainConv, "manual-review", "task_review", args)
	executions := 0
	for _, parent := range []context.Context{caller, t.Context()} {
		r, err := d.Do(parent, nil, "server", req, func(exec context.Context) mcpdedup.Outcome {
			executions++
			h.beforeSend = func(send context.Context, _ string, _ json.RawMessage) error {
				cancel()
				select {
				case <-exec.Done():
				case <-time.After(time.Second):
					return errors.New("caller did not detach")
				}
				if send.Err() != nil {
					return rpc.NotSent(send.Err())
				}
				return nil
			}
			return mcpdedup.Done(svc.Tool(exec, assistant.ToolCall{MachineID: "server", SessionID: arMainConv, Name: "task_review", Arguments: args}))
		})
		if err != nil || r.IsError {
			t.Fatal(r, err)
		}
	}
	if _, round := autoReviewSupervisionState(st); round != 1 || executions != 1 || len(h.snapshotSends()) != 1 {
		t.Fatalf("round=%d executions=%d sends=%v", round, executions, h.snapshotSends())
	}
}
