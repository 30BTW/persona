package hub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/hub/clientop/clientoptest"
	"github.com/nwverse/persona/server/internal/hub/taskcaps"
)

type reclaimingStore struct{ *clientOpsStore }

func (s reclaimingStore) ReclaimClientOp(_ context.Context, id string) (bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	op, ok := s.ops[id]
	if !ok || op.State != "unknown" {
		return false, nil
	}
	op.State = "pending"
	s.ops[id] = op
	return true, nil
}
func TestMeetingBodyIDReceipts(t *testing.T) {
	store := reclaimingStore{&clientOpsStore{ops: map[string]db.ClientOp{}}}
	clientoptest.CheckNoReceiptStore(t, (&Hub{}).withBodyIDReceipt)
	clientoptest.CheckBodyIDReceipts(t, (&Hub{store: store}).withBodyIDReceipt, string(assistantwire.RecordingJustMeKind), string(assistantwire.RecordingFollowupKind), func() {
		store.mu.Lock()
		defer store.mu.Unlock()
		for id, op := range store.ops {
			if assistantwire.OperationKind(op.Kind) == assistantwire.RecordingFollowupKind {
				op.State, op.Result = "unknown", nil
				store.ops[id] = op
			}
		}
	})
}
func TestExtensionMeetingReceiptsStayWithSelectedManager(t *testing.T) {
	h, _, mux := newReceiptHub(t)
	h.bus.idents = &memIdents{}
	busMux := http.NewServeMux()
	h.busRoutes(busMux)
	srv := httptest.NewServer(busMux)
	t.Cleanup(srv.Close)
	assistant := connectFakeManager(t, h, srv, assistantwire.AssistantID)
	const otherID = "m-c5bmeeting"
	other := connectFakeManager(t, h, srv, otherID)
	t.Cleanup(func() {
		for _, c := range h.stopBus() {
			_ = c.ws.CloseNow()
		}
	})
	report := &extwire.Report{APIs: []extwire.APIPrefix{{Prefix: "recordings", Routes: []string{"POST /{id}/just-me"}}}}
	h.keepExtReport(assistantwire.AssistantID, report)
	h.keepExtReport(otherID, report)
	path := "/api/v1/recordings/0f8fad5b-d9cb-469f-a165-70867728950e/just-me"
	type answer struct{ Who, Code string }
	send := func(manager, body string, viaHeader ...bool) (int, answer) {
		return clientoptest.PostManagerJSON[answer](t, mux, h.cfg.Token, path, body, manager, len(viaHeader) > 0 && viaHeader[0])
	}
	bodyA := `{"id":"a0000000-0000-4000-8000-000000000011","text":"hello"}`
	if code, out := send("", bodyA); code != http.StatusOK || out.Who != assistantwire.AssistantID || assistant.accepts.Load() != 1 {
		t.Fatalf("assistant first: %d %v, calls=%d", code, out, assistant.accepts.Load())
	}
	if code, _ := send("", bodyA); code != http.StatusOK || assistant.accepts.Load() != 1 {
		t.Fatalf("assistant retry: %d, calls=%d", code, assistant.accepts.Load())
	}
	if code, out := send("", `{"id":"a0000000-0000-4000-8000-000000000011","text":"changed"}`); code != http.StatusConflict || out.Code != "op_id_reused" || assistant.accepts.Load() != 1 {
		t.Fatalf("assistant conflicting body: %d %v, calls=%d", code, out, assistant.accepts.Load())
	}
	for _, viaHeader := range []bool{true, false} {
		if code, out := send(otherID, bodyA, viaHeader); code != http.StatusConflict || out.Code != "op_id_reused" {
			t.Fatalf("same body id on another manager (header=%v): %d %v", viaHeader, code, out)
		}
	}
	if other.accepts.Load() != 0 || assistant.accepts.Load() != 1 {
		t.Fatalf("cross-manager replay ran a manager: assistant=%d other=%d", assistant.accepts.Load(), other.accepts.Load())
	}
	bodyB := `{"id":"b0000000-0000-4000-8000-000000000011","text":"hello"}`
	if code, out := send(otherID, bodyB); code != http.StatusOK || out.Who != otherID || other.accepts.Load() != 1 {
		t.Fatalf("other first: %d %v, calls=%d", code, out, other.accepts.Load())
	}
	if code, _ := send(otherID, bodyB); code != http.StatusOK || other.accepts.Load() != 1 || assistant.accepts.Load() != 1 {
		t.Fatalf("other retry crossed managers: assistant=%d other=%d", assistant.accepts.Load(), other.accepts.Load())
	}
}
func TestRecordingC5dManagerOwnership(t *testing.T) {
	h, _, mux := newReceiptHub(t)
	h.bus.idents = &memIdents{}
	busMux := http.NewServeMux()
	h.busRoutes(busMux)
	srv := httptest.NewServer(busMux)
	t.Cleanup(srv.Close)
	assistant := connectFakeManager(t, h, srv, assistantwire.AssistantID)
	const otherID = "m-c5downer"
	other := connectFakeManager(t, h, srv, otherID)
	t.Cleanup(func() {
		for _, c := range h.stopBus() {
			_ = c.ws.CloseNow()
		}
	})
	report := &extwire.Report{APIs: []extwire.APIPrefix{{Prefix: "recordings", Routes: []string{"POST /{id}/just-me"}}}}
	h.keepExtReport(otherID, report) // deliberately no announcement for the default/native Manager
	path := "/api/v1/recordings/0f8fad5b-d9cb-469f-a165-70867728950e/just-me"
	body := `{"id":"d0000000-0000-4000-8000-000000000011","text":"hello"}`
	code, answer := clientoptest.PostManagerJSON[struct {
		Who  string `json:"who"`
		Code string `json:"code"`
	}](t, mux, h.cfg.Token, path, body, "", false)
	if code != http.StatusOK {
		t.Fatalf("status=%d answer=%+v", code, answer)
	}
	if answer.Who != assistantwire.AssistantID {
		t.Fatalf("routing answer=%+v", answer)
	}
	httpCalls := func(f *fakeManager) (n int) {
		for {
			select {
			case <-f.got:
				n++
			default:
				return n
			}
		}
	}
	if n := httpCalls(assistant); n != 1 {
		t.Fatalf("native Manager calls=%d, want 1", n)
	}
	if n := httpCalls(other); n != 0 {
		t.Fatalf("other Manager calls=%d, want 0", n)
	}
	if other.accepts.Load() != 0 {
		t.Fatalf("other extension accepts=%d", other.accepts.Load())
	}
}
func TestNativeMeetingReceiptsBindResolvedManager(t *testing.T) {
	h, _, mux := newReceiptHub(t)
	h.bus.idents = &memIdents{}
	busMux := http.NewServeMux()
	h.busRoutes(busMux)
	srv := httptest.NewServer(busMux)
	t.Cleanup(srv.Close)
	assistant := connectFakeManager(t, h, srv, assistantwire.AssistantID)
	const otherID = "m-c5cnativemeeting"
	other := connectFakeManager(t, h, srv, otherID)
	t.Cleanup(func() {
		for _, c := range h.stopBus() {
			_ = c.ws.CloseNow()
		}
	})
	type answer struct {
		Who  string `json:"who"`
		Code string `json:"code"`
	}
	send := func(t *testing.T, route, body, manager string, viaHeader bool) (int, answer) {
		t.Helper()
		return clientoptest.PostManagerJSON[answer](t, mux, h.cfg.Token, route, body, manager, viaHeader)
	}
	httpCalls := func(f *fakeManager) (n int) {
		for {
			select {
			case <-f.got:
				n++
			default:
				return n
			}
		}
	}
	for i, tc := range []struct {
		kind  string
		route string
	}{
		{string(assistantwire.RecordingJustMeKind), "/api/v1/recordings/0f8fad5b-d9cb-469f-a165-70867728950e/just-me"},
		{string(assistantwire.RecordingFollowupKind), "/api/v1/recordings/0f8fad5b-d9cb-469f-a165-70867728950e/followup"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			opID := fmt.Sprintf("c0000000-0000-4000-8000-%012d", i+1)
			body := `{"id":"` + opID + `","text":"hello"}`
			if code, out := send(t, tc.route, body, "m-not-a-manager", true); code != http.StatusNotFound || out.Code != "no_manager" {
				t.Fatalf("invalid target: %d %+v", code, out)
			}
			if n := httpCalls(other); n != 0 {
				t.Fatalf("invalid target reached the second manager %d times", n)
			}
			if code, out := send(t, tc.route, body, assistantwire.AssistantID, true); code != http.StatusOK || out.Who != assistantwire.AssistantID {
				t.Fatalf("first: %d %+v", code, out)
			}
			if n := httpCalls(assistant); n != 1 {
				t.Fatalf("first reached assistant %d times", n)
			}
			if code, out := send(t, tc.route, body, assistantwire.AssistantID, false); code != http.StatusOK || out.Who != assistantwire.AssistantID {
				t.Fatalf("same-target replay: %d %+v", code, out)
			}
			if n := httpCalls(assistant); n != 0 {
				t.Fatalf("replay reached assistant again: %d", n)
			}
			for _, viaHeader := range []bool{true, false} {
				if code, out := send(t, tc.route, body, otherID, viaHeader); code != http.StatusConflict || out.Code != "op_id_reused" {
					t.Fatalf("changed target (header=%v): %d %+v", viaHeader, code, out)
				}
			}
			if n := httpCalls(other); n != 0 {
				t.Fatalf("changed target reached second manager %d times", n)
			}
			if n := httpCalls(assistant); n != 0 {
				t.Fatalf("changed target replayed assistant %d times", n)
			}
		})
	}
}
func TestMeetingJustMeReceiptReplaysFailures(t *testing.T) {
	clientoptest.CheckBodyIDFailureReplays(t, string(assistantwire.RecordingJustMeKind), func() clientoptest.BodyIDFailureHarness {
		return clientoptest.BodyIDFailureHarness{Wrap: (&Hub{store: reclaimingStore{&clientOpsStore{ops: map[string]db.ClientOp{}}}}).withBodyIDReceipt, Calls: &atomic.Int32{}}
	})
}

