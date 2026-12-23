package extmgr

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/meetingbook"
	"pgregory.net/rapid"
)

type c5eRoomBackendFake struct {
	c5eRoomToolBackend
	calls int
}

func (f *c5eRoomBackendFake) EarlierRoomTool(context.Context, meetingbook.RoomToolDataRequest) (meetingbook.RoomToolDataResult, error) {
	f.calls++
	return meetingbook.RoomToolDataResult{Text: `{"earlier_meetings":[]}`}, nil
}

func TestC5eRoomDataRequiresCurrentRunGeneration(t *testing.T) {
	bridge := &sessionBridge{grants: map[string]*bridgeGrant{}, seqByExt: map[string]uint64{}}
	backend := &c5eRoomBackendFake{}
	bridge.setC5c2Backend(backend)
	generation := uint64(7)
	bridge.setC5c2ProcessGeneration(func() uint64 { return generation })
	_, token := bridge.issue(recordingExtensionID)
	bridge.bindRunGeneration(recordingExtensionID, 7)

	call := func(token, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, c5eRoomEarlierPath, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		bridge.handleC5eRoomTool(w, req, "earlier")
		return w
	}
	body := `{"recording_id":"rec-1","args":{"query":"ship"}}`
	if w := call(token, body); w.Code != http.StatusOK || backend.calls != 1 {
		t.Fatalf("current generation: status=%d body=%s calls=%d", w.Code, w.Body.String(), backend.calls)
	}

	generation = 8
	if w := call(token, body); w.Code != http.StatusForbidden {
		t.Fatalf("stale generation: status=%d body=%s", w.Code, w.Body.String())
	}
	if backend.calls != 1 {
		t.Fatalf("stale generation reached the backend %d times", backend.calls-1)
	}
	generation = 0
	if w := call(token, body); w.Code != http.StatusForbidden {
		t.Fatalf("zero current generation: status=%d body=%s", w.Code, w.Body.String())
	}
	generation = 7
	bridge.mu.Lock()
	for _, grant := range bridge.grants {
		if grant.extID == recordingExtensionID {
			grant.runGeneration = 0
		}
	}
	bridge.mu.Unlock()
	if w := call(token, body); w.Code != http.StatusForbidden {
		t.Fatalf("zero bound generation: status=%d body=%s", w.Code, w.Body.String())
	}
	bridge.bindRunGeneration(recordingExtensionID, 7)

	_, otherToken := bridge.issue("other-extension")
	if w := call(otherToken, body); w.Code != http.StatusForbidden {
		t.Fatalf("other extension: status=%d body=%s", w.Code, w.Body.String())
	}
	generation = 7
	if w := call(token, `{"recording_id":"","args":{}}`); w.Code != http.StatusBadRequest {
		t.Fatalf("missing recording id: status=%d body=%s", w.Code, w.Body.String())
	}
}

// TestRapidC5eRoomGenerationGate checks the gate's complete oracle over independent uint64 generations: a room read
// reaches the backend exactly when both generations are nonzero and equal. The fixed zero/stale examples above are
// the retained regressions for the boundary cases.
func TestRapidC5eRoomGenerationGate(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		bound := rapid.Uint64().Draw(rt, "bound")
		current := rapid.Uint64().Draw(rt, "current")
		bridge := &sessionBridge{grants: map[string]*bridgeGrant{}, seqByExt: map[string]uint64{}}
		backend := &c5eRoomBackendFake{}
		bridge.setC5c2Backend(backend)
		bridge.setC5c2ProcessGeneration(func() uint64 { return current })
		_, token := bridge.issue(recordingExtensionID)
		bridge.bindRunGeneration(recordingExtensionID, bound)

		req := httptest.NewRequest(http.MethodPost, c5eRoomEarlierPath,
			strings.NewReader(`{"recording_id":"rec-1","args":{}}`))
		req.Header.Set("Authorization", "Bearer "+token)
		w := httptest.NewRecorder()
		bridge.handleC5eRoomTool(w, req, "earlier")

		allowed := bound != 0 && current != 0 && bound == current
		if allowed && (w.Code != http.StatusOK || backend.calls != 1) {
			rt.Fatalf("equal nonzero generations (%d,%d): status=%d calls=%d body=%s",
				bound, current, w.Code, backend.calls, w.Body.String())
		}
		if !allowed && (w.Code != http.StatusForbidden || backend.calls != 0) {
			rt.Fatalf("rejected generations (%d,%d): status=%d calls=%d body=%s",
				bound, current, w.Code, backend.calls, w.Body.String())
		}
	})
}
