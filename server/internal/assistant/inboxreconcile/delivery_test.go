package inboxreconcile_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	w "github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/modapi"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

func TestSessionSendGone(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"db ErrConversationDeleted", db.ErrConversationDeleted, true},
		{"wrapped ErrConversationDeleted", fmt.Errorf("send: %w", db.ErrConversationDeleted), true},
		{"rpc not_found", &rpc.Error{Code: proto.CodeNotFound, Message: "missing"}, true},
		{"wrapped rpc not_found", fmt.Errorf("call: %w", &rpc.Error{Code: proto.CodeNotFound, Message: "missing"}), true},
		{"rpc conversation_deleted", &rpc.Error{Code: "conversation_deleted", Message: "deleted"}, true},
		{"rpc session_gone", &rpc.Error{Code: "session_gone", Message: "gone"}, true},
		{"rpc session_not_found", &rpc.Error{Code: "session_not_found", Message: "not found"}, true},
		{"rpc session_unreadable code", &rpc.Error{Code: proto.NotFoundSessionUnreadable, Message: "unreadable"}, true},
		{"rpc not_found with session_unreadable reason", &rpc.Error{
			Code:    proto.CodeNotFound,
			Message: "Failed to read session",
			Data:    json.RawMessage(`{"delivered":"none","retryable":false,"reason":"session_unreadable"}`),
		}, true},
		{"rpc internal with session_unreadable reason", &rpc.Error{
			Code:    "internal",
			Message: "read failed",
			Data:    json.RawMessage(`{"retryable":false,"reason":"session_unreadable"}`),
		}, true},
		{"rpc unknown with confirmed_missing", &rpc.Error{
			Code:    "unknown",
			Message: "missing",
			Data:    json.RawMessage(`{"confirmed_missing":true}`),
		}, true},
		{"rpc unknown with unknown_session reason", &rpc.Error{
			Code:    "unknown",
			Message: "missing",
			Data:    json.RawMessage(`{"reason":"unknown_session"}`),
		}, true},
		{"rpc empty code with session_gone message", &rpc.Error{Message: "bridge: session_gone"}, true},
		{"plain session_unreadable", errors.New("runtime: session_unreadable"), true},
		{"plain conversation_deleted", errors.New("conversation_deleted"), true},
		{"plain session_not_found", errors.New("session_not_found"), true},
		{"plain session_gone", errors.New("session_gone"), true},

		// Transient failures and unrelated refusals MUST NOT be classified as session gone.
		{"deadline exceeded", context.DeadlineExceeded, false},
		{"canceled", context.Canceled, false},
		{"rpc ErrClosed", rpc.ErrClosed, false},
		{"rpc ErrDropped", rpc.ErrDropped, false},
		{"rpc timeout", &rpc.Error{Code: "timeout", Message: "timed out"}, false},
		{"rpc deadline_exceeded", &rpc.Error{Code: "deadline_exceeded", Message: "deadline"}, false},
		{"rpc unavailable", &rpc.Error{Code: "unavailable", Message: "node offline"}, false},
		{"rpc canceled", &rpc.Error{Code: "canceled", Message: "canceled"}, false},
		{"rpc internal", &rpc.Error{Code: "internal", Message: "temporary failure"}, false},
		{"rpc machine_offline", &rpc.Error{Code: "machine_offline", Message: "offline"}, false},
		{"rpc conversation_busy", &rpc.Error{Code: "conversation_busy", Message: "busy"}, false},
		{"rpc launcher_incompatible", &rpc.Error{Code: proto.CodeLauncherIncompatible, Message: "incompatible launcher"}, false},
		{"rpc launcher_incompatible even with data", &rpc.Error{
			Code:    proto.CodeLauncherIncompatible,
			Message: "session_unreadable",
			Data:    json.RawMessage(`{"retryable":false,"reason":"session_unreadable"}`),
		}, false},
		{"rpc non-retryable bad_request", &rpc.Error{
			Code:    "bad_request",
			Message: "bad payload",
			Data:    json.RawMessage(`{"retryable":false}`),
		}, false},
		{"plain network error", errors.New("connection reset by peer"), false},
		{"plain generic not found", errors.New("file not found"), false},
		{"plain delivery refused", errors.New("delivery refused"), false},
		{"rpc not_found retryable true", &rpc.Error{
			Code:    proto.CodeNotFound,
			Message: "retryable missing",
			Data:    json.RawMessage(`{"retryable":true}`),
		}, false},
		{"rpc not_found session_unreadable retryable true", &rpc.Error{
			Code:    proto.CodeNotFound,
			Message: "retryable unreadable",
			Data:    json.RawMessage(`{"retryable":true,"reason":"session_unreadable"}`),
		}, false},
		{"rpc not_found no_transcript", &rpc.Error{
			Code:    proto.CodeNotFound,
			Message: "no transcript",
			Data:    json.RawMessage(`{"reason":"no_transcript"}`),
		}, false},
		{"rpc not_found confirmed_missing false", &rpc.Error{
			Code:    proto.CodeNotFound,
			Message: "held locally",
			Data:    json.RawMessage(`{"confirmed_missing":false}`),
		}, false},
		{"rpc not_found non-gone reason", &rpc.Error{
			Code:    proto.CodeNotFound,
			Message: "locally held",
			Data:    json.RawMessage(`{"reason":"locally_held"}`),
		}, false},
		{"rpc runtime_away mentioning session_gone", &rpc.Error{Code: "runtime_away", Message: "session_gone"}, false},
		{"rpc machine_offline mentioning conversation_deleted", &rpc.Error{Code: "machine_offline", Message: "conversation_deleted"}, false},
		{"apierr ErrOffline wrapped with gone token", fmt.Errorf("session_gone: %w", apierr.ErrOffline), false},
		{"apierr ErrReconnecting wrapped with gone token", fmt.Errorf("session_unreadable: %w", apierr.ErrReconnecting), false},
		{"rpc ErrClosed wrapped with gone token", fmt.Errorf("session_gone: %w", rpc.ErrClosed), false},
		{"rpc ErrDropped wrapped with gone token", fmt.Errorf("conversation_deleted: %w", rpc.ErrDropped), false},
		{"rpc ErrSuspended", rpc.ErrSuspended, false},
		{"assistantwire ErrNoDevice with gone token", fmt.Errorf("session_not_found: %w", w.ErrNoDevice), false},
		{"assistantwire ErrStaleSnapshot", w.ErrStaleSnapshot, false},
		{"structured wireError non-gone mentioning gone token", testWireErr{code: "machine_offline", msg: "session_gone"}, false},
		{"structured wireError custom non-gone mentioning unreadable", testWireErr{code: "custom_refusal", msg: "session_unreadable"}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := inboxreconcile.SessionSendGone(tc.err); got != tc.want {
				t.Fatalf("SessionSendGone(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

type testWireErr struct {
	code string
	data json.RawMessage
	msg  string
}

func (e testWireErr) Error() string                        { return e.msg }
func (e testWireErr) WireError() (string, json.RawMessage) { return e.code, e.data }

func TestSessionInfoConfirmedMissing(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil means session exists", nil, false},
		{"db ErrConversationDeleted", db.ErrConversationDeleted, true},
		{"rpc conversation_deleted", &rpc.Error{Code: "conversation_deleted"}, true},
		{"rpc session_unreadable code", &rpc.Error{Code: proto.NotFoundSessionUnreadable}, true},
		{"rpc not_found confirmed_missing true", &rpc.Error{
			Code: proto.CodeNotFound,
			Data: json.RawMessage(`{"confirmed_missing":true}`),
		}, true},
		{"rpc not_found unknown_session", &rpc.Error{
			Code: proto.CodeNotFound,
			Data: json.RawMessage(`{"reason":"unknown_session"}`),
		}, true},
		{"rpc not_found session_unreadable", &rpc.Error{
			Code: proto.CodeNotFound,
			Data: json.RawMessage(`{"reason":"session_unreadable","retryable":false}`),
		}, true},
		{"plain unconfirmed not_found (local hold)", &rpc.Error{Code: proto.CodeNotFound, Message: "missing"}, false},
		{"not_found no_transcript", &rpc.Error{
			Code: proto.CodeNotFound,
			Data: json.RawMessage(`{"reason":"no_transcript"}`),
		}, false},
		{"not_found retryable true", &rpc.Error{
			Code: proto.CodeNotFound,
			Data: json.RawMessage(`{"confirmed_missing":true,"retryable":true}`),
		}, false},
		{"not_found confirmed_missing false", &rpc.Error{
			Code: proto.CodeNotFound,
			Data: json.RawMessage(`{"confirmed_missing":false,"reason":"unknown_session"}`),
		}, false},
		{"runtime_away", &rpc.Error{Code: "runtime_away", Message: "away"}, false},
		{"timeout", context.DeadlineExceeded, false},
		{"offline", apierr.ErrOffline, false},
		{"plain untyped string", errors.New("session_unreadable"), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := inboxreconcile.SessionInfoConfirmedMissing(tc.err); got != tc.want {
				t.Fatalf("SessionInfoConfirmedMissing(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestShouldProbeSessionAfterSendError(t *testing.T) {
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{"nil", nil, false},
		{"already gone", &rpc.Error{Code: "session_gone"}, false},
		{"runtime_away", &rpc.Error{Code: "runtime_away"}, false},
		{"machine_offline", &rpc.Error{Code: "machine_offline"}, false},
		{"node_closed", &rpc.Error{Code: "node_closed"}, false},
		{"node_reconnecting", &rpc.Error{Code: "node_reconnecting"}, false},
		{"node_restarting", &rpc.Error{Code: "node_restarting"}, false},
		{"no_device", &rpc.Error{Code: "no_device"}, false},
		{"handover", &rpc.Error{Code: "handover"}, false},
		{"busy", &rpc.Error{Code: "busy"}, false},
		{"conversation_busy", &rpc.Error{Code: "conversation_busy"}, false},
		{"compacting", &rpc.Error{Code: "compacting"}, false},
		{"launcher_incompatible", &rpc.Error{Code: proto.CodeLauncherIncompatible}, false},
		{"retryable not_found", &rpc.Error{Code: proto.CodeNotFound, Data: json.RawMessage(`{"retryable":true}`)}, false},
		{"no_transcript not_found", &rpc.Error{Code: proto.CodeNotFound, Data: json.RawMessage(`{"reason":"no_transcript"}`)}, false},
		{"retryable internal", &rpc.Error{Code: "internal", Data: json.RawMessage(`{"retryable":true}`)}, false},
		{"deadline exceeded", context.DeadlineExceeded, false},
		{"canceled", context.Canceled, false},
		{"offline sentinel", apierr.ErrOffline, false},
		{"closed sentinel", rpc.ErrClosed, false},
		{"dropped sentinel", rpc.ErrDropped, false},
		{"ambiguous plain read-only error", errors.New("session is read only"), true},
		{"ambiguous permission_denied rpc error", &rpc.Error{Code: "permission_denied", Message: "cannot send"}, true},
		{"ambiguous internal rpc error without retryable", &rpc.Error{Code: "internal", Message: "unexpected"}, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := inboxreconcile.ShouldProbeSessionAfterSendError(tc.err); got != tc.want {
				t.Fatalf("ShouldProbeSessionAfterSendError(%v) = %v, want %v", tc.err, got, tc.want)
			}
		})
	}
}

func TestSessionRecoveryDecisionAndLostSessions(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)

	next, retryAt, allowed := inboxreconcile.SessionRecoveryDecision(0, now)
	if !allowed || next != 1 || retryAt != nil {
		t.Fatalf("recovery #1: next=%d retryAt=%v allowed=%v", next, retryAt, allowed)
	}
	next, retryAt, allowed = inboxreconcile.SessionRecoveryDecision(1, now)
	if !allowed || next != 2 || retryAt == nil || !retryAt.Equal(now.Add(5*time.Second)) {
		t.Fatalf("recovery #2: next=%d retryAt=%v allowed=%v", next, retryAt, allowed)
	}
	next, retryAt, allowed = inboxreconcile.SessionRecoveryDecision(2, now)
	if !allowed || next != 3 || retryAt == nil || !retryAt.Equal(now.Add(10*time.Second)) {
		t.Fatalf("recovery #3: next=%d retryAt=%v allowed=%v", next, retryAt, allowed)
	}
	next, retryAt, allowed = inboxreconcile.SessionRecoveryDecision(3, now)
	if allowed || next != 4 || retryAt != nil {
		t.Fatalf("recovery #4 (over cap): next=%d retryAt=%v allowed=%v", next, retryAt, allowed)
	}

	var lost []string
	for i := 1; i <= 10; i++ {
		lost = inboxreconcile.AppendLostSession(lost, fmt.Sprintf("s-%d", i))
	}
	if len(lost) != 8 || lost[0] != "s-3" || lost[7] != "s-10" {
		t.Fatalf("bounded lost = %v, want [s-3..s-10]", lost)
	}
	lost = inboxreconcile.AppendLostSession(lost, "s-5")
	if len(lost) != 8 || lost[7] != "s-5" {
		t.Fatalf("deduped lost = %v, want s-5 moved to tail", lost)
	}
}

func TestSessionUnsendable(t *testing.T) {
	deleted := proto.Session{SessionID: "s-del", Status: proto.StatusIdle}
	deleted.SetDeleted(true)

	cases := []struct {
		name string
		sess proto.Session
		want bool
	}{
		{"deleted session", deleted, true},
		{"read-only with reason", proto.Session{
			SessionID:      "s-ro",
			Capabilities:   &proto.SessionCapabilities{Read: true, Send: false},
			ReadOnlyReason: "stopped",
		}, true},
		{"read-only without reason", proto.Session{
			SessionID:      "s-ro-empty",
			Capabilities:   &proto.SessionCapabilities{Read: true, Send: false},
			ReadOnlyReason: "",
		}, false},
		{"read-only whitespace reason", proto.Session{
			SessionID:      "s-ro-ws",
			Capabilities:   &proto.SessionCapabilities{Read: true, Send: false},
			ReadOnlyReason: "   ",
		}, false},
		{"partial supervision capability stub", proto.Session{
			SessionID:    "s-partial",
			Capabilities: &proto.SessionCapabilities{SupervisionPolicy: true},
		}, false},
		{"partial capability stub with reason but Read false", proto.Session{
			SessionID:      "s-partial-reason",
			Capabilities:   &proto.SessionCapabilities{SupervisionPolicy: true},
			ReadOnlyReason: "some reason",
		}, false},
		{"sendable session", proto.Session{
			SessionID:      "s-send",
			Capabilities:   &proto.SessionCapabilities{Read: true, Send: true},
			ReadOnlyReason: "stale",
		}, false},
		{"nil capabilities with reason", proto.Session{
			SessionID:      "s-nil-caps",
			ReadOnlyReason: "stopped",
		}, false},
		{"zero session", proto.Session{}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := inboxreconcile.SessionUnsendable(tc.sess); got != tc.want {
				t.Fatalf("SessionUnsendable(%+v) = %v, want %v", tc.sess, got, tc.want)
			}
		})
	}
}

func TestDeliveryBackoffAndReady(t *testing.T) {
	want := map[int]time.Duration{
		-1:     0,
		0:      0,
		1:      5 * time.Second,
		2:      10 * time.Second,
		3:      20 * time.Second,
		4:      40 * time.Second,
		5:      80 * time.Second,
		6:      160 * time.Second,
		7:      5 * time.Minute,
		8:      5 * time.Minute,
		100000: 5 * time.Minute,
	}
	for failures, expected := range want {
		if got := inboxreconcile.DeliveryBackoff(failures); got != expected {
			t.Errorf("DeliveryBackoff(%d) = %v, want %v", failures, got, expected)
		}
	}

	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	if !inboxreconcile.DeliveryReady(now, time.Time{}) {
		t.Fatal("zero nextAttemptAt should be ready")
	}
	if inboxreconcile.DeliveryReady(now, now.Add(time.Millisecond)) {
		t.Fatal("future nextAttemptAt should not be ready")
	}
	if !inboxreconcile.DeliveryReady(now, now) {
		t.Fatal("exact boundary nextAttemptAt should be ready")
	}
	if !inboxreconcile.DeliveryReady(now, now.Add(-time.Second)) {
		t.Fatal("past nextAttemptAt should be ready")
	}
}

func TestEvaluateLookingSweep(t *testing.T) {
	idle := proto.Session{SessionID: "s1", Status: proto.StatusIdle}
	deleted := proto.Session{SessionID: "s1", Status: proto.StatusIdle}
	deleted.SetDeleted(true)
	readOnly := proto.Session{
		SessionID:      "s1",
		Status:         proto.StatusOffline,
		Capabilities:   &proto.SessionCapabilities{Read: true, Send: false},
		ReadOnlyReason: "stopped",
	}
	partialCaps := proto.Session{
		SessionID:    "s1",
		Status:       proto.StatusIdle,
		Capabilities: &proto.SessionCapabilities{SupervisionPolicy: true},
	}

	cases := []struct {
		name            string
		wake            bool
		hasReadyPending bool
		sess            proto.Session
		found           bool
		reachable       bool
		want            inboxreconcile.SweepAction
	}{
		{"unreachable waits even when missing", false, false, proto.Session{}, false, false, inboxreconcile.SweepWait()},
		{"unreachable waits even when deleted", true, true, deleted, true, false, inboxreconcile.SweepWait()},
		{"reachable missing detaches", false, false, proto.Session{}, false, true, inboxreconcile.SweepSessionGone()},
		{"reachable missing detaches even with wake and pending", true, true, proto.Session{}, false, true, inboxreconcile.SweepSessionGone()},
		{"reachable deleted detaches even with wake and pending", true, true, deleted, true, true, inboxreconcile.SweepSessionGone()},
		{"reachable read-only detaches even with wake and pending", true, true, readOnly, true, true, inboxreconcile.SweepSessionGone()},
		{"partial supervision capability stub is sendable", false, false, partialCaps, true, true, inboxreconcile.SweepNoDraft()},
		{"active wake prevents false no_draft", true, false, idle, true, true, inboxreconcile.SweepWait()},
		{"ready pending notes prevent false no_draft", false, true, idle, true, true, inboxreconcile.SweepWait()},
		{"working status waits", false, false, proto.Session{Status: proto.StatusWorking}, true, true, inboxreconcile.SweepWait()},
		{"blocked status waits", false, false, proto.Session{Status: proto.StatusBlocked}, true, true, inboxreconcile.SweepWait()},
		{"unknown status waits", false, false, proto.Session{Status: proto.StatusUnknown}, true, true, inboxreconcile.SweepWait()},
		{"starting session waits", false, false, proto.Session{Status: proto.StatusIdle, Starting: true}, true, true, inboxreconcile.SweepWait()},
		{"state working waits", false, false, proto.Session{Status: proto.StatusIdle, State: proto.StateWorking}, true, true, inboxreconcile.SweepWait()},
		{"state needs_you waits", false, false, proto.Session{Status: proto.StatusIdle, State: proto.StateNeedsYou}, true, true, inboxreconcile.SweepWait()},
		{"state unknown waits", false, false, proto.Session{Status: proto.StatusIdle, State: proto.StateUnknown}, true, true, inboxreconcile.SweepWait()},
		{"pending interactions waits", false, false, proto.Session{Status: proto.StatusIdle, PendingInteractions: 1}, true, true, inboxreconcile.SweepWait()},
		{"background working waits", false, false, proto.Session{Status: proto.StatusIdle, BackgroundWorking: true}, true, true, inboxreconcile.SweepWait()},
		{"queued input waits", false, false, proto.Session{Status: proto.StatusIdle, Queued: []string{"next"}}, true, true, inboxreconcile.SweepWait()},
		{"settled idle with no wake or pending emits no_draft", false, false, idle, true, true, inboxreconcile.SweepNoDraft()},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := inboxreconcile.EvaluateLookingSweep(tc.wake, tc.hasReadyPending, tc.sess, tc.found, tc.reachable)
			if got != tc.want {
				t.Fatalf("EvaluateLookingSweep = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestStartFailureDecisionAndHelpers(t *testing.T) {
	now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
	sentinelNoMachine := errors.New("no machine")
	sentinelIncompat := errors.New("launcher incompatible")
	backoffs := []time.Duration{time.Minute, 5 * time.Minute}

	if retryAt, key := inboxreconcile.StartFailureDecision(context.DeadlineExceeded, 1, 3, backoffs, now, true, sentinelIncompat, sentinelNoMachine); retryAt == nil || !retryAt.Equal(now.Add(time.Minute)) || key != "" {
		t.Fatalf("transient attempt 1: retryAt=%v key=%q", retryAt, key)
	}
	if retryAt, key := inboxreconcile.StartFailureDecision(context.DeadlineExceeded, 3, 3, backoffs, now, true, sentinelIncompat, sentinelNoMachine); retryAt != nil || key != "assistant-inbox_agent.start_gave_up" {
		t.Fatalf("transient exhausted: retryAt=%v key=%q", retryAt, key)
	}
	if retryAt, key := inboxreconcile.StartFailureDecision(sentinelIncompat, 1, 3, backoffs, now, true, sentinelIncompat, sentinelNoMachine); retryAt != nil || key != "assistant-inbox_agent.launcher_incompatible" {
		t.Fatalf("launcher incompatible: retryAt=%v key=%q", retryAt, key)
	}
	if retryAt, key := inboxreconcile.StartFailureDecision(sentinelNoMachine, 1, 3, backoffs, now, true, sentinelIncompat, sentinelNoMachine); retryAt != nil || key != "assistant-inbox_agent.start_failed" {
		t.Fatalf("definite refusal: retryAt=%v key=%q", retryAt, key)
	}
	if got := inboxreconcile.AgentTimeout(0); got != 15*time.Minute {
		t.Fatalf("default timeout = %v", got)
	}
	if got := inboxreconcile.AgentMaxAge(0); got != 24*time.Hour {
		t.Fatalf("default max age = %v", got)
	}
}

// deliveryTestHub drives real assistant.Service end-to-end delivery, sweep, and recovery flows.
type deliveryTestHub struct {
	mu           sync.Mutex
	sessions     map[string][]proto.Session
	sendErr      error
	infoErr      error
	sendCalls    int
	infoCalls    int
	helloCalls   int
	sentSessions []string
	startCalls   int
	startIDs     []string
	startPrompts []string
	configCalls  int
	nextID       int
}

func newDeliveryTestHub(sessions ...proto.Session) *deliveryTestHub {
	return &deliveryTestHub{
		sessions: map[string][]proto.Session{"server": sessions},
	}
}

func (h *deliveryTestHub) Hello(context.Context) (assistant.Hello, error) {
	h.mu.Lock()
	h.helloCalls++
	h.mu.Unlock()
	return assistant.Hello{
		Owner:     "Owner",
		Locale:    "en",
		Assistant: w.Placement{MachineID: "server", Machines: []string{"server"}},
	}, nil
}

func (h *deliveryTestHub) AppCall(_ context.Context, call assistant.AppCall) (json.RawMessage, error) {
	switch call.Method {
	case w.InboxConfigMethod:
		h.mu.Lock()
		h.configCalls++
		h.mu.Unlock()
		return json.Marshal(w.InboxConfig{
			Agent: w.InboxAgentConfig{Enabled: true, Concurrency: 4, TimeoutMinutes: 15},
		})
	case w.PhoneTools:
		return json.RawMessage(`{"tools":[]}`), nil
	default:
		return json.RawMessage(`{}`), nil
	}
}

func (h *deliveryTestHub) DeviceCall(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch call.Method {
	case assistant.DeviceDevicesList:
		return json.Marshal(map[string]any{
			"devices":  []assistant.Device{{ID: "server", Name: "Server", Online: true}},
			"complete": true,
		})
	case assistant.DeviceSessionsList:
		return json.Marshal(map[string]any{"sessions": h.sessions[call.Device]})
	case assistant.DeviceSessionGet:
		var args struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &args)
		for _, sess := range h.sessions[call.Device] {
			if sess.SessionID == args.SessionID {
				return json.Marshal(map[string]any{"session": sess, "ok": true})
			}
		}
		return json.RawMessage(`{"ok":false}`), nil
	case assistant.DeviceSessionSend, assistant.DeviceSessionSendOnce:
		var args struct {
			SessionID string `json:"session_id"`
		}
		_ = json.Unmarshal(call.Params, &args)
		h.sendCalls++
		h.sentSessions = append(h.sentSessions, args.SessionID)
		if h.sendErr != nil {
			return nil, h.sendErr
		}
		return json.RawMessage(`{"ok":true}`), nil
	case assistant.DeviceAssistantSend:
		var args struct {
			Text         string `json:"text"`
			NewSessionID string `json:"new_session_id"`
		}
		_ = json.Unmarshal(call.Params, &args)
		h.nextID++
		sid := args.NewSessionID
		if sid == "" {
			sid = fmt.Sprintf("s-fresh-%d", h.nextID)
		}
		sess := proto.Session{
			MachineID: call.Device,
			SessionID: sid,
			Assistant: true,
			Status:    proto.StatusWorking,
		}
		h.sessions[call.Device] = append(h.sessions[call.Device], sess)
		h.startCalls++
		h.startIDs = append(h.startIDs, sid)
		h.startPrompts = append(h.startPrompts, args.Text)
		return json.Marshal(map[string]any{"session_id": sid})
	case "session.info":
		h.infoCalls++
		if h.infoErr != nil {
			return nil, h.infoErr
		}
		return json.RawMessage(`{}`), nil
	default:
		return json.RawMessage(`{}`), nil
	}
}

func (*deliveryTestHub) Tell(string, any) error                                  { return nil }
func (*deliveryTestHub) Broadcast(context.Context, assistant.Broadcast)          {}
func (*deliveryTestHub) InboxChanged(context.Context, w.InboxChanged)            {}
func (*deliveryTestHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*deliveryTestHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (*deliveryTestHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}

func seedInboxItemJSON(t *testing.T, st *failingReconcileStore, item map[string]any) {
	t.Helper()
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	id := item["id"].(string)
	st.mu.Lock()
	if st.items == nil {
		st.items = map[string][]byte{}
	}
	st.items[id] = raw
	st.mu.Unlock()
}

func readStoredInboxItem(t *testing.T, st *failingReconcileStore, id string) assistant.InboxItem {
	t.Helper()
	st.mu.RLock()
	raw := append([]byte(nil), st.items[id]...)
	st.mu.RUnlock()
	if len(raw) == 0 {
		t.Fatalf("missing stored item %q", id)
	}
	var out assistant.InboxItem
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("decode stored item %q: %v", id, err)
	}
	return out
}

func waitUntil(t *testing.T, timeout time.Duration, desc string, cond func() bool) {
	t.Helper()
	if cond() {
		return
	}
	tick := time.NewTicker(10 * time.Millisecond)
	defer tick.Stop()
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	for {
		select {
		case <-tick.C:
			if cond() {
				return
			}
		case <-timer.C:
			if cond() {
				return
			}
			t.Fatalf("timed out waiting for %s", desc)
		}
	}
}

func triggerInboxPass(t *testing.T, ctx context.Context, svc *assistant.Service, seq uint64) {
	t.Helper()
	if err := svc.InboxCollected(ctx, w.InboxRound{Epoch: "ep-delivery", Seq: seq, Round: w.RoundFull}); err != nil {
		t.Fatalf("InboxCollected(seq=%d): %v", seq, err)
	}
}

func deleteConversationHTTP(t *testing.T, svc *assistant.Service, sid string) {
	t.Helper()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodDelete, "/api/v1/assistant/conversations/"+sid, strings.NewReader(`{"machine_id":"server"}`))
	req.Header.Set(assistant.RoleHeader, "full")
	svc.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("DELETE conversation %q: status=%d body=%s", sid, rec.Code, rec.Body.String())
	}
}

func TestServiceDeliverNotesDetachesDeadAndReadOnlySessionsAndStartsReplacement(t *testing.T) {
	cases := []struct {
		name         string
		deadSession  proto.Session
		sendErr      error
		deleteViaAPI bool
	}{
		{
			name:        "not_found_session_unreadable_while_get_returns_stale_row",
			deadSession: proto.Session{MachineID: "server", SessionID: "s-dead", Assistant: true, Status: proto.StatusIdle},
			sendErr: &rpc.Error{
				Code:    proto.CodeNotFound,
				Message: "Failed to read session s-dead",
				Data:    json.RawMessage(`{"delivered":"none","retryable":false,"reason":"session_unreadable"}`),
			},
		},
		{
			name:         "conversation_deleted_via_delete_route",
			deadSession:  proto.Session{MachineID: "server", SessionID: "s-dead", Assistant: true, Status: proto.StatusIdle},
			deleteViaAPI: true,
		},
		{
			name: "read_only_session_fallback",
			deadSession: proto.Session{
				MachineID:      "server",
				SessionID:      "s-dead",
				Assistant:      true,
				Status:         proto.StatusOffline,
				Capabilities:   &proto.SessionCapabilities{Read: true, Send: false},
				ReadOnlyReason: "stopped",
			},
			sendErr: errors.New("session is read only"),
		},
		{
			name:        "session_gone_rpc_code",
			deadSession: proto.Session{MachineID: "server", SessionID: "s-dead", Assistant: true, Status: proto.StatusIdle},
			sendErr:     &rpc.Error{Code: "session_gone", Message: "gone"},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			now := time.Now().UTC()
			st := &failingReconcileStore{}
			hub := newDeliveryTestHub(tc.deadSession)
			hub.sendErr = tc.sendErr

			const itemID = "lark:f1:dead-deliver"
			seedInboxItemJSON(t, st, map[string]any{
				"id":         itemID,
				"source":     "lark",
				"kind":       assistant.KindDM,
				"title":      "Client",
				"last":       "100",
				"triaged_at": "100",
				"tier":       assistant.TierAction,
				"summary":    "Needs status update",
				"context":    "Client: any update?",
				"recap":      "Already checked staging build",
				"started_at": now.Add(-30 * time.Second),
				"updated_at": now.Add(-30 * time.Second),
				"handling": map[string]any{
					"owner":      assistant.HandlingOwner,
					"state":      assistant.HandlingLooking,
					"machine_id": "server",
					"session_id": "s-dead",
					"since":      now.Add(-30 * time.Second),
				},
				"agent": map[string]any{
					"state":      assistant.AgentRunning,
					"machine_id": "server",
					"session_id": "s-dead",
					"of":         "100",
					"started_at": now.Add(-30 * time.Second),
					"wake":       true,
					"pending": []map[string]any{
						{"name": prompts.NoteInstructed, "text": "Please follow up"},
					},
				},
			})
			_ = st.PutSetting(ctx, "assistant.origins", map[string]any{
				"s-dead": map[string]any{
					"machine_id": "server",
					"origin":     assistant.OriginInbox,
					"ref":        itemID,
					"by":         "start",
					"at":         now.Add(-5 * time.Minute),
				},
			})

			svc := assistant.New(assistant.Options{
				Hub:     hub,
				Store:   func() assistant.Store { return st },
				Modules: []modapi.Module{},
				Logf:    t.Logf,
			})
			if tc.deleteViaAPI {
				deleteConversationHTTP(t, svc, "s-dead")
			}

			triggerInboxPass(t, ctx, svc, 1)

			waitUntil(t, 5*time.Second, "replacement conversation start", func() bool {
				hub.mu.Lock()
				starts := hub.startCalls
				hub.mu.Unlock()
				if starts == 0 {
					return false
				}
				it := readStoredInboxItem(t, st, itemID)
				return it.Agent != nil && it.Agent.SessionID != "" && it.Agent.SessionID != "s-dead"
			})

			it := readStoredInboxItem(t, st, itemID)
			if it.Handling == nil || it.Handling.State != assistant.HandlingLooking {
				t.Fatalf("handling = %+v, want HandlingLooking (not failed/no_draft)", it.Handling)
			}
			hub.mu.Lock()
			firstPrompt := hub.startPrompts[0]
			starts := hub.startCalls
			freshID := hub.startIDs[0]
			hub.mu.Unlock()
			if it.Agent == nil || it.Agent.SessionID != freshID || it.Agent.SessionID == "s-dead" {
				t.Fatalf("expected fresh replacement session %q, got agent = %+v", freshID, it.Agent)
			}
			if starts != 1 {
				t.Fatalf("expected 1 replacement start, got %d", starts)
			}
			if !strings.Contains(firstPrompt, "Already checked staging build") || !strings.Contains(firstPrompt, "Please follow up") {
				t.Fatalf("replacement prompt lost recap or pending note:\n%s", firstPrompt)
			}
		})
	}
}

func TestServiceDeliverPendingBackoffStopsTightRetryLoopAndResetsOnExplicitRetry(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()
	st := &failingReconcileStore{}
	hub := newDeliveryTestHub(proto.Session{
		MachineID:    "server",
		SessionID:    "s-live",
		Assistant:    true,
		Status:       proto.StatusIdle,
		Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
	})
	hub.sendErr = &rpc.Error{Code: "unavailable", Message: "temporary node outage"}

	const itemID = "lark:f2:transient-backoff"
	seedInboxItemJSON(t, st, map[string]any{
		"id":         itemID,
		"source":     "lark",
		"kind":       assistant.KindDM,
		"title":      "Partner",
		"last":       "200",
		"triaged_at": "200",
		"tier":       assistant.TierAction,
		"summary":    "Confirm schedule",
		"context":    "Partner: does 3pm work?",
		"started_at": now.Add(-2 * time.Minute),
		"updated_at": now.Add(-2 * time.Minute),
		"handling": map[string]any{
			"owner":      assistant.HandlingOwner,
			"state":      assistant.HandlingLooking,
			"machine_id": "server",
			"session_id": "s-live",
			"since":      now.Add(-2 * time.Minute),
		},
		"agent": map[string]any{
			"state":      assistant.AgentRunning,
			"machine_id": "server",
			"session_id": "s-live",
			"of":         "200",
			"started_at": now.Add(-2 * time.Minute),
			"wake":       true,
			"pending": []map[string]any{
				{"name": prompts.NoteNewMessages, "context": "Partner: does 3pm work?"},
			},
		},
	})

	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
	})

	// Pass 1 attempts delivery once, fails transiently, and enters backoff (>= 5s).
	triggerInboxPass(t, ctx, svc, 1)
	waitUntil(t, 5*time.Second, "initial delivery attempt", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return hub.sendCalls >= 1 && hub.configCalls >= 2
	})

	// Subsequent passes within the backoff window must NOT tight-loop DeviceSessionSend
	// and must NOT falsely settle as no_draft while wake/pending notes are undelivered.
	for seq := uint64(2); seq <= 5; seq++ {
		hub.mu.Lock()
		beforeCfg := hub.configCalls
		hub.mu.Unlock()
		triggerInboxPass(t, ctx, svc, seq)
		waitUntil(t, 5*time.Second, fmt.Sprintf("pass %d completion", seq), func() bool {
			hub.mu.Lock()
			defer hub.mu.Unlock()
			return hub.configCalls >= beforeCfg+2
		})
	}

	hub.mu.Lock()
	sends := hub.sendCalls
	starts := hub.startCalls
	hub.mu.Unlock()
	if sends != 1 {
		t.Fatalf("expected exactly 1 send during backoff window (no tight retry loop), got %d", sends)
	}
	if starts != 0 {
		t.Fatalf("transient failure should not detach and start a replacement session, got %d starts", starts)
	}
	it := readStoredInboxItem(t, st, itemID)
	if it.Handling == nil || it.Handling.State != assistant.HandlingLooking {
		t.Fatalf("backed-off pending wake was falsely settled: handling = %+v", it.Handling)
	}
	if it.Agent == nil || it.Agent.SessionID != "s-live" || slices.Contains(it.Agent.Lost, "s-live") {
		t.Fatalf("live session was detached on transient failure: agent = %+v", it.Agent)
	}

	// An explicit user retry (POST /api/v1/inbox/{id}/retry) on a failed item resets delivery backoff
	// so the next delivery proceeds immediately once the transient error clears.
	const retryItemID = "lark:f2:explicit-retry-reset"
	st2 := &failingReconcileStore{}
	seedInboxItemJSON(t, st2, map[string]any{
		"id":         retryItemID,
		"source":     "lark",
		"kind":       assistant.KindDM,
		"title":      "Partner Retry",
		"last":       "201",
		"triaged_at": "201",
		"tier":       assistant.TierAction,
		"summary":    "Confirm retry",
		"context":    "Partner Retry: still waiting",
		"started_at": now.Add(-20 * time.Minute),
		"updated_at": now.Add(-20 * time.Minute),
		"handling": map[string]any{
			"owner":      assistant.HandlingOwner,
			"state":      assistant.HandlingLooking,
			"machine_id": "server",
			"session_id": "s-live",
			"since":      now.Add(-20 * time.Minute),
		},
		"agent": map[string]any{
			"state":      assistant.AgentRunning,
			"machine_id": "server",
			"session_id": "s-live",
			"of":         "201",
			"started_at": now.Add(-20 * time.Minute),
			"wake":       true,
			"pending": []map[string]any{
				{"name": prompts.NoteNewMessages, "context": "Partner Retry: still waiting"},
			},
		},
	})
	svc2 := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st2 },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})
	// Pass 1 times out the 20m-old item into HandlingFailed AND attempts delivery on its pending note,
	// hitting the transient send error and arming per-item delivery backoff.
	hub.mu.Lock()
	sendsBeforePass2 := hub.sendCalls
	configsBeforePass2 := hub.configCalls
	hub.mu.Unlock()
	triggerInboxPass(t, ctx, svc2, 1)
	waitUntil(t, 5*time.Second, "20m-old item fails timeout and records transient delivery failure", func() bool {
		row := readStoredInboxItem(t, st2, retryItemID)
		hub.mu.Lock()
		sent := hub.sendCalls > sendsBeforePass2
		// handPass fetches config at pass start, deliverNotes fetches fresh config, startInboxAgents fetches fresh config.
		passDone := hub.configCalls >= configsBeforePass2+3
		hub.mu.Unlock()
		return row.Handling != nil && row.Handling.State == assistant.HandlingFailed && sent && passDone
	})
	hub.mu.Lock()
	hub.sendErr = nil
	sendsBeforeRetry := hub.sendCalls
	hub.mu.Unlock()
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/api/v1/inbox/"+retryItemID+"/retry", nil)
	req.Header.Set(assistant.RoleHeader, "full")
	svc2.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST retry failed: status=%d body=%s", rec.Code, rec.Body.String())
	}
	waitUntil(t, 5*time.Second, "explicit retry delivers immediately without waiting for backoff", func() bool {
		hub.mu.Lock()
		defer hub.mu.Unlock()
		return hub.sendCalls > sendsBeforeRetry
	})
}

