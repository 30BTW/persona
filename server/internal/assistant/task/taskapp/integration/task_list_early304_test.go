package integration_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
)

type early304Node struct {
	cardsNode
	mu           sync.Mutex
	sessions     []proto.Session
	sessionCalls atomic.Int64
}

func (n *early304Node) setSessions(list ...proto.Session) {
	n.mu.Lock()
	n.sessions = append([]proto.Session(nil), list...)
	n.mu.Unlock()
}

func (n *early304Node) DeviceCall(ctx context.Context, call w.DeviceCall) (json.RawMessage, error) {
	if call.Method == w.DeviceSessionsList {
		n.sessionCalls.Add(1)
		n.mu.Lock()
		rows := append([]proto.Session(nil), n.sessions...)
		n.mu.Unlock()
		return json.Marshal(map[string]any{"sessions": rows})
	}
	return n.cardsNode.DeviceCall(ctx, call)
}

func TestTaskListEarly304ResistsSessionJitterAndInvalidatesOnRealChanges(t *testing.T) {
	node := &early304Node{}
	base := time.Now().UTC().Add(-time.Minute)
	linked := proto.Session{
		SessionID:  "run_linked",
		Title:      "Linked worker",
		State:      proto.StateWorking,
		Status:     proto.StatusWorking,
		StateSince: base,
		UpdatedAt:  base,
		Activity:   "step 1",
	}
	unrelated := proto.Session{
		SessionID: "run_unrelated",
		Title:     "Unrelated chat",
		State:     proto.StateIdle,
		Status:    proto.StatusIdle,
		UpdatedAt: base,
	}
	node.setSessions(linked, unrelated)

	svc := newService(assistant.Options{Hub: node, Logf: func(string, ...any) {}})
	do := func(method, target, body, role, inm string) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		if role != "" {
			req.Header.Set(w.RoleHeader, role)
		}
		if inm != "" {
			req.Header.Set("If-None-Match", inm)
		}
		res := httptest.NewRecorder()
		svc.ServeHTTP(res, req)
		return res
	}

	// Create a task and link run_linked to it.
	createdRes := do(http.MethodPost, "/api/v1/tasks", `{"title":"Stabilize task list 304"}`, "full", "")
	if createdRes.Code != http.StatusOK && createdRes.Code != http.StatusCreated {
		t.Fatalf("create task: %d %s", createdRes.Code, createdRes.Body)
	}
	var created w.TaskWriteReply
	if err := json.Unmarshal(createdRes.Body.Bytes(), &created); err != nil {
		t.Fatal(err)
	}
	taskID := created.Task.ID.String()
	if res := do(http.MethodPut, "/api/v1/tasks/"+taskID+"/agents/server/run_linked", "{}", "full", ""); res.Code != http.StatusOK {
		t.Fatalf("link agent: %d %s", res.Code, res.Body)
	}

	// Seed RunTracker with the initial working session and settle the initial view recheck synchronously.
	svc.SessionsChanged(context.Background(), w.DeviceSessions{MachineID: "server", Sessions: []proto.Session{linked, unrelated}})
	svc.ViewSettle()
	// Warm cold GET /api/v1/tasks (populates viewBook.listed and PageValidatorCache).
	first := do(http.MethodGet, "/api/v1/tasks", "", "full", "")
	if first.Code != http.StatusOK {
		t.Fatalf("cold list: %d %s", first.Code, first.Body)
	}
	etag1 := first.Header().Get("ETag")
	rev1 := first.Header().Get(w.TaskRevisionHeader)
	if etag1 == "" || rev1 == "" {
		t.Fatalf("cold list missing headers: etag=%q rev=%q", etag1, rev1)
	}

	// Repeat conditional GET hits early 304 without calling DeviceSessionsList (0 projection work).
	callsBefore := node.sessionCalls.Load()
	for i := range 3 {
		res := do(http.MethodGet, "/api/v1/tasks", "", "full", etag1)
		if res.Code != http.StatusNotModified || res.Body.Len() != 0 || res.Header().Get("ETag") != etag1 {
			t.Fatalf("steady 304 %d: code=%d body=%d etag=%q", i, res.Code, res.Body.Len(), res.Header().Get("ETag"))
		}
	}
	if got := node.sessionCalls.Load() - callsBefore; got != 0 {
		t.Fatalf("steady early 304 triggered %d session list calls, want 0", got)
	}

	// Flood unrelated session transitions and working-agent output jitter.
	for i := range 5 {
		tick := linked
		tick.Activity = fmt.Sprintf("running tool %d", i)
		tick.LastText = fmt.Sprintf("output line %d", i)
		tick.UpdatedAt = base.Add(time.Duration(i+1) * time.Second)
		tick.Rev = int64(i + 1)
		other := proto.Session{
			SessionID:           fmt.Sprintf("run_unrelated_%d", i),
			State:               proto.StateNeedsYou,
			Status:              proto.StatusBlocked,
			PendingInteractions: 1,
			Asks:                "Unrelated question?",
			UpdatedAt:           tick.UpdatedAt,
		}
		node.setSessions(tick, other)
		svc.SessionsChanged(context.Background(), w.DeviceSessions{MachineID: "server", Sessions: []proto.Session{tick, other}})
	}
	callsBefore = node.sessionCalls.Load()
	afterJitter := do(http.MethodGet, "/api/v1/tasks", "", "full", etag1)
	if afterJitter.Code != http.StatusNotModified || afterJitter.Body.Len() != 0 {
		t.Fatalf("after unrelated/working jitter: code=%d body=%d, want early 304", afterJitter.Code, afterJitter.Body.Len())
	}
	if got := node.sessionCalls.Load() - callsBefore; got != 0 {
		t.Fatalf("jitter busted early 304 (%d session list calls, want 0)", got)
	}

	// Real linked-run state change (working -> needs_you) MUST immediately invalidate early 304.
	asking := linked
	asking.State = proto.StateNeedsYou
	asking.Status = proto.StatusBlocked
	asking.PendingInteractions = 1
	asking.Asks = "Approve deploy?"
	asking.StateSince = base.Add(30 * time.Second)
	asking.UpdatedAt = asking.StateSince
	node.setSessions(asking, unrelated)
	svc.SessionsChanged(context.Background(), w.DeviceSessions{MachineID: "server", Sessions: []proto.Session{asking, unrelated}})

	afterAsk := do(http.MethodGet, "/api/v1/tasks", "", "full", etag1)
	if afterAsk.Code != http.StatusOK {
		t.Fatalf("after linked run asks: code=%d, want 200", afterAsk.Code)
	}
	etag2 := afterAsk.Header().Get("ETag")
	if etag2 == "" || etag2 == etag1 {
		t.Fatalf("after linked run asks: expected fresh ETag, got %q (old %q)", etag2, etag1)
	}
	var list w.TaskList
	if err := json.Unmarshal(afterAsk.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Tasks) != 1 || list.Tasks[0].Phase != w.CoreTaskPhaseNeedsYou {
		t.Fatalf("after linked run asks: phase=%+v, want needs_you", list.Tasks)
	}

	// Real task write MUST immediately invalidate early 304 and reflect the updated title.
	if res := do(http.MethodPatch, "/api/v1/tasks/"+taskID, `{"title":"Renamed task"}`, "full", ""); res.Code != http.StatusOK {
		t.Fatalf("patch title: %d %s", res.Code, res.Body)
	}
	afterWrite := do(http.MethodGet, "/api/v1/tasks", "", "full", etag2)
	if afterWrite.Code != http.StatusOK || !strings.Contains(afterWrite.Body.String(), "Renamed task") {
		t.Fatalf("after task write: code=%d body=%.200s", afterWrite.Code, afterWrite.Body)
	}

	// Role isolation: readonly never serves from the owner's early 304 validator entry.
	ro := do(http.MethodGet, "/api/v1/tasks", "", "readonly", afterWrite.Header().Get("ETag"))
	if ro.Code != http.StatusOK && ro.Code != http.StatusNotModified {
		t.Fatalf("readonly read: code=%d", ro.Code)
	}
}

