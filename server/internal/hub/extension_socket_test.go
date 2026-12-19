package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// TestExtensionLiveCallsReportScope: the hub opens PUT/DELETE /api/v1/assistant/live-calls/{id} only to an extension
// token holding assistant.live_calls.report, and the manager's live-calls registry takes its report.
func TestExtensionLiveCallsReportScope(t *testing.T) {
	h := newTestHub(t)
	f := extTokensOf(t, h)
	srv := newHubServer(t, h)
	reporting := f.issue("voice", "Voice", []string{extwire.ScopeAssistantLiveCallsReport})
	other := f.issue("notes", "Notes", []string{extwire.ScopeKBRead})
	const report = `{"device_id":"dev_phone","machine_id":"mac","session_id":"conv","started_at":"2026-12-03T09:00:00Z"}`
	for _, method := range []string{http.MethodPut, http.MethodDelete} {
		body := ""
		if method == http.MethodPut {
			body = report
		}
		code, out := tokenDo(t, other, srv.URL, method, "/api/v1/assistant/live-calls/voice-1", body, nil)
		if code != http.StatusForbidden || !strings.Contains(out, `"scope":"`+extwire.ScopeAssistantLiveCallsReport+`"`) {
			t.Fatalf("%s without the scope: %d %s", method, code, out)
		}
	}
	if code, out := tokenDo(t, reporting, srv.URL, http.MethodPut, "/api/v1/assistant/live-calls/voice-1", report, nil); code != http.StatusOK {
		t.Fatalf("report: %d %s", code, out)
	}
	if code, out := tokenDo(t, reporting, srv.URL, http.MethodDelete, "/api/v1/assistant/live-calls/voice-1", "", nil); code != http.StatusNoContent {
		t.Fatalf("end the report: %d %s", code, out)
	}
}