func TestServiceConversationsByEventSkipsDeletedOrigin(t *testing.T) {
	ctx := t.Context()
	now := time.Now().UTC()
	st := &failingReconcileStore{}
	hub := newDeliveryTestHub(proto.Session{
		MachineID: "server",
		SessionID: "s-deleted-origin",
		Assistant: true,
		Status:    proto.StatusIdle,
	})

	const itemID = "lark:f3:skip-deleted-origin"
	seedInboxItemJSON(t, st, map[string]any{
		"id":         itemID,
		"source":     "lark",
		"kind":       assistant.KindDM,
		"title":      "Reviewer",
		"last":       "300",
		"triaged_at": "300",
		"tier":       assistant.TierAction,
		"summary":    "Review PR",
		"context":    "Reviewer: please check comments",
		"started_at": now.Add(-30 * time.Second),
		"updated_at": now.Add(-30 * time.Second),
		"handling": map[string]any{
			"owner": assistant.HandlingOwner,
			"state": assistant.HandlingLooking,
			"since": now.Add(-30 * time.Second),
		},
		"agent": map[string]any{
			"state": assistant.AgentQueued,
			"of":    "300",
			"wake":  true,
		},
	})
	_ = st.PutSetting(ctx, "assistant.origins", map[string]any{
		"s-deleted-origin": map[string]any{
			"machine_id": "server",
			"origin":     assistant.OriginInbox,
			"ref":        itemID,
			"by":         "start",
			"at":         now.Add(-2 * time.Minute),
		},
	})

	svc := assistant.New(assistant.Options{
		Hub:     hub,
		Store:   func() assistant.Store { return st },
		Modules: []modapi.Module{},
		Logf:    t.Logf,
	})
	deleteConversationHTTP(t, svc, "s-deleted-origin")

	triggerInboxPass(t, ctx, svc, 1)

	waitUntil(t, 5*time.Second, "fresh session start instead of adopting deleted origin", func() bool {
		hub.mu.Lock()
		starts := hub.startCalls
		hub.mu.Unlock()
		if starts == 0 {
			return false
		}
		it := readStoredInboxItem(t, st, itemID)
		return it.Agent != nil && it.Agent.SessionID != ""
	})

	it := readStoredInboxItem(t, st, itemID)
	hub.mu.Lock()
	freshID := hub.startIDs[0]
	sent := append([]string(nil), hub.sentSessions...)
	hub.mu.Unlock()
	if it.Agent == nil || it.Agent.SessionID == "s-deleted-origin" || it.Agent.SessionID != freshID {
		t.Fatalf("adopted deleted origin instead of starting fresh session %q: agent = %+v", freshID, it.Agent)
	}
	if slices.Contains(sent, "s-deleted-origin") {
		t.Fatalf("sent notes to deleted origin session: %v", sent)
	}
}