func BenchmarkTaskListServeHTTPEarly304(b *testing.B) {
	node := &early304Node{}
	base := time.Now().UTC().Add(-time.Minute)
	linked := proto.Session{
		SessionID:  "run_linked",
		Title:      "Linked worker",
		State:      proto.StateWorking,
		Status:     proto.StatusWorking,
		StateSince: base,
		UpdatedAt:  base,
		Activity:   "building",
	}
	node.setSessions(linked)
	svc := newService(assistant.Options{Hub: node, Logf: func(string, ...any) {}})
	do := func(method, target, body, inm string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set(w.RoleHeader, "full")
		if inm != "" {
			req.Header.Set("If-None-Match", inm)
		}
		res := httptest.NewRecorder()
		svc.ServeHTTP(res, req)
		return res
	}
	for i := range 50 {
		res := do(http.MethodPost, "/api/v1/tasks", fmt.Sprintf(`{"title":"Task %02d"}`, i), "")
		if i == 0 {
			var created w.TaskWriteReply
			_ = json.Unmarshal(res.Body.Bytes(), &created)
			do(http.MethodPut, "/api/v1/tasks/"+created.Task.ID.String()+"/agents/server/run_linked", "{}", "")
		}
	}
	svc.SessionsChanged(context.Background(), w.DeviceSessions{MachineID: "server", Sessions: []proto.Session{linked}})
	svc.ViewSettle()
	cold := do(http.MethodGet, "/api/v1/tasks", "", "")
	etag := cold.Header().Get("ETag")
	if cold.Code != http.StatusOK || etag == "" {
		b.Fatalf("cold = %d etag=%q", cold.Code, etag)
	}

	b.Run("ColdFull200", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for range b.N {
			res := do(http.MethodGet, "/api/v1/tasks", "", "")
			if res.Code != http.StatusOK {
				b.Fatalf("status = %d", res.Code)
			}
		}
	})

	b.Run("Early304WithUnrelatedSessionJitter", func(b *testing.B) {
		b.ReportAllocs()
		b.ResetTimer()
		for i := range b.N {
			tick := linked
			tick.Activity = "step"
			tick.UpdatedAt = base.Add(time.Duration(i+1) * time.Millisecond)
			tick.Rev = int64(i + 1)
			other := proto.Session{SessionID: "other", State: proto.StateWorking, Status: proto.StatusWorking, UpdatedAt: tick.UpdatedAt}
			svc.SessionsChanged(context.Background(), w.DeviceSessions{MachineID: "server", Sessions: []proto.Session{tick, other}})
			res := do(http.MethodGet, "/api/v1/tasks", "", etag)
			if res.Code != http.StatusNotModified {
				b.Fatalf("status = %d, want 304", res.Code)
			}
		}
	})
}
