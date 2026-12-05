package hub

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// A notify projection is admitted synchronously; a slow or ineligible device may have no queued frame.
func queuedNotify(t *testing.T, c *client, want bool) map[string]string {
	t.Helper()
	select {
	case raw := <-c.out:
		requireThat(t, want, "unexpected notification: %s", raw)
		var got map[string]string
		requireNoError(t, json.Unmarshal(raw, &got))
		return got
	default:
		requireThat(t, !want, "missing notification for %s", c.device)
		return nil
	}
}

func TestWSNotifyDone(t *testing.T) {
	requireThat(t, slices.Contains(proto.Features, "ws_notify"), "hub must advertise ws_notify")
	for _, tc := range []struct {
		name    string
		hello   string
		done    string
		took    time.Duration
		receive bool
	}{
		{"capable long task", `{"type":"client_hello","features":["ws_notify"]}`, DoneLong, time.Minute, true},
		{"legacy", "", DoneAlways, time.Minute, false},
		{"other capability", `{"type":"client_hello","features":["app_ping"]}`, DoneAlways, time.Minute, false},
		{"short task", `{"type":"client_hello","features":["ws_notify"]}`, DoneLong, time.Second, false},
		{"always", `{"type":"client_hello","features":["ws_notify"]}`, DoneAlways, time.Second, true},
		{"off uses authenticated device", `{"type":"client_hello","device_id":"other-device","features":["ws_notify"]}`, DoneOff, time.Hour, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := &client{device: "test-device", out: make(chan []byte, 4)}
			h := &Hub{clients: map[*client]struct{}{c: {}}, push: newPusher(t.TempDir(), nil, t.Logf)}
			disablePushGradingForTest(t, h.push)
			requireNoError(t, h.push.setPrefs(c.device, NotifyPrefs{Done: tc.done}))
			if tc.hello != "" {
				h.onClientMessage(context.Background(), c, []byte(tc.hello))
				<-c.out // client_hello_ack
			}
			h.notifyDone(assistantwire.AssistantID, "done", "test-machine", "测试设备", "test-session", "任务完成", "", pushWants{Kind: "done", Took: tc.took, Long: time.Minute})
			if got := queuedNotify(t, c, tc.receive); tc.receive {
				want := map[string]string{
					"type": "notify", "kind": "done", "machine_id": "test-machine", "session_id": "test-session",
					"title": "任务完成", "subtitle": "测试设备", "body": "已完成",
				}
				requireThat(t, reflect.DeepEqual(got, want), "notification = %v, want %v", got, want)
			}
		})
	}
}

func TestWSNotifyInteractionAndAssistant(t *testing.T) {
	c := &client{device: "test-device", out: make(chan []byte, 4)}
	h := newTestHub(t)
	h.clients, h.push = map[*client]struct{}{c: {}}, newPusher(t.TempDir(), nil, t.Logf)
	connectAssistant(t, h) // notify_user is its tool; the push is the hub's (notify.request)
	h.onClientMessage(context.Background(), c, []byte(`{"type":"client_hello","features":["ws_notify"]}`))
	<-c.out
	ix := proto.Interaction{
		ID: "test-interaction", MachineID: "test-machine", SessionID: "test-session",
		Kind: proto.IxQuestion, SessionTitle: "测试会话", Summary: "请选择",
	}
	for _, input := range []bool{false, true} {
		requireNoError(t, h.push.setPrefs(c.device, NotifyPrefs{Input: input, Done: DoneOff}))
		h.notifyInteraction(assistantwire.AssistantID, ix, "测试设备", false)
		if got := queuedNotify(t, c, input); input {
			requireThat(t, got["kind"] == "interaction" && got["interaction_id"] == ix.ID && got["body"] == ix.Summary, "interaction notification: %v", got)
		}
	}
	// Explicit assistant notifications qualifying under the default decision-rights gate (P0) reach every opted-in device, as they do via APNs.
	requireNoError(t, h.push.setPrefs(c.device, NotifyPrefs{Input: false, Done: DoneOff}))
	m := &Machine{cfg: MachineConfig{ID: "test-machine"}}
	if r := h.callAssistantTool(context.Background(), m, "test-session", "notify_user", json.RawMessage(`{"title":"提醒","body":"任务有新进展","push_level":"P0"}`)); r.IsError {
		t.Fatal(r.Content[0].Text)
	}
	got := queuedNotify(t, c, true)
	requireThat(t, got["kind"] == "assistant" && got["title"] == "提醒" && got["subtitle"] == "Persona" && got["body"] == "任务有新进展", "assistant notification: %v", got)
	// That it holds back the conversation's own finished push is the manager's (assistant TestFinishedPush…).
}