func TestServiceSweepInboxAgentsDeadSessionDetachesInsteadOfNoDraft(t *testing.T) {
	t.Run("deleted_session_detaches_and_replaces", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC()
		st := &failingReconcileStore{}
		// Node still returns an idle row, but Persona's deletion ledger marks it deleted.
		hub := newDeliveryTestHub(proto.Session{
			MachineID: "server",
			SessionID: "s-sweep-del",
			Assistant: true,
			Status:    proto.StatusIdle,
		})
		const itemID = "lark:f4:sweep-deleted"
		seedInboxItemJSON(t, st, map[string]any{
			"id":         itemID,
			"source":     "lark",
			"kind":       assistant.KindDM,
			"title":      "User A",
			"last":       "400",
			"triaged_at": "400",
			"tier":       assistant.TierAction,
			"summary":    "Follow up",
			"context":    "User A: status?",
			"recap":      "Prior work summary",
			"started_at": now.Add(-3 * time.Minute),
			"updated_at": now.Add(-3 * time.Minute),
			"handling": map[string]any{
				"owner":      assistant.HandlingOwner,
				"state":      assistant.HandlingLooking,
				"machine_id": "server",
				"session_id": "s-sweep-del",
				"since":      now.Add(-3 * time.Minute),
			},
			"agent": map[string]any{
				"state":      assistant.AgentRunning,
				"machine_id": "server",
				"session_id": "s-sweep-del",
				"of":         "400",
				"started_at": now.Add(-3 * time.Minute),
				"wake":       false,
			},
		})

		svc := assistant.New(assistant.Options{
			Hub:     hub,
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
			Logf:    t.Logf,
		})
		deleteConversationHTTP(t, svc, "s-sweep-del")

		triggerInboxPass(t, ctx, svc, 1)

		waitUntil(t, 5*time.Second, "sweep detaches deleted session and starts replacement", func() bool {
			hub.mu.Lock()
			starts := hub.startCalls
			hub.mu.Unlock()
			if starts == 0 {
				return false
			}
			it := readStoredInboxItem(t, st, itemID)
			return it.Agent != nil && it.Agent.SessionID != "" && it.Agent.SessionID != "s-sweep-del"
		})

		it := readStoredInboxItem(t, st, itemID)
		if it.Handling == nil || it.Handling.State != assistant.HandlingLooking {
			t.Fatalf("sweep marked deleted session failed/no_draft instead of recovering: handling = %+v", it.Handling)
		}
	})

	t.Run("read_only_session_detaches_and_replaces", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC()
		st := &failingReconcileStore{}
		hub := newDeliveryTestHub(proto.Session{
			MachineID:      "server",
			SessionID:      "s-sweep-ro",
			Assistant:      true,
			Status:         proto.StatusOffline,
			Capabilities:   &proto.SessionCapabilities{Read: true, Send: false},
			ReadOnlyReason: "stopped",
		})
		const itemID = "lark:f4:sweep-readonly"
		seedInboxItemJSON(t, st, map[string]any{
			"id":         itemID,
			"source":     "lark",
			"kind":       assistant.KindDM,
			"title":      "User B",
			"last":       "401",
			"triaged_at": "401",
			"tier":       assistant.TierAction,
			"summary":    "Follow up",
			"context":    "User B: status?",
			"started_at": now.Add(-3 * time.Minute),
			"updated_at": now.Add(-3 * time.Minute),
			"handling": map[string]any{
				"owner":      assistant.HandlingOwner,
				"state":      assistant.HandlingLooking,
				"machine_id": "server",
				"session_id": "s-sweep-ro",
				"since":      now.Add(-3 * time.Minute),
			},
			"agent": map[string]any{
				"state":      assistant.AgentRunning,
				"machine_id": "server",
				"session_id": "s-sweep-ro",
				"of":         "401",
				"started_at": now.Add(-3 * time.Minute),
				"wake":       false,
			},
		})

		svc := assistant.New(assistant.Options{
			Hub:     hub,
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
			Logf:    t.Logf,
		})
		triggerInboxPass(t, ctx, svc, 1)

		waitUntil(t, 5*time.Second, "sweep detaches read-only session and starts replacement", func() bool {
			hub.mu.Lock()
			starts := hub.startCalls
			hub.mu.Unlock()
			if starts == 0 {
				return false
			}
			it := readStoredInboxItem(t, st, itemID)
			return it.Agent != nil && it.Agent.SessionID != "" && it.Agent.SessionID != "s-sweep-ro"
		})

		it := readStoredInboxItem(t, st, itemID)
		if it.Handling == nil || it.Handling.State != assistant.HandlingLooking {
			t.Fatalf("sweep marked read-only session failed/no_draft instead of recovering: handling = %+v", it.Handling)
		}
	})

	t.Run("settled_idle_with_no_wake_or_pending_still_no_draft", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC()
		st := &failingReconcileStore{}
		hub := newDeliveryTestHub(proto.Session{
			MachineID:    "server",
			SessionID:    "s-sweep-idle",
			Assistant:    true,
			Status:       proto.StatusIdle,
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
		})
		const itemID = "lark:f4:sweep-nodraft"
		seedInboxItemJSON(t, st, map[string]any{
			"id":         itemID,
			"source":     "lark",
			"kind":       assistant.KindDM,
			"title":      "User C",
			"last":       "402",
			"triaged_at": "402",
			"tier":       assistant.TierAction,
			"summary":    "Follow up",
			"context":    "User C: status?",
			"started_at": now.Add(-3 * time.Minute),
			"updated_at": now.Add(-3 * time.Minute),
			"handling": map[string]any{
				"owner":      assistant.HandlingOwner,
				"state":      assistant.HandlingLooking,
				"machine_id": "server",
				"session_id": "s-sweep-idle",
				"since":      now.Add(-3 * time.Minute),
			},
			"agent": map[string]any{
				"state":      assistant.AgentRunning,
				"machine_id": "server",
				"session_id": "s-sweep-idle",
				"of":         "402",
				"started_at": now.Add(-3 * time.Minute),
				"wake":       false,
			},
		})

		svc := assistant.New(assistant.Options{
			Hub:     hub,
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
		})
		triggerInboxPass(t, ctx, svc, 1)

		waitUntil(t, 5*time.Second, "settled idle session fails with no_draft", func() bool {
			it := readStoredInboxItem(t, st, itemID)
			return it.Handling != nil && it.Handling.State == assistant.HandlingFailed
		})

		it := readStoredInboxItem(t, st, itemID)
		if it.Agent == nil || it.Agent.State != assistant.AgentFailed || it.Agent.SessionID != "s-sweep-idle" {
			t.Fatalf("expected no_draft failure on settled live session, got agent=%+v handling=%+v", it.Agent, it.Handling)
		}
	})
}

