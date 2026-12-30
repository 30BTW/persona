//go:build !assistant_shard || assistant_channels_ext

package integration

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/assistant/turnresume"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/conversationlog/logwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extmgr/sourceguard"
	"github.com/nwverse/persona/server/internal/proto"
)

// guardHub is a minimal assistant.Hub for one conversation whose channel is
// larkx and whose transcript the test advances by hand.
type guardHub struct {
	mu       sync.Mutex
	home     string
	items    []proto.Item
	sessions map[string]proto.Session
	sends    []map[string]any
	asks     []map[string]any
	appCalls []assistant.AppCall
}

func newGuardHub(t *testing.T) *guardHub {
	return &guardHub{
		home: t.TempDir(),
		sessions: map[string]proto.Session{
			"server/s1": {SessionID: "s1", MachineID: "server", Assistant: true, Status: proto.StatusIdle},
		},
	}
}

func (*guardHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{Owner: "owner", Locale: "en", Assistant: assistant.Placement{MachineID: "server"}}, nil
}

func (h *guardHub) DeviceCall(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	var p map[string]any
	_ = json.Unmarshal(call.Params, &p)
	switch call.Method {
	case assistantwire.DeviceDevicesList:
		return json.Marshal(map[string]any{"devices": []assistant.Device{{ID: "server", Name: "server", Kind: "local", Home: h.home, Online: true, Reachable: true}}})
	case assistantwire.DeviceSessionsList:
		out := make([]proto.Session, 0, len(h.sessions))
		for _, s := range h.sessions {
			out = append(out, s)
		}
		return json.Marshal(map[string]any{"sessions": out})
	case assistantwire.DeviceSessionGet:
		sid, _ := p["session_id"].(string)
		if s, ok := h.sessions["server/"+sid]; ok {
			return json.Marshal(map[string]any{"ok": true, "session": s})
		}
		return json.Marshal(map[string]any{"ok": false})
	case assistantwire.DeviceSessionItems:
		after, _ := p["after_seq"].(float64)
		from := min(int(after), len(h.items))
		return json.Marshal(map[string]any{"items": h.items[from:], "to_seq": len(h.items)})
	case assistantwire.DeviceSessionSendOnce, assistantwire.DeviceAssistantSend:
		h.asks = append(h.asks, p)
		return json.Marshal(map[string]any{"ok": true})
	case proto.MethodSessionEchoStatus:
		return json.Marshal(proto.SessionEchoStatus{State: proto.EchoSeen})
	case assistantwire.DeviceInteractionsList:
		return json.Marshal(map[string]any{"interactions": []proto.Interaction{}})
	case assistantwire.DeviceChannelStart:
		var req assistantwire.ChannelStartRequest
		_ = json.Unmarshal(call.Params, &req)
		return json.Marshal(assistantwire.ChannelStartResult{Epoch: "epoch-1"})
	}
	return json.RawMessage(`{}`), nil
}

func (h *guardHub) AppCall(_ context.Context, call assistant.AppCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.appCalls = append(h.appCalls, call)
	switch {
	case call.AppID == assistant.AppChannels && call.Method == assistant.ChannelsList:
		return json.Marshal(map[string]any{"channels": []channel.View{{
			ID: "larkx", Name: "LarkX", Kind: channel.KindIM, Source: channel.SourcePlugin,
			Installed: true, State: channel.StateConnected, OwnerReply: true,
			Capabilities: channel.Capabilities{Format: channel.FormatPlain, MaxText: 4000, Asks: channel.AsksNone},
		}}})
	case call.AppID == assistant.AppChannels && call.Method == assistant.ChannelsSend:
		var p map[string]any
		_ = json.Unmarshal(call.Params, &p)
		h.sends = append(h.sends, p)
		return json.RawMessage(`{"message_id":"out-1"}`), nil
	}
	return json.RawMessage(`{}`), nil
}

func (*guardHub) CredentialRevoked(context.Context, string) (bool, error) { return false, nil }
func (*guardHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (*guardHub) Broadcast(context.Context, assistant.Broadcast)           {}
func (*guardHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (*guardHub) Tell(string, any) error                                   { return nil }
func (*guardHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}

func (h *guardHub) addItems(items ...proto.Item) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for _, it := range items {
		it.Seq = len(h.items) + 1
		if it.ID == "" {
			it.ID = fmt.Sprintf("i%d", it.Seq)
		}
		h.items = append(h.items, it)
	}
}

func (h *guardHub) setSession(sess proto.Session) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.sessions["server/"+sess.SessionID] = sess
}