func slowNotifySocket(t *testing.T) (phone, hub *websocket.Conn) {
	t.Helper()
	accepted := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		go conn.Read(t.Context())
		accepted <- conn
	}))
	t.Cleanup(srv.Close)
	phone, _, err := websocket.Dial(t.Context(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	requireNoError(t, err)
	t.Cleanup(func() { _ = phone.CloseNow() })
	return phone, <-accepted
}

func requireSlowNotifyClose(t *testing.T, phone *websocket.Conn) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	_, _, err := phone.Read(ctx)
	requireEqual(t, websocket.CloseStatus(err), websocket.StatusPolicyViolation, "slow client close")
}

// A stalled client's close handshake must leave the hub free to notify others.
func TestWSNotifyDropsASlowClientWithoutHoldingTheHub(t *testing.T) {
	phone, conn := slowNotifySocket(t)

	c := &client{device: "test-device", conn: conn, out: make(chan []byte, 1)}
	h := &Hub{clients: map[*client]struct{}{c: {}}, push: newPusher(t.TempDir(), nil, t.Logf)}
	disablePushGradingForTest(t, h.push)
	h.onClientMessage(context.Background(), c, []byte(`{"type":"client_hello","features":["ws_notify"]}`)) // its ack fills the queue
	notified := make(chan struct{})
	go func() {
		defer close(notified)
		h.notifyDone(assistantwire.AssistantID, "done", "test-machine", "测试设备", "test-session", "任务完成", "", pushWants{Kind: "done", Took: time.Hour, Long: time.Minute})
	}()
	receiveWithin(t, notified, 2*time.Second, "notifying held the hub while a slow client's socket closed")

	// It is still dropped, not just left without the message: the phone gets the close (1008) and resyncs on reconnect.
	requireSlowNotifyClose(t, phone)
}

// Repeated sends to a full queue start exactly one close.
func TestASlowClientIsClosedOnce(t *testing.T) {
	phone, conn := slowNotifySocket(t)
	c := &client{conn: conn, out: make(chan []byte, 1)}
	c.out <- []byte(`{}`) // full

	before := runtime.NumGoroutine()
	for range 200 {
		c.sendJSON(map[string]any{"type": "notify"})
	}
	time.Sleep(200 * time.Millisecond) // closes started meanwhile are parked by now
	if after := runtime.NumGoroutine(); after > before+5 {
		t.Fatalf("200 sends to one stuck client left %d goroutines, up from %d: one close each", after, before)
	}
	requireSlowNotifyClose(t, phone)
}