type deliveryTestDevices struct {
	assistant.Devices
	hub     *deliveryTestHub
	machine string
	online  bool
	listed  bool
}

func (d *deliveryTestDevices) Has(id string) bool         { return id == d.machine }
func (d *deliveryTestDevices) Canonical(id string) string { return id }
func (d *deliveryTestDevices) List() []devices.Summary {
	return []devices.Summary{{ID: d.machine, Name: "Server", Online: d.online}}
}
func (d *deliveryTestDevices) ConnectedNodeIDs() []string {
	if !d.online {
		return nil
	}
	return []string{d.machine}
}
func (d *deliveryTestDevices) Summary(id string) (devices.Summary, bool) {
	if id != d.machine {
		return devices.Summary{}, false
	}
	return devices.Summary{ID: d.machine, Name: "Server", Online: d.online}, true
}
func (d *deliveryTestDevices) Shown(id string) (devices.Shown, bool) {
	if id != d.machine {
		return devices.Shown{}, false
	}
	return devices.Shown{Listed: d.listed}, true
}
func (d *deliveryTestDevices) Sessions(id string) ([]proto.Session, bool) {
	d.hub.mu.Lock()
	defer d.hub.mu.Unlock()
	return slices.Clone(d.hub.sessions[id]), id == d.machine
}
func (d *deliveryTestDevices) AppendSessions(dst []proto.Session, id string) ([]proto.Session, bool) {
	list, ok := d.Sessions(id)
	return append(dst, list...), ok
}
func (d *deliveryTestDevices) SessionsWhere(id string, keep func(*proto.Session) bool) ([]proto.Session, bool) {
	list, ok := d.Sessions(id)
	if !ok {
		return nil, false
	}
	var out []proto.Session
	for i := range list {
		if keep(&list[i]) {
			out = append(out, list[i])
		}
	}
	return out, true
}
func (d *deliveryTestDevices) Session(id, sid string) (proto.Session, bool) {
	d.hub.mu.Lock()
	defer d.hub.mu.Unlock()
	for _, sess := range d.hub.sessions[id] {
		if sess.SessionID == sid {
			return sess, true
		}
	}
	return proto.Session{}, false
}
func (d *deliveryTestDevices) CallNode(ctx context.Context, id, method string, params json.RawMessage) (json.RawMessage, error) {
	return d.hub.DeviceCall(ctx, assistant.DeviceCall{Device: id, Method: method, Params: params})
}
func (*deliveryTestDevices) SetKeep(map[string][]string) {}
func (*deliveryTestDevices) Watched(string, string) bool { return false }
func (*deliveryTestDevices) ConnectedAt(string) time.Time {
	return time.Time{}
}