func (h *guardHub) sendsSnapshot() []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]map[string]any(nil), h.sends...)
}

func waitChannelState(t *testing.T, store *platformtest.ChannelStore, cond func(channelsJSON) bool) (channelsJSON, json.RawMessage) {
	t.Helper()
	deadline, tick := time.NewTimer(10*time.Second), time.NewTicker(10*time.Millisecond)
	defer deadline.Stop()
	defer tick.Stop()
	for {
		var st channelsJSON
		found, err := store.Setting(t.Context(), "channels.state", &st)
		raw, _ := store.Raw("channels.state")
		if err == nil && found && cond(st) {
			return st, raw
		}
		select {
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		case <-deadline.C:
			raw, _ := store.Raw("channels.state")
			t.Fatalf("timed out waiting for channels.state: %s", raw)
		case <-tick.C:
		}
	}
}

type channelsJSON struct {
	Runs          []*channel.Run       `json:"runs,omitempty"`
	ChannelAnchor channelroute.Anchors `json:"channel_anchor,omitempty"`
}

func newGuardService(t *testing.T, h *guardHub, store assistant.Store) *assistant.Service {
	t.Helper()
	if err := store.(*platformtest.ChannelStore).PutSetting(t.Context(), "assistant", assistant.Settings{MachineID: "server", Main: "s1"}); err != nil {
		t.Fatal(err)
	}
	s := assistant.New(assistant.Options{Hub: h, Store: func() assistant.Store { return store }, Logf: t.Logf})
	t.Cleanup(s.Close)
	go s.Run(t.Context())
	return s
}