// Mute ordinary phone alerts while a desktop is online, while allowing explicit notices.
func TestWSNotifyMuteWhileDesktop(t *testing.T) {
	phone := &client{device: "test-device", out: make(chan []byte, 8)}
	mac := &client{device: "mac-device", desktop: true, out: make(chan []byte, 8)}
	h := &Hub{clients: map[*client]struct{}{phone: {}}, push: newPusher(t.TempDir(), nil, t.Logf)}
	disablePushGradingForTest(t, h.push)
	h.onClientMessage(context.Background(), phone, []byte(`{"type":"client_hello","features":["ws_notify"]}`))
	<-phone.out // client_hello_ack
	requireNoError(t, h.push.setPrefs(phone.device, NotifyPrefs{Input: true, Done: DoneAlways, MuteWhileDesktop: true}))
	ix := proto.Interaction{ID: "ix1", MachineID: "m", SessionID: "s", Kind: proto.IxQuestion, Summary: "请选择"}
	got := func() string {
		t.Helper()
		select {
		case raw := <-phone.out:
			var m map[string]any
			_ = json.Unmarshal(raw, &m)
			kind, _ := m["kind"].(string)
			return kind
		default:
			return ""
		}
	}

	// No desktop: everything comes.
	h.notifyInteraction(assistantwire.AssistantID, ix, "box", false)
	requireEqual(t, got(), "interaction", "no desktop, interaction")

	// A desktop app connected: Needs you and Done stay on the desktop.
	h.mu.Lock()
	h.clients[mac] = struct{}{}
	h.mu.Unlock()
	h.notifyInteraction(assistantwire.AssistantID, ix, "box", false)
	requireEqual(t, got(), "", "notification while the desktop is online")
	h.notifyDone(assistantwire.AssistantID, "done", "m", "box", "s", "任务完成", "", pushWants{Kind: "done", Took: time.Hour, Long: time.Minute})
	requireEqual(t, got(), "", "notification while the desktop is online")
	alert := notifyPayload(notifyRequest{Title: "t", Level: levelActive}, "", "")
	h.notifyWSFrom("", kindAlert, func(i18n.Lang) map[string]any { return alert }, pushWants{Kind: "input"}.fn(), quietNone)
	requireEqual(t, got(), "", "notification while the desktop is online")
	// An explicit one still goes.
	h.notifyDone(assistantwire.AssistantID, "assistant", "", "Persona", "s", "提醒", "有新进展", pushWants{})
	requireEqual(t, got(), "assistant", "explicit notification while muted")

	// The desktop goes: alerts come back.
	h.mu.Lock()
	delete(h.clients, mac)
	h.mu.Unlock()
	h.notifyInteraction(assistantwire.AssistantID, ix, "box", false)
	requireEqual(t, got(), "interaction", "desktop gone, interaction")
	h.mu.Lock()
	h.clients[mac] = struct{}{}
	h.mu.Unlock()

	// Without Mute phone the desktop being online changes nothing.
	requireNoError(t, h.push.setPrefs(phone.device, NotifyPrefs{Input: true, Done: DoneAlways}))
	h.notifyInteraction(assistantwire.AssistantID, ix, "box", false)
	requireEqual(t, got(), "interaction", "not muted, interaction")
}

// Agent reminders follow the input preference (#5096).
func TestWSNotifyReplyTakesTheInputSwitch(t *testing.T) {
	for _, input := range []bool{true, false} {
		c := &client{device: "test-device", out: make(chan []byte, 4)}
		h := &Hub{clients: map[*client]struct{}{c: {}}, push: newPusher(t.TempDir(), nil, t.Logf)}
		requireNoError(t, h.push.setPrefs(c.device, NotifyPrefs{Done: DoneOff, Input: input}))
		h.onClientMessage(context.Background(), c, []byte(`{"type":"client_hello","features":["ws_notify"]}`))
		<-c.out
		requireNoError(t, h.deliverPush(assistantwire.Notification{Kind: assistantwire.NotifyReply, DeviceID: "m", SessionID: "s",
			Title: "修登录 还在等你回复", Body: "要推到 beta 吗？"}))
		if got := queuedNotify(t, c, input); input {
			requireThat(t, got["kind"] == "reply" && got["session_id"] == "s" && got["body"] == "要推到 beta 吗？", "reminder = %v", got)
		}
	}
}

func (h *Hub) notifyDone(owner, kind, machineID, machine, sessionID, title, text string, wants pushWants) {
	h.notifyDoneUnder(owner, kind, machineID, machine, sessionID, title, text, wants, "", "", pushPolicy{level: levelFor(kind, ""), done: kind == assistantwire.NotifyDone})
}

func (h *Hub) notifyReply(owner, machineID, machine, sessionID, title, text string) {
	h.notifyReplyKeyed(owner, machineID, machine, sessionID, title, text, "")
}

func (h *Hub) notifyReplyKeyed(owner, machineID, machine, sessionID, title, text, key string) string {
	return h.notifyReplyFor(owner, "", machineID, machine, sessionID, title, text, key)
}

func (h *Hub) notifyDecide(owner, machineID, machine, sessionID, title, text string, todo assistantwire.NotifyTodo) {
	h.notifyDecideKeyed(owner, machineID, machine, sessionID, title, text, todo, "")
}

func (h *Hub) notifyDecideKeyed(owner, machineID, machine, sessionID, title, text string, todo assistantwire.NotifyTodo, relatedKey string) string {
	return h.notifyDecideFor(owner, "", machineID, machine, sessionID, title, text, todo, relatedKey)
}

func (h *Hub) notifyInteraction(owner string, ix proto.Interaction, machine string, linkCovered bool) {
	h.notifyInteractionAt(owner, ix, machine, linkCovered, "", "")
}

func (h *Hub) notifyInteractionAt(owner string, ix proto.Interaction, machine string, linkCovered bool, level, key string) {
	h.notifyInteractionFor(owner, "", ix, machine, linkCovered, level, key, "", "", "")
}