type deletionErrStore struct {
	*failingReconcileStore
	deletionReadErr error
}

func (s *deletionErrStore) Setting(ctx context.Context, key string, out any) (bool, error) {
	if key == db.ConversationDeletionsKey && s.deletionReadErr != nil {
		return false, s.deletionReadErr
	}
	return s.failingReconcileStore.Setting(ctx, key, out)
}

func TestServiceDeliverNotesExplicitNonGoneNeverDetachesOnCacheMiss(t *testing.T) {
	cases := []struct {
		name string
		err  error
	}{
		{"runtime_away", &rpc.Error{Code: "runtime_away", Message: "companion restarting"}},
		{"machine_offline", &rpc.Error{Code: "machine_offline", Message: "node offline"}},
		{"launcher_incompatible", &rpc.Error{Code: proto.CodeLauncherIncompatible, Message: "incompatible launcher"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			now := time.Now().UTC()
			st := &failingReconcileStore{}
			// No session in DeviceSessionGet cache (returns ok=false), yet sendToSession returns an
			// explicit non-gone refusal: deliverNotes must NOT override it via inboxAgentSession cache miss.
			hub := newDeliveryTestHub()
			hub.sendErr = tc.err

			const itemID = "lark:f5:explicit-non-gone"
			seedInboxItemJSON(t, st, map[string]any{
				"id":         itemID,
				"source":     "lark",
				"kind":       assistant.KindDM,
				"title":      "Partner",
				"last":       "500",
				"triaged_at": "500",
				"tier":       assistant.TierAction,
				"summary":    "Confirm",
				"context":    "Partner: checking in",
				"started_at": now.Add(-30 * time.Second),
				"updated_at": now.Add(-30 * time.Second),
				"handling": map[string]any{
					"owner":      assistant.HandlingOwner,
					"state":      assistant.HandlingLooking,
					"machine_id": "server",
					"session_id": "s-live-away",
					"since":      now.Add(-30 * time.Second),
				},
				"agent": map[string]any{
					"state":      assistant.AgentRunning,
					"machine_id": "server",
					"session_id": "s-live-away",
					"of":         "500",
					"started_at": now.Add(-30 * time.Second),
					"wake":       true,
					"pending": []map[string]any{
						{"name": prompts.NoteNewMessages, "context": "Partner: checking in"},
					},
				},
			})

			svc := assistant.New(assistant.Options{
				Hub:     hub,
				Store:   func() assistant.Store { return st },
				Modules: []modapi.Module{},
				Logf:    t.Logf,
			})
			triggerInboxPass(t, ctx, svc, 1)
			waitUntil(t, 5*time.Second, "send attempted once", func() bool {
				hub.mu.Lock()
				defer hub.mu.Unlock()
				return hub.sendCalls >= 1 && hub.configCalls >= 3
			})

			hub.mu.Lock()
			starts := hub.startCalls
			hub.mu.Unlock()
			if starts != 0 {
				t.Fatalf("explicit non-gone %s triggered %d replacement starts", tc.name, starts)
			}
			it := readStoredInboxItem(t, st, itemID)
			if it.Agent == nil || it.Agent.SessionID != "s-live-away" || slices.Contains(it.Agent.Lost, "s-live-away") {
				t.Fatalf("explicit non-gone %s detached live session: agent = %+v", tc.name, it.Agent)
			}
			if it.Handling == nil || it.Handling.State != assistant.HandlingLooking {
				t.Fatalf("explicit non-gone %s mutated handling: %+v", tc.name, it.Handling)
			}
		})
	}
}

