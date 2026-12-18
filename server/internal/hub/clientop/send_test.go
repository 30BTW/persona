package clientop

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestSendWait(t *testing.T) {
	if switchSendWait < 8*time.Minute {
		t.Errorf("the hub waits %v, less than the node's checks (1 min), handoff and switch to the other engine (5½ min) with a margin", switchSendWait)
	}
	for _, tc := range []struct {
		p    map[string]any
		s    proto.Session
		want time.Duration
	}{
		{map[string]any{"text": "hi"}, proto.Session{Status: proto.StatusIdle}, 90 * time.Second},
		{map[string]any{"text": "hi"}, proto.Session{Status: proto.StatusOffline}, 5 * time.Minute},
		{map[string]any{"text": "continue"}, proto.Session{Agent: "claude", Status: proto.StatusIdle, PaneID: "p1"}, proto.LauncherRefreshSendWait},
		{map[string]any{"text": "continue"}, proto.Session{Agent: "codex", Status: proto.StatusIdle, PaneID: "p1"}, 90 * time.Second},
		// a switch picked a moment ago, not on the cached row yet: the request says so
		{map[string]any{"text": "hi", "apply_switch": true}, proto.Session{Status: proto.StatusIdle}, switchSendWait},
	} {
		if got := SendWait(tc.p, tc.s); got != tc.want {
			t.Errorf("SendWait(%v, %s) = %v, want %v", tc.p, tc.s.Status, got, tc.want)
		}
	}
}

func TestConvergeSendResult(t *testing.T) {
	for _, tc := range []struct {
		name          string
		status        int
		body          string
		wantState     proto.MessageSendStatus
		wantForget    bool
		wantDelivered string
	}{
		{"delivered", http.StatusOK, `{}`, proto.MessageSendDelivered, false, ""},
		{"kept", http.StatusAccepted, `{"delivered":"later"}`, proto.MessageSendKept, false, "later"},
		{"confirmed none", http.StatusServiceUnavailable, `{"code":"receipt_unavailable","delivered":"none"}`, proto.MessageSendFailed, true, "none"},
		{"conflict refusal", http.StatusConflict, `{"code":"runtime_error","error":"paused"}`, proto.MessageSendFailed, true, ""},
		{"explicit unknown", http.StatusBadGateway, `{"code":"timeout","delivered":"unknown"}`, proto.MessageSendUnknown, false, "unknown"},
		{"yes with error stays unknown", http.StatusConflict, `{"delivered":"yes"}`, proto.MessageSendUnknown, false, "yes"},
		{"504 timeout without delivered converges unknown", http.StatusGatewayTimeout, `{"code":"timeout","error":"deadline exceeded"}`, proto.MessageSendUnknown, false, "unknown"},
		{"503 without delivered converges unknown", http.StatusServiceUnavailable, `{"error":"service unavailable"}`, proto.MessageSendUnknown, false, "unknown"},
		{"502 without delivered converges unknown", http.StatusBadGateway, `{"code":"node_unreachable"}`, proto.MessageSendUnknown, false, "unknown"},
		{"408 request timeout converges unknown", http.StatusRequestTimeout, `{"code":"timeout"}`, proto.MessageSendUnknown, false, "unknown"},
		{"500 non-json converges unknown", http.StatusInternalServerError, ``, proto.MessageSendUnknown, false, "unknown"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, outBody, forget := ConvergeSendResult(tc.status, []byte(tc.body))
			if state != tc.wantState || forget != tc.wantForget {
				t.Fatalf("ConvergeSendResult(%d, %s) = (%q, forget=%v), want (%q, forget=%v)",
					tc.status, tc.body, state, forget, tc.wantState, tc.wantForget)
			}
			var decoded struct {
				Delivered string `json:"delivered"`
			}
			_ = json.Unmarshal(outBody, &decoded)
			if decoded.Delivered != tc.wantDelivered {
				t.Fatalf("ConvergeSendResult(%d, %s) body delivered = %q (body=%s), want %q",
					tc.status, tc.body, decoded.Delivered, string(outBody), tc.wantDelivered)
			}
		})
	}
}