// recordingGateStore counts reclaim calls and can refuse them without flipping the op.
type recordingGateStore struct {
	*clientOpsStore
	reclaimCalls atomic.Int32
	take         bool
}

func (s *recordingGateStore) ReclaimClientOp(_ context.Context, id string) (bool, error) {
	s.reclaimCalls.Add(1)
	if !s.take {
		return false, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	op, ok := s.ops[id]
	if !ok || op.State != "unknown" {
		return false, nil
	}
	op.State = "pending"
	s.ops[id] = op
	return true, nil
}

// An unknown follow-up is re-run only while recording is not explicitly switched off. An enabled provider that is
// still loading, a report that has not arrived, and a legacy manager without the modules marker all keep the old
// behavior: the restarted op is reclaimed and the call runs again.
//
// The switch is the bound manager's own: another manager's opposite choice never decides it.
func TestMeetingFollowupRerunGate(t *testing.T) {
	t.Run("assistant", func(t *testing.T) { checkMeetingFollowupRerunGate(t, assistantwire.AssistantID, "m-other") })
	t.Run("another manager", func(t *testing.T) { checkMeetingFollowupRerunGate(t, "m-other", assistantwire.AssistantID) })
}

func checkMeetingFollowupRerunGate(t *testing.T, bound, other string) {
	for _, tc := range []struct {
		name      string
		marker    bool
		reportOn  *bool
		wantRerun bool
	}{
		{"explicit off", true, boolPtr(false), false},
		{"enabled but loading", true, boolPtr(true), true},
		{"report not arrived", true, nil, true},
		{"legacy manager", false, boolPtr(false), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newTestHub(t)
			store := &recordingGateStore{clientOpsStore: &clientOpsStore{ops: map[string]db.ClientOp{}}, take: true}
			h.store = store
			features := []string{}
			if tc.marker {
				features = []string{taskcaps.ModulesMarker}
			}
			helloManager(t, h, bound, features...)
			if tc.reportOn != nil {
				h.keepExtReport(bound, recordingReport(*tc.reportOn))
			}
			helloManager(t, h, other, taskcaps.ModulesMarker)
			h.keepExtReport(other, recordingReport(!tc.wantRerun))

			var calls atomic.Int32
			next := func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"created":true}`))
			}
			handler := h.withBodyIDReceipt(string(assistantwire.RecordingFollowupKind), next)
			const body = `{"id":"b0000000-0000-4000-8000-000000000001","text":"draft it"}`
			post := func() *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPost, "/api/v1/recordings/0f8fad5b-d9cb-469f-a165-70867728950e/followup", strings.NewReader(body))
				req = withManager(req, bound)
				rec := httptest.NewRecorder()
				handler(rec, req)
				return rec
			}
			if rec := post(); rec.Code != http.StatusOK || calls.Load() != 1 {
				t.Fatalf("first call: %d %d", rec.Code, calls.Load())
			}
			store.mu.Lock()
			for id, op := range store.ops {
				if assistantwire.OperationKind(op.Kind) != assistantwire.RecordingFollowupKind {
					continue
				}
				op.State = "unknown"
				op.RecoveredAt = nil
				op.Result = json.RawMessage(`{"status":200,"body":""}`)
				store.ops[id] = op
			}
			store.mu.Unlock()

			rec := post()
			if tc.wantRerun {
				if calls.Load() != 2 || store.reclaimCalls.Load() != 1 {
					t.Fatalf("want rerun: calls=%d reclaim=%d code=%d", calls.Load(), store.reclaimCalls.Load(), rec.Code)
				}
				return
			}
			if calls.Load() != 1 || store.reclaimCalls.Load() != 0 {
				t.Fatalf("want no rerun: calls=%d reclaim=%d code=%d body=%s", calls.Load(), store.reclaimCalls.Load(), rec.Code, rec.Body.String())
			}
			if rec.Code != http.StatusOK {
				t.Fatalf("recorded result should replay without a new run: %d %s", rec.Code, rec.Body.String())
			}
		})
	}
}

func boolPtr(v bool) *bool { return &v }

func recordingReport(on bool) *extwire.Report {
	return &extwire.Report{Modules: []extwire.ModuleProvider{{ID: extwire.ModuleID("recording"), On: on}}}
}

// TestReceiptFeatureGateIsGeneric declares a fictional receipt in the contract table and proves the Hub gates its
// restart rerun by the declared feature alone: no Hub feature branch is needed. The fictional capability has no
// extension-module registry entry, so the hello marker + capability presence is the authoritative built-in rule.
func TestReceiptFeatureGateIsGeneric(t *testing.T) {
	const kind = "fictional_receipt"
	const feature = "fictional_feature"
	assistantwire.BodyIDReceipts[kind] = assistantwire.BodyIDReceipt{
		Kind: kind, Feature: feature, ManagerBound: true, MayRerun: true, ReplayUnknown: true, RetryWhenOffline: true,
	}
	t.Cleanup(func() { delete(assistantwire.BodyIDReceipts, kind) })

	for _, on := range []bool{false, true} {
		name := "off"
		if on {
			name = "on"
		}
		t.Run(name, func(t *testing.T) {
			h := newTestHub(t)
			store := &recordingGateStore{clientOpsStore: &clientOpsStore{ops: map[string]db.ClientOp{}}, take: true}
			h.store = store
			conn := helloManager(t, h, assistantwire.AssistantID, taskcaps.ModulesMarker)
			if on {
				h.bus.mu.Lock()
				conn.presence.Capabilities = []string{feature}
				h.bus.mu.Unlock()
			}

			var calls atomic.Int32
			next := func(w http.ResponseWriter, _ *http.Request) {
				calls.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"created":true}`))
			}
			handler := h.withBodyIDReceipt(kind, next)
			const body = `{"id":"c0000000-0000-4000-8000-000000000001","text":"hello"}`
			post := func() *httptest.ResponseRecorder {
				req := httptest.NewRequest(http.MethodPost, "/api/v1/fictional/route", strings.NewReader(body))
				req = withManager(req, assistantwire.AssistantID)
				rec := httptest.NewRecorder()
				handler(rec, req)
				return rec
			}
			if rec := post(); rec.Code != http.StatusOK || calls.Load() != 1 {
				t.Fatalf("first call: %d calls=%d", rec.Code, calls.Load())
			}
			store.mu.Lock()
			for id, op := range store.ops {
				op.State = "unknown"
				op.RecoveredAt = nil
				op.Result = json.RawMessage(`{"status":200,"body":""}`)
				store.ops[id] = op
			}
			store.mu.Unlock()

			rec := post()
			if on {
				if calls.Load() != 2 || store.reclaimCalls.Load() != 1 {
					t.Fatalf("feature on: calls=%d reclaim=%d", calls.Load(), store.reclaimCalls.Load())
				}
				return
			}
			if calls.Load() != 1 || store.reclaimCalls.Load() != 0 {
				t.Fatalf("feature off: calls=%d reclaim=%d code=%d", calls.Load(), store.reclaimCalls.Load(), rec.Code)
			}
			if rec.Code != http.StatusOK {
				t.Fatalf("recorded result should replay: %d %s", rec.Code, rec.Body.String())
			}
		})
	}
}