func TestServiceSweepPhysicalDeviceFailClosedAndConfirmedMissing(t *testing.T) {
	seedLooking := func(t *testing.T, st *failingReconcileStore, itemID, sid string) {
		t.Helper()
		now := time.Now().UTC()
		seedInboxItemJSON(t, st, map[string]any{
			"id":         itemID,
			"source":     "lark",
			"kind":       assistant.KindDM,
			"title":      "User Physical",
			"last":       "600",
			"triaged_at": "600",
			"tier":       assistant.TierAction,
			"summary":    "Status",
			"context":    "User Physical: status?",
			"started_at": now.Add(-3 * time.Minute),
			"updated_at": now.Add(-3 * time.Minute),
			"handling": map[string]any{
				"owner":      assistant.HandlingOwner,
				"state":      assistant.HandlingLooking,
				"machine_id": "server",
				"session_id": sid,
				"since":      now.Add(-3 * time.Minute),
			},
			"agent": map[string]any{
				"state":      assistant.AgentRunning,
				"machine_id": "server",
				"session_id": sid,
				"of":         "600",
				"started_at": now.Add(-3 * time.Minute),
				"wake":       false,
			},
		})
	}

	t.Run("unlisted_physical_device_fails_closed", func(t *testing.T) {
		ctx := t.Context()
		st := &failingReconcileStore{}
		hub := newDeliveryTestHub() // empty cache -> local DeviceSessionGet returns ok=false
		devs := &deliveryTestDevices{hub: hub, machine: "server", online: true, listed: false}
		const itemID = "lark:f6:unlisted"
		seedLooking(t, st, itemID, "s-warming")

		svc := assistant.New(assistant.Options{
			Hub:     hub,
			Devices: devs,
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
			Logf:    t.Logf,
		})
		triggerInboxPass(t, ctx, svc, 1)
		waitUntil(t, 5*time.Second, "pass finishes", func() bool {
			hub.mu.Lock()
			defer hub.mu.Unlock()
			return hub.configCalls >= 2
		})

		hub.mu.Lock()
		infoCalls, starts := hub.infoCalls, hub.startCalls
		hub.mu.Unlock()
		if infoCalls != 0 || starts != 0 {
			t.Fatalf("unlisted physical device probed or detached: infoCalls=%d starts=%d", infoCalls, starts)
		}
		it := readStoredInboxItem(t, st, itemID)
		if it.Agent == nil || it.Agent.SessionID != "s-warming" || it.Handling == nil || it.Handling.State != assistant.HandlingLooking {
			t.Fatalf("unlisted physical device mutated live item: agent=%+v handling=%+v", it.Agent, it.Handling)
		}
	})

	t.Run("listed_device_session_info_runtime_away_fails_closed", func(t *testing.T) {
		ctx := t.Context()
		st := &failingReconcileStore{}
		hub := newDeliveryTestHub()
		hub.infoErr = &rpc.Error{Code: "runtime_away", Message: "companion restarting"}
		devs := &deliveryTestDevices{hub: hub, machine: "server", online: true, listed: true}
		const itemID = "lark:f6:runtime-away"
		seedLooking(t, st, itemID, "s-agy-away")

		svc := assistant.New(assistant.Options{
			Hub:     hub,
			Devices: devs,
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
			Logf:    t.Logf,
		})
		triggerInboxPass(t, ctx, svc, 1)
		waitUntil(t, 5*time.Second, "session.info probed and pass completes", func() bool {
			hub.mu.Lock()
			defer hub.mu.Unlock()
			return hub.infoCalls >= 1 && hub.configCalls >= 2
		})

		hub.mu.Lock()
		starts := hub.startCalls
		hub.mu.Unlock()
		if starts != 0 {
			t.Fatalf("runtime_away on session.info detached live session: starts=%d", starts)
		}
		it := readStoredInboxItem(t, st, itemID)
		if it.Agent == nil || it.Agent.SessionID != "s-agy-away" || it.Handling == nil || it.Handling.State != assistant.HandlingLooking {
			t.Fatalf("runtime_away mutated live item: agent=%+v handling=%+v", it.Agent, it.Handling)
		}
	})

	t.Run("listed_device_session_info_plain_not_found_fails_closed", func(t *testing.T) {
		ctx := t.Context()
		st := &failingReconcileStore{}
		hub := newDeliveryTestHub()
		hub.infoErr = &rpc.Error{Code: proto.CodeNotFound, Message: "locally held"}
		devs := &deliveryTestDevices{hub: hub, machine: "server", online: true, listed: true}
		const itemID = "lark:f6:plain-not-found"
		seedLooking(t, st, itemID, "s-local-hold")

		svc := assistant.New(assistant.Options{
			Hub:     hub,
			Devices: devs,
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
			Logf:    t.Logf,
		})
		triggerInboxPass(t, ctx, svc, 1)
		waitUntil(t, 5*time.Second, "session.info probed and pass completes", func() bool {
			hub.mu.Lock()
			defer hub.mu.Unlock()
			return hub.infoCalls >= 1 && hub.configCalls >= 2
		})

		hub.mu.Lock()
		starts := hub.startCalls
		hub.mu.Unlock()
		if starts != 0 {
			t.Fatalf("unconfirmed plain not_found detached live session: starts=%d", starts)
		}
		it := readStoredInboxItem(t, st, itemID)
		if it.Agent == nil || it.Agent.SessionID != "s-local-hold" || it.Handling == nil || it.Handling.State != assistant.HandlingLooking {
			t.Fatalf("unconfirmed plain not_found mutated live item: agent=%+v handling=%+v", it.Agent, it.Handling)
		}
	})

	t.Run("listed_device_session_info_confirmed_missing_recovers", func(t *testing.T) {
		ctx := t.Context()
		st := &failingReconcileStore{}
		hub := newDeliveryTestHub()
		hub.infoErr = &rpc.Error{
			Code:    proto.CodeNotFound,
			Message: "missing",
			Data:    json.RawMessage(`{"confirmed_missing":true}`),
		}
		devs := &deliveryTestDevices{hub: hub, machine: "server", online: true, listed: true}
		const itemID = "lark:f6:confirmed-missing"
		seedLooking(t, st, itemID, "s-really-gone")

		svc := assistant.New(assistant.Options{
			Hub:     hub,
			Devices: devs,
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
			Logf:    t.Logf,
		})
		triggerInboxPass(t, ctx, svc, 1)
		waitUntil(t, 5*time.Second, "confirmed_missing detaches and starts replacement", func() bool {
			hub.mu.Lock()
			starts := hub.startCalls
			hub.mu.Unlock()
			if starts == 0 {
				return false
			}
			it := readStoredInboxItem(t, st, itemID)
			return it.Agent != nil && it.Agent.SessionID != "" && it.Agent.SessionID != "s-really-gone"
		})

		it := readStoredInboxItem(t, st, itemID)
		if !slices.Contains(it.Agent.Lost, "s-really-gone") {
			t.Fatalf("expected s-really-gone retained in Lost, got %v", it.Agent.Lost)
		}
	})
}