// TestExtensionEventSocketNeedsAgentsRead: an extension's token opens GET /api/v1/ws only with agents.read, as a
// scoped device does; the hello it gets is an extension's (no event log or owner hello fields), not an app's.
func TestExtensionEventSocketNeedsAgentsRead(t *testing.T) {
	h := newTestHub(t)
	f := extTokensOf(t, h)
	srv := newHubServer(t, h)
	agents := f.issue("voice", "Voice", []string{extwire.ScopeAgentsRead})
	other := f.issue("notes", "Notes", []string{extwire.ScopeKBRead})
	dial := func(tok string) (*websocket.Conn, *http.Response, error) {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		return websocket.Dial(ctx, wsURL(srv, "/api/v1/ws"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer " + tok}, "X-Persona-Client-Protocol": {"2"}, "X-Persona-Min-Hub-Protocol": {"1"}}})
	}
	conn, resp, err := dial(agents)
	if err != nil {
		t.Fatalf("agents.read did not open the socket: %v (response %v)", err, resp)
	}
	defer conn.CloseNow()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("hello: %v", err)
	}
	var hello map[string]any
	if json.Unmarshal(data, &hello) != nil || hello["type"] != "hello" {
		t.Fatalf("first frame %s, want hello", data)
	}
	if _, ok := hello["event_stream"]; ok {
		t.Fatalf("an extension's socket must not replay the owner's event log: %s", data)
	}
	if _, ok := hello["endpoints"]; ok {
		t.Fatalf("an extension's hello carries the owner's hello fields: %s", data)
	}
	if _, ok := hello["locale"]; !ok {
		t.Fatalf("an extension's hello lost its locale: %s", data)
	}
	if _, resp, err := dial(other); err == nil || resp == nil || resp.StatusCode != http.StatusForbidden {
		t.Fatalf("a token without agents.read opened the socket: %v %v", err, resp)
	}
}

// TestExtensionSocketFramesAreProjected: an extension's socket sees its own manager's machines and visible
// conversations only, never a hidden space's conversation or a private card, only subscribed conversations' events,
// and the live_calls message only with the report scope. Everything else is dropped.
func TestExtensionSocketFramesAreProjected(t *testing.T) {
	h := newTestHub(t)
	m := newMachine(h, MachineConfig{ID: "mb", Name: "mb", Kind: "local"})
	m.setSessionList([]proto.Session{
		{MachineID: "mb", SessionID: "b1", Title: "B-SESSION", Cwd: "/work"},
		{MachineID: "mb", SessionID: "bh", Title: "HEALTH-SESSION", Cwd: "/home/me/.persona/health", Space: "health"},
	})
	h.machines = []*Machine{m}
	h.byID = map[string]*Machine{"mb": m}
	c := &client{hub: h, role: roleExtension, manager: assistantwire.AssistantID, extSpacesHidden: true,
		scopes: []string{extwire.ScopeAgentsRead, extwire.ScopeMachinesRead, extwire.ScopeAssistantLiveCallsReport},
		subs:   map[[2]string]bool{{"mb", "b1"}: true}}
	frame := func(raw string) []byte { return c.extensionSocketFrame([]byte(raw)) }
	if got := frame(`{"type":"hello","locale":"en","hub_id":"h1","endpoints":[],"features":[]}`); got == nil {
		t.Fatal("hello dropped")
	} else {
		var out map[string]any
		_ = json.Unmarshal(got, &out)
		if out["locale"] != "en" || out["hub_id"] != "h1" || out["endpoints"] != nil || out["features"] != nil {
			t.Fatalf("hello projection: %s", got)
		}
	}
	if got := frame(`{"type":"machines","machines":[{"id":"mb","name":"mb","manager":"assistant"},{"id":"other","name":"other","manager":"m-other"}]}`); got == nil || !containsMachine(got, "mb") || containsMachine(got, "other") {
		t.Fatalf("machines projection: %s", got)
	}
	if got := frame(`{"type":"sessions","machine_id":"mb","sessions":[{"machine_id":"mb","session_id":"b1","title":"B-SESSION"},{"machine_id":"mb","session_id":"bh","title":"HEALTH-SESSION","space":"health"}]}`); got == nil || !containsSession(got, "b1") || containsSession(got, "bh") {
		t.Fatalf("sessions projection: %s", got)
	}
	if got := frame(`{"type":"items","machine_id":"mb","session_id":"b1","items":[]}`); got == nil {
		t.Fatal("a subscribed conversation's items dropped")
	}
	if got := frame(`{"type":"delta","machine_id":"mb","session_id":"b1","text":""}`); got == nil {
		t.Fatal("a subscribed conversation's delta dropped")
	}
	if got := frame(`{"type":"items","machine_id":"mb","session_id":"bh","items":[]}`); got != nil {
		t.Fatal("a hidden space's items reached the extension")
	}
	if got := frame(`{"type":"hook_event","machine_id":"mb","session_id":"b2","event":"Stop"}`); got != nil {
		t.Fatal("an unsubscribed conversation's event reached the extension")
	}
	if got := frame(`{"type":"hook_event","machine_id":"mb","session_id":"b1","event":"Stop"}`); got == nil {
		t.Fatal("a subscribed conversation's hook_event dropped")
	}
	if got := frame(`{"type":"interaction","interaction":{"id":"ix_ok","machine_id":"mb","session_id":"b1","cwd":"/work","manager":"assistant"}}`); got == nil {
		t.Fatal("a visible card dropped")
	}
	if got := frame(`{"type":"interaction","interaction":{"id":"ix_private","machine_id":"mb","session_id":"b1","cwd":"/work","private":true,"manager":"assistant"}}`); got != nil {
		t.Fatal("a private card reached the extension")
	}
	if got := frame(`{"type":"interaction","interaction":{"id":"ix_other","machine_id":"mb","session_id":"b1","cwd":"/work","manager":"m-other"}}`); got != nil {
		t.Fatal("another manager's card reached the extension")
	}
	if got := frame(`{"type":"live_calls","end":["voice-1"]}`); got == nil {
		t.Fatal("live_calls dropped with the report scope")
	}
	noReport := &client{hub: h, role: roleExtension, manager: assistantwire.AssistantID, extSpacesHidden: true,
		scopes: []string{extwire.ScopeAgentsRead}, subs: map[[2]string]bool{{"mb", "b1"}: true}}
	if got := noReport.extensionSocketFrame([]byte(`{"type":"live_calls","end":["voice-1"]}`)); got != nil {
		t.Fatal("live_calls reached an extension without the report scope")
	}
	if got := frame(`{"type":"todos","todos":[]}`); got != nil {
		t.Fatal("an unrelated event reached the extension")
	}
	if !extensionSocketCommand("subscribe") || !extensionSocketCommand("unsubscribe") || !extensionSocketCommand("ping") || extensionSocketCommand("terminal_input") {
		t.Fatal("extension socket command allowlist")
	}
}

// TestExtensionSocketForwardsOnlySeenInteractionResolutions: a resolution reaches an extension's socket only for a
// card it previously received (its manager's, not private, not in a hidden space), and carries only type, id and
// created_at, never the answers, reason or answerer.
func TestExtensionSocketForwardsOnlySeenInteractionResolutions(t *testing.T) {
	h := newTestHub(t)
	c := &client{hub: h, role: roleExtension, manager: assistantwire.AssistantID, extSpacesHidden: true,
		scopes: []string{extwire.ScopeAgentsRead}}
	frame := func(raw string) []byte { return c.extensionSocketFrame([]byte(raw)) }
	resolved := func(id string) string {
		return `{"type":"interaction_resolved","id":"` + id + `","created_at":"2026-12-03T09:00:00Z","answers":{"q":"a"},"reason":"answered","answered_by":"assistant","answer_delivery":"pending"}`
	}
	for _, raw := range []string{
		`{"type":"interaction","interaction":{"id":"ix_private","machine_id":"mb","session_id":"b1","cwd":"/work","private":true,"manager":"assistant"}}`,
		`{"type":"interaction","interaction":{"id":"ix_other","machine_id":"mb","session_id":"b1","cwd":"/work","manager":"m-other"}}`,
	} {
		if got := frame(raw); got != nil {
			t.Fatalf("card not visible to the extension was forwarded: %s", got)
		}
	}
	if got := frame(resolved("ix_private")); got != nil {
		t.Fatalf("a private card's resolution reached the extension: %s", got)
	}
	if got := frame(resolved("ix_other")); got != nil {
		t.Fatalf("another manager's card resolution reached the extension: %s", got)
	}
	if got := frame(resolved("ix_never")); got != nil {
		t.Fatalf("a resolution of a card never received reached the extension: %s", got)
	}
	if got := frame(`{"type":"interaction","interaction":{"id":"ix_ok","machine_id":"mb","session_id":"b1","cwd":"/work","manager":"assistant"}}`); got == nil {
		t.Fatal("a visible card dropped")
	}
	got := frame(resolved("ix_ok"))
	if got == nil {
		t.Fatal("a visible card's resolution dropped")
	}
	var out map[string]any
	if json.Unmarshal(got, &out) != nil {
		t.Fatalf("resolution is not JSON: %s", got)
	}
	if out["type"] != "interaction_resolved" || out["id"] != "ix_ok" || out["created_at"] != "2026-12-03T09:00:00Z" {
		t.Fatalf("resolution lost type, id or created_at: %s", got)
	}
	for _, key := range []string{"answers", "reason", "answered_by", "answer_delivery"} {
		if _, ok := out[key]; ok {
			t.Fatalf("resolution leaked %q: %s", key, got)
		}
	}
	if len(out) != 3 {
		t.Fatalf("resolution carries fields beyond type, id and created_at: %s", got)
	}
	if got := frame(resolved("ix_ok")); got != nil {
		t.Fatalf("a repeated resolution of a card already withdrawn reached the extension: %s", got)
	}
}

func containsMachine(data []byte, id string) bool {
	var ev proto.MachinesEvent
	if json.Unmarshal(data, &ev) != nil {
		return false
	}
	for _, m := range ev.Machines {
		if m.ID == id {
			return true
		}
	}
	return false
}

func containsSession(data []byte, id string) bool {
	var ev proto.SessionsEvent
	if json.Unmarshal(data, &ev) != nil {
		return false
	}
	for _, s := range ev.Sessions {
		if s.SessionID == id {
			return true
		}
	}
	return false
}