func receiveLarkxMessage(t *testing.T, s *assistant.Service, id, text, chat, kind string) {
	t.Helper()
	raw, err := json.Marshal(channel.Message{
		ID: id, Text: text, ChatID: chat, ChatKind: channel.ChatKind(kind), Owner: new(true),
		TargetOverride: &channel.Target{Kind: channel.TargetConversation, MachineID: "server", SessionID: "s1"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.ChannelReceive(t.Context(), assistant.ChannelReceive{Channel: "larkx", Message: raw}); err != nil {
		t.Fatalf("ChannelReceive: %v", err)
	}
}

func TestIntegrationGuardChannelLifecycleAndNotice(t *testing.T) {
	h := newGuardHub(t)
	store := &platformtest.ChannelStore{}
	s := newGuardService(t, h, store)

	// Real channel receive persists an active larkx run and its durable anchor.
	receiveLarkxMessage(t, s, "msg-1", "hello", "chat-a", "direct")
	st, rawActive := waitChannelState(t, store, func(st channelsJSON) bool {
		return len(st.Runs) == 1 && st.Runs[0].Channel == "larkx"
	})
	run := st.Runs[0]
	if run.MachineID != "server" || run.SessionID != "s1" || run.Ext["chat_id"] != "chat-a" || run.Ext["chat_kind"] != "direct" {
		t.Fatalf("persisted run = %+v", run)
	}
	if anchor, ok := st.ChannelAnchor.Lookup("server", "s1"); !ok || anchor.Contribution != "larkx" || anchor.ReplyTo != "msg-1" || string(anchor.ChatID) != "chat-a" {
		t.Fatalf("persisted anchor = %+v ok=%v", anchor, ok)
	}

	// extmgr's sourceguard adapter (the exact call callConnector makes) blocks text to the active run,
	// lets owner media through with reply_to backfilled, and leaves other chats on the normal gate.
	refusal := func(tool, args string) (bool, json.RawMessage) {
		_, blocked, _, out := sourceguard.Refusal(t.Context(), store, nil, "server", "s1", tool, json.RawMessage(args))
		return blocked, out
	}
	if blocked, _ := refusal("larkx_send", `{"chat":"chat-a","text":"dup"}`); !blocked {
		t.Fatal("text to active larkx run must be blocked")
	}
	if blocked, out := refusal("larkx_send", `{"chat":"chat-a","image":"/tmp/a.png"}`); blocked || !containsJSONField(out, "reply_to", "msg-1") {
		t.Fatalf("media must pass with reply_to backfilled: blocked=%v args=%s", blocked, out)
	}
	if blocked, _ := refusal("larkx_send", `{"chat":"chat-b","text":"other"}`); blocked {
		t.Fatal("other chat must stay on the normal gate")
	}

	// Persisted reload: the exact stored bytes drive the same decision in a fresh store/guard.
	reloaded := &platformtest.ChannelStore{}
	reloaded.SetRaw("channels.state", rawActive)
	if _, blocked, _, _ := sourceguard.Refusal(t.Context(), reloaded, nil, "server", "s1", "larkx_send", json.RawMessage(`{"chat":"chat-a","text":"dup"}`)); !blocked {
		t.Fatal("reloaded state must block the active run")
	}
	if _, blocked, _, _ := sourceguard.Refusal(t.Context(), reloaded, nil, "other", "s1", "larkx_send", json.RawMessage(`{"chat":"chat-a","text":"dup"}`)); blocked {
		t.Fatal("same session on another machine must not match")
	}

	// Turn the real run held by ending its first turn with background work still running.
	h.addItems(
		proto.Item{Role: "user", Kind: proto.KindText, Text: "hello", ClientMsgID: "larkx-msg-1"},
		proto.Item{Role: "assistant", Kind: proto.KindText, Text: "first answer"},
	)
	sess := h.sessions["server/s1"]
	sess.Status = proto.StatusDone
	sess.Background = []proto.BackgroundTask{{ID: "bg-1", Kind: "shell"}}
	h.setSession(sess)
	s.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "server", SessionID: "s1"})
	st, _ = waitChannelState(t, store, func(st channelsJSON) bool {
		return len(st.Runs) == 1 && st.Runs[0].Held
	})
	if len(h.sendsSnapshot()) == 0 {
		t.Fatal("held transition must have sent the first answer")
	}
	if blocked, _ := refusal("larkx_send", `{"chat":"chat-a","text":"background continuation"}`); !blocked {
		t.Fatal("held run must block text during its background continuation")
	}

	// A non-owner supervision turn's ordinary user item ends the held run quietly (ReadTurn/Unrelated),
	// and the persisted state immediately lifts the block.
	h.addItems(proto.Item{Role: "user", Kind: proto.KindText, Text: "supervision", ClientMsgID: "supervise-1",
		Source: &proto.MessageSource{Kind: proto.SourceSupervision}})
	s.SessionItems(t.Context(), assistant.SessionItems{MachineID: "server", SessionID: "s1",
		Items: []proto.Item{{Seq: len(h.items), Role: "user", Kind: proto.KindText, Text: "supervision", ClientMsgID: "supervise-1"}}})
	waitChannelState(t, store, func(st channelsJSON) bool { return len(st.Runs) == 0 })
	if blocked, _ := refusal("larkx_send", `{"chat":"chat-a","text":"after unrelated"}`); blocked {
		t.Fatal("EndUnrelated must lift the block immediately")
	}

	// A second real channel message becomes held again, and an owner App send ends it through endHeldChannelRuns.
	h.mu.Lock()
	h.items = nil
	h.mu.Unlock()
	receiveLarkxMessage(t, s, "msg-2", "again", "chat-a", "direct")
	waitChannelState(t, store, func(st channelsJSON) bool {
		return len(st.Runs) == 1 && st.Runs[0].ReplyTo == "msg-2"
	})
	h.addItems(
		proto.Item{Role: "user", Kind: proto.KindText, Text: "again", ClientMsgID: "larkx-msg-2"},
		proto.Item{Role: "assistant", Kind: proto.KindText, Text: "second answer"},
	)
	s.TurnEnded(t.Context(), assistant.SessionRef{MachineID: "server", SessionID: "s1"})
	waitChannelState(t, store, func(st channelsJSON) bool {
		return len(st.Runs) == 1 && st.Runs[0].Held
	})
	if _, err := s.SendParams(t.Context(), assistant.SendParams{MachineID: "server", SessionID: "s1",
		Params: map[string]any{"text": "owner app message", "client_msg_id": "app-1"}}); err != nil {
		t.Logf("owner send after held run: %v", err)
	}
	waitChannelState(t, store, func(st channelsJSON) bool { return len(st.Runs) == 0 })
	if blocked, _ := refusal("larkx_send", `{"chat":"chat-a","text":"owner turn"}`); blocked {
		t.Fatal("endHeldChannelRuns must lift the block for the owner turn")
	}

	// The durable anchor from the real channel run lets turnresume notify the channel turn only.
	_, rawFinal := waitChannelState(t, store, func(st channelsJSON) bool { return len(st.Runs) == 0 })
	notifyViaRecover(t, rawFinal, "larkx", "server", "s1", "larkx-msg-2", "larkx", "msg-2")
	notifyViaRecover(t, rawFinal, "larkx", "server", "s1", "larkx-msg-1", "larkx", "msg-1")
	notifyViaRecover(t, rawFinal, "larkx", "server", "s1", "app-1", "", "")
	notifyViaRecover(t, rawFinal, "larkx", "server", "s1", "", "", "")
	// A live run that still owns the message suppresses the interruption notice.
	notifyViaRecover(t, rawActive, "larkx", "server", "s1", "larkx-msg-1", "", "")
	notifyViaRecover(t, rawActive, "larkx", "server", "s1", "app-1", "", "")
}

func containsJSONField(raw json.RawMessage, key, want string) bool {
	var fields map[string]any
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	got, _ := fields[key].(string)
	return got == want
}

// notifyViaRecover drives the real turnresume.RecoverOne manual path so
// notifyInterruptedChannel posts through the component's own AppCall.
func notifyViaRecover(t *testing.T, channelsRaw json.RawMessage, _ string, machine, session, clientID, wantChannel, wantReply string) {
	t.Helper()
	conv := &db.LogicalConversation{
		MachineID: machine, SessionID: session, Epoch: 1,
		Segments: []logwire.Segment{{ID: "seg-1", MachineID: machine, SessionID: session, State: "active", Engine: "claude", Launcher: "claude"}},
	}
	led := &noticeLedger{MemStore: &platformtest.MemStore{}, conv: conv, latest: clientID}
	led.SetRaw("channels.state", channelsRaw)
	base := platformtest.NewBase(t)
	base.SetStore(led)
	var appParams []map[string]any
	base.HandleAppCalls(func(_ context.Context, _, method string, params any) (any, error) {
		if p, ok := params.(map[string]any); ok {
			appParams = append(appParams, p)
		}
		return nil, nil
	})
	items := []proto.Item{
		{ID: "u1#0", Seq: 10, Role: "user", Kind: proto.KindText, Text: "check logs", ClientMsgID: clientID},
		{ID: "a1#0", Seq: 11, Role: "assistant", Kind: proto.KindToolUse, ToolUseID: "t1", ToolName: "Read"},
		{ID: "r1#0", Seq: 12, Role: "user", Kind: proto.KindToolResult, ToolUseID: "t1", Text: "ok"},
	}
	host := turnresume.NewHost(base,
		turnresume.WithReadOnlyPhysical(func(_ context.Context, _, method string, _ any) (json.RawMessage, error) {
			switch method {
			case "assistant.execution":
				return json.Marshal(proto.AssistantExecution{State: proto.ExecutionStopped, Source: "native"})
			case assistantwire.DeviceSessionItems:
				return json.Marshal(map[string]any{"items": items})
			default:
				return json.Marshal(proto.Item{})
			}
		}),
		turnresume.WithSameMachine(func(a, b string) bool { return a == b }),
		turnresume.WithPhysicalLogicalConversation(func(context.Context, ports.LogicalConversationStore, string, string) (*db.LogicalConversation, error) {
			return conv, nil
		}),
		turnresume.WithHistorySession(func(context.Context, string, string) (proto.Session, bool) {
			return proto.Session{SessionID: session, MachineID: machine, Assistant: true, Status: proto.StatusIdle}, true
		}),
		turnresume.WithIsAssistantRow(func(row proto.Session) bool { return row.Assistant }),
		turnresume.WithAdoptOrdinary(func(context.Context, ports.LogicalConversationStore, string, string, proto.Session, bool, bool) (*db.LogicalConversation, error) {
			return conv, nil
		}),
		turnresume.WithLogicalChanged(func() {}),
		turnresume.WithMainRoute(func(context.Context) (string, string) { return "", "" }),
		turnresume.WithDefaultLauncher(func(context.Context) string { return "claude" }),
		turnresume.WithLauncherAgent(func(context.Context, string, string) string { return "claude" }),
		turnresume.WithFinishRestart(func(context.Context, db.TurnExecution, string, string) (bool, error) { return true, nil }),
	)
	comp := turnresume.New(host)
	hash := sha256.Sum256([]byte("check logs"))
	te := db.TurnExecution{
		Machine: machine, Session: session, ClientMsgID: clientID, Epoch: 1,
		SegmentID: "seg-1", SegmentMachine: machine, SegmentSession: session,
		OwnerTextHash: hash[:], AutoResumeCount: 1, State: db.TurnRecoverable,
		CreatedAt: time.Now().Add(-time.Minute), UpdatedAt: time.Now().Add(-time.Minute),
	}
	comp.RecoverOne(t.Context(), te)
	if wantChannel == "" {
		if len(appParams) != 0 {
			t.Fatalf("non-channel turn %q posted notice: %v", clientID, appParams)
		}
		return
	}
	if len(appParams) != 1 || appParams[0]["channel"] != wantChannel || appParams[0]["reply_to"] != wantReply {
		t.Fatalf("notice for %q = %v, want %s/%s", clientID, appParams, wantChannel, wantReply)
	}
}

type noticeLedger struct {
	*platformtest.MemStore
	conv   *db.LogicalConversation
	latest string
}

func (l *noticeLedger) LogicalConversation(context.Context, string, string) (*db.LogicalConversation, error) {
	return l.conv, nil
}
func (l *noticeLedger) LogicalConversations(context.Context) ([]db.LogicalConversation, error) {
	return []db.LogicalConversation{*l.conv}, nil
}
func (l *noticeLedger) RecordFirstOwnerTurnInput(context.Context, string, string, string, int64, []byte, []byte, *db.TurnExecutionConfig) error {
	return nil
}
func (l *noticeLedger) RecordOwnerTurnInput(context.Context, string, string, string, int64, []byte, []byte, *db.TurnExecutionConfig) error {
	return nil
}
func (l *noticeLedger) RecordSystemTurnInput(context.Context, string, string, string, int64, []byte, []byte, *db.TurnExecutionConfig) error {
	return nil
}
func (l *noticeLedger) RecordTurnStop(context.Context, string, string) error { return nil }
func (l *noticeLedger) RecoverableTurns(context.Context, string, string, int) ([]db.TurnExecution, error) {
	return nil, nil
}
func (l *noticeLedger) InterruptedTurns(context.Context, time.Time, db.TurnExecution, int) ([]db.TurnExecution, error) {
	return nil, nil
}
func (l *noticeLedger) StartTurnHistoryWait(context.Context, db.TurnExecution) error {
	return nil
}
func (l *noticeLedger) HoldTurn(context.Context, db.TurnExecution, string) (bool, error) {
	return false, nil
}
func (l *noticeLedger) ConversationTurnControls(context.Context, string, string) (int64, int64, string, error) {
	return 0, 0, l.latest, nil
}
func (l *noticeLedger) MarkTurnCheckpoint(context.Context, db.TurnExecution, int64, string, string, string) (bool, error) {
	return false, nil
}
func (l *noticeLedger) ClaimTurnResume(context.Context, db.TurnResumeFence, string, time.Duration) (*db.TurnResumeClaim, error) {
	return &db.TurnResumeClaim{Reason: db.TurnClaimBudget, Permanent: true}, nil
}
func (l *noticeLedger) ReopenRefusedTurn(context.Context, db.TurnExecution) (bool, error) {
	return false, nil
}
func (l *noticeLedger) TurnResumeDispatchCurrent(context.Context, db.TurnResumeFence, string) (bool, error) {
	return false, nil
}
func (l *noticeLedger) TurnResumeCheckByToken(context.Context, string, string, string, string) (bool, error) {
	return false, nil
}
func (l *noticeLedger) FinishTurnExecution(context.Context, string, string, string, string, string, string) (bool, error) {
	return true, nil
}