func TestServiceDeadSessionRecoveryBackoffCapAndRetainsLost(t *testing.T) {
	t.Run("second_recovery_backs_off_and_exceeding_cap_fails_handling", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC()
		st := &failingReconcileStore{}
		hub := newDeliveryTestHub()
		hub.sendErr = &rpc.Error{
			Code:    proto.CodeNotFound,
			Message: "Failed to read session",
			Data:    json.RawMessage(`{"retryable":false,"reason":"session_unreadable"}`),
		}

		// Item A already recovered once (recovery_attempts == 1): next dead session must back off
		// (RetryAfter > now) and must NOT trigger an immediate replacement start.
		const backoffID = "lark:f7:recovery-backoff"
		seedInboxItemJSON(t, st, map[string]any{
			"id":         backoffID,
			"source":     "lark",
			"kind":       assistant.KindDM,
			"title":      "Backoff User",
			"last":       "700",
			"triaged_at": "700",
			"tier":       assistant.TierAction,
			"summary":    "Handle",
			"context":    "Backoff User: ping",
			"started_at": now.Add(-30 * time.Second),
			"updated_at": now.Add(-30 * time.Second),
			"handling": map[string]any{
				"owner":      assistant.HandlingOwner,
				"state":      assistant.HandlingLooking,
				"machine_id": "server",
				"session_id": "s-dead-2",
				"since":      now.Add(-30 * time.Second),
			},
			"agent": map[string]any{
				"state":             assistant.AgentRunning,
				"machine_id":        "server",
				"session_id":        "s-dead-2",
				"of":                "700",
				"started_at":        now.Add(-30 * time.Second),
				"wake":              true,
				"lost":              []string{"s-dead-1"},
				"recovery_attempts": 1,
				"pending": []map[string]any{
					{"name": prompts.NoteNewMessages, "context": "Backoff User: ping"},
				},
			},
		})

		// Item B already exhausted all 3 automatic recoveries (recovery_attempts == 3): next dead
		// session must fail handling (HandlingFailed / AgentFailed) instead of requeuing forever.
		const capID = "lark:f7:recovery-cap"
		seedInboxItemJSON(t, st, map[string]any{
			"id":         capID,
			"source":     "lark",
			"kind":       assistant.KindDM,
			"title":      "Cap User",
			"last":       "701",
			"triaged_at": "701",
			"tier":       assistant.TierAction,
			"summary":    "Handle",
			"context":    "Cap User: ping",
			"started_at": now.Add(-30 * time.Second),
			"updated_at": now.Add(-30 * time.Second),
			"handling": map[string]any{
				"owner":      assistant.HandlingOwner,
				"state":      assistant.HandlingLooking,
				"machine_id": "server",
				"session_id": "s-dead-4",
				"since":      now.Add(-30 * time.Second),
			},
			"agent": map[string]any{
				"state":             assistant.AgentRunning,
				"machine_id":        "server",
				"session_id":        "s-dead-4",
				"of":                "701",
				"started_at":        now.Add(-30 * time.Second),
				"wake":              true,
				"lost":              []string{"s-dead-1", "s-dead-2", "s-dead-3"},
				"recovery_attempts": 3,
				"pending": []map[string]any{
					{"name": prompts.NoteNewMessages, "context": "Cap User: ping"},
				},
			},
		})

		svc := assistant.New(assistant.Options{
			Hub:     hub,
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
			Logf:    t.Logf,
		})
		triggerInboxPass(t, ctx, svc, 1)

		waitUntil(t, 5*time.Second, "both items detached under bounded recovery rules", func() bool {
			a := readStoredInboxItem(t, st, backoffID)
			b := readStoredInboxItem(t, st, capID)
			return a.Agent != nil && a.Agent.SessionID == "" && a.Agent.State == assistant.AgentQueued &&
				b.Handling != nil && b.Handling.State == assistant.HandlingFailed
		})

		hub.mu.Lock()
		starts := hub.startCalls
		hub.mu.Unlock()
		if starts != 0 {
			t.Fatalf("backed-off / cap-exhausted items started %d immediate replacements", starts)
		}

		itA := readStoredInboxItem(t, st, backoffID)
		if itA.Agent.RecoveryAttempts != 2 || itA.Agent.RetryAfter == nil || !itA.Agent.RetryAfter.After(now) {
			t.Fatalf("item A missing recovery backoff: agent = %+v", itA.Agent)
		}
		if !slices.Contains(itA.Agent.Lost, "s-dead-1") || !slices.Contains(itA.Agent.Lost, "s-dead-2") {
			t.Fatalf("item A did not preserve Lost history: %v", itA.Agent.Lost)
		}

		itB := readStoredInboxItem(t, st, capID)
		if itB.Agent == nil || itB.Agent.State != assistant.AgentFailed || itB.Agent.SessionID != "" {
			t.Fatalf("item B should fail after recovery cap: agent = %+v handling = %+v", itB.Agent, itB.Handling)
		}
	})

	t.Run("start_retains_lost_so_dead_origin_is_not_readopted", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC()
		st := &failingReconcileStore{}
		hub := newDeliveryTestHub()
		hub.sendErr = &rpc.Error{
			Code:    proto.CodeNotFound,
			Message: "Failed to read session",
			Data:    json.RawMessage(`{"retryable":false,"reason":"session_unreadable"}`),
		}

		const itemID = "lark:f7:retain-lost"
		// Dead non-deleted origin still exists in assistant.origins.
		_ = st.PutSetting(ctx, "assistant.origins", map[string]any{
			"s-dead-origin": map[string]any{
				"machine_id": "server",
				"origin":     assistant.OriginInbox,
				"ref":        itemID,
				"by":         "start",
				"at":         now.Add(-5 * time.Minute),
			},
		})
		seedInboxItemJSON(t, st, map[string]any{
			"id":         itemID,
			"source":     "lark",
			"kind":       assistant.KindDM,
			"title":      "Origin Retain",
			"last":       "702",
			"triaged_at": "702",
			"tier":       assistant.TierAction,
			"summary":    "Handle",
			"context":    "Origin Retain: update",
			"started_at": now.Add(-30 * time.Second),
			"updated_at": now.Add(-30 * time.Second),
			"handling": map[string]any{
				"owner":      assistant.HandlingOwner,
				"state":      assistant.HandlingLooking,
				"machine_id": "server",
				"session_id": "s-dead-origin",
				"since":      now.Add(-30 * time.Second),
			},
			"agent": map[string]any{
				"state":      assistant.AgentRunning,
				"machine_id": "server",
				"session_id": "s-dead-origin",
				"of":         "702",
				"started_at": now.Add(-30 * time.Second),
				"wake":       true,
				"pending": []map[string]any{
					{"name": prompts.NoteNewMessages, "context": "Origin Retain: update"},
				},
			},
		})

		svc := assistant.New(assistant.Options{
			Hub:     hub,
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
			Logf:    t.Logf,
		})
		triggerInboxPass(t, ctx, svc, 1)

		waitUntil(t, 5*time.Second, "replacement starts while retaining dead origin in Lost", func() bool {
			hub.mu.Lock()
			starts := hub.startCalls
			hub.mu.Unlock()
			if starts == 0 {
				return false
			}
			it := readStoredInboxItem(t, st, itemID)
			return it.Agent != nil && it.Agent.SessionID != "" && it.Agent.SessionID != "s-dead-origin"
		})

		it := readStoredInboxItem(t, st, itemID)
		if !slices.Contains(it.Agent.Lost, "s-dead-origin") {
			t.Fatalf("startInboxAgents wiped Lost instead of retaining dead origin: lost = %v", it.Agent.Lost)
		}

		// Now simulate s-fresh-1 also dying and being queued for recovery after its backoff:
		// s-dead-origin is STILL in assistant.origins, yet startInboxAgents must NOT re-adopt it.
		firstFresh := it.Agent.SessionID
		seedInboxItemJSON(t, st, map[string]any{
			"id":         itemID,
			"source":     "lark",
			"kind":       assistant.KindDM,
			"title":      "Origin Retain",
			"last":       "702",
			"triaged_at": "702",
			"tier":       assistant.TierAction,
			"summary":    "Handle",
			"context":    "Origin Retain: update",
			"started_at": now.Add(-20 * time.Second),
			"updated_at": now.Add(-20 * time.Second),
			"handling": map[string]any{
				"owner": assistant.HandlingOwner,
				"state": assistant.HandlingLooking,
				"since": now.Add(-20 * time.Second),
			},
			"agent": map[string]any{
				"state":             assistant.AgentQueued,
				"of":                "702",
				"wake":              true,
				"lost":              append(slices.Clone(it.Agent.Lost), firstFresh),
				"recovery_attempts": 2,
			},
		})
		svc2 := assistant.New(assistant.Options{
			Hub:     hub,
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
			Logf:    t.Logf,
		})
		triggerInboxPass(t, ctx, svc2, 1)
		waitUntil(t, 5*time.Second, "second replacement starts without re-adopting s-dead-origin", func() bool {
			hub.mu.Lock()
			starts := hub.startCalls
			hub.mu.Unlock()
			if starts < 2 {
				return false
			}
			row := readStoredInboxItem(t, st, itemID)
			return row.Agent != nil && row.Agent.SessionID != "" && row.Agent.SessionID != firstFresh
		})
		it2 := readStoredInboxItem(t, st, itemID)
		if it2.Agent.SessionID == "s-dead-origin" || it2.Agent.SessionID == firstFresh {
			t.Fatalf("re-adopted dead origin %q instead of fresh replacement: agent=%+v", it2.Agent.SessionID, it2.Agent)
		}
		if !slices.Contains(it2.Agent.Lost, "s-dead-origin") || !slices.Contains(it2.Agent.Lost, firstFresh) {
			t.Fatalf("lost history not retained across recoveries: %v", it2.Agent.Lost)
		}
	})

	t.Run("successful_delivery_resets_recovery_attempts", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC()
		st := &failingReconcileStore{}
		hub := newDeliveryTestHub(proto.Session{
			MachineID:    "server",
			SessionID:    "s-healthy",
			Assistant:    true,
			Status:       proto.StatusIdle,
			Capabilities: &proto.SessionCapabilities{Read: true, Send: true},
		})
		const itemID = "lark:f7:reset-recovery-on-progress"
		seedInboxItemJSON(t, st, map[string]any{
			"id":         itemID,
			"source":     "lark",
			"kind":       assistant.KindDM,
			"title":      "Healthy Recovery",
			"last":       "703",
			"triaged_at": "703",
			"tier":       assistant.TierAction,
			"summary":    "Handle",
			"context":    "Healthy Recovery: update",
			"started_at": now.Add(-30 * time.Second),
			"updated_at": now.Add(-30 * time.Second),
			"handling": map[string]any{
				"owner":      assistant.HandlingOwner,
				"state":      assistant.HandlingLooking,
				"machine_id": "server",
				"session_id": "s-healthy",
				"since":      now.Add(-30 * time.Second),
			},
			"agent": map[string]any{
				"state":             assistant.AgentRunning,
				"machine_id":        "server",
				"session_id":        "s-healthy",
				"of":                "703",
				"started_at":        now.Add(-30 * time.Second),
				"wake":              true,
				"recovery_attempts": 2,
				"pending": []map[string]any{
					{"name": prompts.NoteNewMessages, "context": "Healthy Recovery: update"},
				},
			},
		})
		svc := assistant.New(assistant.Options{
			Hub:     hub,
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
			Logf:    t.Logf,
		})
		triggerInboxPass(t, ctx, svc, 1)
		waitUntil(t, 5*time.Second, "successful delivery clears recovery_attempts", func() bool {
			it := readStoredInboxItem(t, st, itemID)
			return it.Agent != nil && !it.Agent.Wake && it.Agent.RecoveryAttempts == 0
		})
	})
}

func TestServiceInboxSessionDeletedEmptyMachine(t *testing.T) {
	t.Run("deleted_empty_machine_origin_skipped_without_hub_hello", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC()
		st := &failingReconcileStore{}
		hub := newDeliveryTestHub()

		const itemID = "lark:f8:legacy-empty-machine"
		seedInboxItemJSON(t, st, map[string]any{
			"id":         itemID,
			"source":     "lark",
			"kind":       assistant.KindDM,
			"title":      "Legacy Deleted",
			"last":       "800",
			"triaged_at": "800",
			"tier":       assistant.TierAction,
			"summary":    "Handle",
			"context":    "Legacy Deleted: ping",
			"started_at": now.Add(-30 * time.Second),
			"updated_at": now.Add(-30 * time.Second),
			"handling": map[string]any{
				"owner": assistant.HandlingOwner,
				"state": assistant.HandlingLooking,
				"since": now.Add(-30 * time.Second),
			},
			"agent": map[string]any{
				"state": assistant.AgentQueued,
				"of":    "800",
				"wake":  true,
			},
		})
		_ = st.PutSetting(ctx, "assistant.origins", map[string]any{
			"s-legacy-del": map[string]any{
				"machine_id": "",
				"origin":     assistant.OriginInbox,
				"ref":        itemID,
				"by":         "start",
				"at":         now.Add(-2 * time.Minute),
			},
		})
		_ = st.PutSetting(ctx, db.ConversationDeletionsKey, map[string]any{
			"server/s-legacy-del": map[string]any{
				"machine_id": "server",
				"session_id": "s-legacy-del",
				"at":         now.Add(-time.Minute),
			},
		})

		svc := assistant.New(assistant.Options{
			Hub:     hub,
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
			Logf:    t.Logf,
		})
		triggerInboxPass(t, ctx, svc, 1)

		waitUntil(t, 5*time.Second, "deleted empty-machine origin skipped and fresh session started", func() bool {
			hub.mu.Lock()
			starts := hub.startCalls
			hub.mu.Unlock()
			if starts == 0 {
				return false
			}
			it := readStoredInboxItem(t, st, itemID)
			return it.Agent != nil && it.Agent.SessionID != ""
		})

		it := readStoredInboxItem(t, st, itemID)
		if it.Agent == nil || it.Agent.SessionID == "s-legacy-del" {
			t.Fatalf("adopted deleted legacy empty-machine origin: agent = %+v", it.Agent)
		}
	})

	t.Run("deletion_store_error_fails_safe_for_empty_machine", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC()
		base := &failingReconcileStore{}
		st := &deletionErrStore{
			failingReconcileStore: base,
			deletionReadErr:       errors.New("database locked"),
		}
		hub := newDeliveryTestHub()
		hub.sessions[""] = []proto.Session{{
			MachineID: "",
			SessionID: "s-legacy-live",
			Assistant: true,
			Status:    proto.StatusWorking,
		}}

		const itemID = "lark:f8:legacy-store-err"
		seedInboxItemJSON(t, base, map[string]any{
			"id":         itemID,
			"source":     "lark",
			"kind":       assistant.KindDM,
			"title":      "Legacy Live",
			"last":       "801",
			"triaged_at": "801",
			"tier":       assistant.TierAction,
			"summary":    "Handle",
			"context":    "Legacy Live: ping",
			"started_at": now.Add(-3 * time.Minute),
			"updated_at": now.Add(-3 * time.Minute),
			"handling": map[string]any{
				"owner":      assistant.HandlingOwner,
				"state":      assistant.HandlingLooking,
				"machine_id": "",
				"session_id": "s-legacy-live",
				"since":      now.Add(-3 * time.Minute),
			},
			"agent": map[string]any{
				"state":      assistant.AgentRunning,
				"machine_id": "",
				"session_id": "s-legacy-live",
				"of":         "801",
				"started_at": now.Add(-3 * time.Minute),
				"wake":       false,
			},
		})

		svc := assistant.New(assistant.Options{
			Hub:     hub,
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
			Logf:    t.Logf,
		})
		triggerInboxPass(t, ctx, svc, 1)
		waitUntil(t, 5*time.Second, "pass finishes with store error", func() bool {
			hub.mu.Lock()
			defer hub.mu.Unlock()
			return hub.configCalls >= 2
		})

		hub.mu.Lock()
		starts := hub.startCalls
		hub.mu.Unlock()
		if starts != 0 {
			t.Fatalf("deletion store error falsely detached live empty-machine session: starts=%d", starts)
		}
		it := readStoredInboxItem(t, base, itemID)
		if it.Agent == nil || it.Agent.SessionID != "s-legacy-live" || it.Handling == nil || it.Handling.State != assistant.HandlingLooking {
			t.Fatalf("deletion store error mutated live session: agent=%+v handling=%+v", it.Agent, it.Handling)
		}
	})

	t.Run("deleted_empty_machine_session_detaches_in_sweep", func(t *testing.T) {
		ctx := t.Context()
		now := time.Now().UTC()
		st := &failingReconcileStore{}
		hub := newDeliveryTestHub()
		hub.sessions[""] = []proto.Session{{
			MachineID: "",
			SessionID: "s-legacy-sweep-del",
			Assistant: true,
			Status:    proto.StatusIdle,
		}}
		_ = st.PutSetting(ctx, db.ConversationDeletionsKey, map[string]any{
			"server/s-legacy-sweep-del": map[string]any{
				"machine_id": "server",
				"session_id": "s-legacy-sweep-del",
				"at":         now.Add(-time.Minute),
			},
		})
		const itemID = "lark:f8:legacy-sweep-del"
		seedInboxItemJSON(t, st, map[string]any{
			"id":         itemID,
			"source":     "lark",
			"kind":       assistant.KindDM,
			"title":      "Legacy Sweep Deleted",
			"last":       "802",
			"triaged_at": "802",
			"tier":       assistant.TierAction,
			"summary":    "Handle",
			"context":    "Legacy Sweep Deleted: ping",
			"started_at": now.Add(-3 * time.Minute),
			"updated_at": now.Add(-3 * time.Minute),
			"handling": map[string]any{
				"owner":      assistant.HandlingOwner,
				"state":      assistant.HandlingLooking,
				"machine_id": "",
				"session_id": "s-legacy-sweep-del",
				"since":      now.Add(-3 * time.Minute),
			},
			"agent": map[string]any{
				"state":      assistant.AgentRunning,
				"machine_id": "",
				"session_id": "s-legacy-sweep-del",
				"of":         "802",
				"started_at": now.Add(-3 * time.Minute),
				"wake":       false,
			},
		})
		svc := assistant.New(assistant.Options{
			Hub:     hub,
			Store:   func() assistant.Store { return st },
			Modules: []modapi.Module{},
			Logf:    t.Logf,
		})
		triggerInboxPass(t, ctx, svc, 1)
		waitUntil(t, 5*time.Second, "sweep detaches deleted empty-machine session", func() bool {
			hub.mu.Lock()
			starts := hub.startCalls
			hub.mu.Unlock()
			if starts == 0 {
				return false
			}
			it := readStoredInboxItem(t, st, itemID)
			return it.Agent != nil && it.Agent.SessionID != "" && it.Agent.SessionID != "s-legacy-sweep-del"
		})
	})
}
