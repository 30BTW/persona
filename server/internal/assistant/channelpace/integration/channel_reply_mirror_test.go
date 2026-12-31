//go:build !assistant_shard || assistant_channels_ext

package integration

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant"
	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistant/platform/platformtest"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	_ "github.com/nwverse/persona/server/internal/modules/all" // link the built-in Lark module
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

type channelReplyMirrorHub struct {
	mu            sync.Mutex
	items         []proto.Item
	sends         []map[string]any
	feishuPosts   []map[string]any
	failChannel   string
	failSend      map[string]error
	feishuSyncOn  bool
	feishuChats   []string
	feishuOwnerDM string
	channelsViews []channel.View
	channelPrefs  map[string]map[string]bool
}

func newChannelReplyMirrorHub(items []proto.Item, feishuSyncOn bool) *channelReplyMirrorHub {
	return &channelReplyMirrorHub{
		items:        items,
		feishuSyncOn: feishuSyncOn,
		channelsViews: []channel.View{
			{
				ID: "chat_a", Name: "ChatA", Kind: channel.KindIM, Source: channel.SourcePlugin,
				Installed: true, Enabled: true, State: channel.StateConnected,
				Capabilities: channel.Capabilities{Format: channel.FormatPlain, MaxText: 3500, Push: true},
			},
			{
				ID: "chat_b", Name: "ChatB", Kind: channel.KindIM, Source: channel.SourcePlugin,
				Installed: true, Enabled: true, State: channel.StateConnected,
				Capabilities: channel.Capabilities{Format: channel.FormatPlain, MaxText: 3500, Push: true},
			},
		},
	}
}

func (*channelReplyMirrorHub) Hello(context.Context) (assistant.Hello, error) {
	return assistant.Hello{
		Owner:     "owner",
		Locale:    "en",
		Assistant: assistant.Placement{MachineID: machine},
	}, nil
}

func (h *channelReplyMirrorHub) DeviceCall(_ context.Context, call assistant.DeviceCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch call.Method {
	case assistantwire.DeviceDevicesList:
		return json.Marshal(map[string]any{
			"devices": []assistant.Device{{
				ID: machine, Name: machine, Kind: "local", Online: true, Reachable: true,
			}},
		})
	case assistantwire.DeviceSessionsList:
		return json.Marshal(map[string]any{
			"sessions": []proto.Session{{SessionID: "m1", MachineID: machine, Assistant: true, Status: proto.StatusIdle}},
		})
	case assistantwire.DeviceSessionGet:
		return json.Marshal(map[string]any{
			"ok":      true,
			"session": proto.Session{SessionID: "m1", MachineID: machine, Assistant: true, Status: proto.StatusIdle},
		})
	case assistantwire.DeviceSessionItems:
		return json.Marshal(map[string]any{"items": slices.Clone(h.items), "to_seq": len(h.items)})
	}
	return json.RawMessage(`{}`), nil
}

func (h *channelReplyMirrorHub) AppCall(_ context.Context, call assistant.AppCall) (json.RawMessage, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case call.AppID == assistant.AppChannels && call.Method == assistant.ChannelsList:
		views := h.channelsViews
		if len(h.channelPrefs) > 0 {
			views = slices.Clone(h.channelsViews)
			for i := range views {
				if on, ok := h.channelPrefs[views[i].ID]; ok {
					views[i].Features = make([]channel.Feature, 0, len(on))
					for id, enabled := range on {
						views[i].Features = append(views[i].Features, channel.Feature{ID: id, On: enabled})
					}
				}
			}
		}
		return json.Marshal(map[string]any{"channels": views})
	case call.AppID == assistant.AppChannels && call.Method == assistant.ChannelsSend:
		var m map[string]any
		_ = json.Unmarshal(call.Params, &m)
		if ch, _ := m["channel"].(string); ch != "" {
			if err := h.failSend[ch]; err != nil {
				return nil, err
			}
			if ch == h.failChannel {
				h.failChannel = ""
				return nil, errors.New("temporary channel send failure")
			}
		}
		h.sends = append(h.sends, m)
		return json.RawMessage(`{}`), nil
	case call.AppID == assistant.AppFeishu && call.Method == assistantwire.FeishuStatusGet:
		chats := h.feishuChats
		if chats == nil {
			chats = []string{}
		}
		return json.Marshal(assistantwire.FeishuStatus{
			Ready:       true,
			Enabled:     true,
			Owner:       "ou_owner",
			PairedAt:    time.Unix(100, 0),
			Features:    assistantwire.FeishuFeatures{Main: true, Sync: h.feishuSyncOn},
			Chats:       chats,
			OwnerChatID: assistantwire.FeishuChatID(h.feishuOwnerDM),
		})
	case call.AppID == assistant.AppFeishu && call.Method == assistantwire.FeishuPost:
		var m map[string]any
		_ = json.Unmarshal(call.Params, &m)
		h.feishuPosts = append(h.feishuPosts, m)
		return json.RawMessage(`{"message_id":"om_mirror_1"}`), nil
	}
	return json.RawMessage(`{}`), nil
}

func (*channelReplyMirrorHub) CredentialRevoked(context.Context, string) (bool, error) {
	return false, nil
}
func (*channelReplyMirrorHub) NotifyRequest(context.Context, assistant.NotifyRequest) (assistant.NotifyResult, error) {
	return assistant.NotifyResult{}, nil
}
func (*channelReplyMirrorHub) Broadcast(context.Context, assistant.Broadcast)           {}
func (*channelReplyMirrorHub) InboxChanged(context.Context, assistantwire.InboxChanged) {}
func (*channelReplyMirrorHub) Tell(string, any) error                                   { return nil }
func (*channelReplyMirrorHub) Snapshot(context.Context, assistant.Snapshot) (assistant.SnapshotResult, error) {
	return assistant.SnapshotResult{}, nil
}

func (h *channelReplyMirrorHub) sendsByChannel(ch string) []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []map[string]any
	for _, s := range h.sends {
		if got, _ := s["channel"].(string); got == ch {
			out = append(out, s)
		}
	}
	return out
}

func (h *channelReplyMirrorHub) snapshotFeishuPosts() []map[string]any {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Clone(h.feishuPosts)
}

func newMirrorTestService(t *testing.T, hub *channelReplyMirrorHub, anchors channelroute.Anchors) *assistant.Service {
	t.Helper()
	store := &platformtest.ChannelStore{}
	seedSettings(t, store)
	// Enable FeatureSync (with FeaturePushes deliberately OFF) on both plugin channels.
	prefsRaw, err := json.Marshal(map[string]any{
		"chat_a": map[string]any{"features": map[string]bool{channel.FeatureSync: true, channel.FeaturePushes: false}},
		"chat_b": map[string]any{"features": map[string]bool{channel.FeatureSync: true, channel.FeaturePushes: false}},
	})
	if err != nil {
		t.Fatal(err)
	}
	store.SetRaw("channels", prefsRaw)
	if len(anchors) > 0 {
		stateRaw, err := json.Marshal(map[string]any{"channel_anchor": anchors})
		if err != nil {
			t.Fatal(err)
		}
		store.SetRaw("channels.state", stateRaw)
	}
	s := assistant.New(assistant.Options{
		Hub:   hub,
		Store: func() assistant.Store { return store },
		Logf:  func(string, ...any) {},
		ID:    "assistant",
	})
	t.Cleanup(s.Close)
	return s
}

func waitUntil(t *testing.T, desc string, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		select {
		case <-t.Context().Done():
			t.Fatal(t.Context().Err())
		case <-ticker.C:
		}
	}
	t.Fatalf("timed out waiting for %s", desc)
}

// End-to-end reproduction: when a conversation_send relay triggers a main-conversation turn and
// the assistant delivers the formal answer to chat_a via channel_reply, TurnEnded must:
//   - skip mirroring to chat_a (even with FeaturePushes off, only FeatureSync on);
//   - still mirror to other sync-enabled channels (chat_b and Feishu) that did not receive channel_reply;
//   - omit "asked elsewhere" and never leak the internal conversation_send handoff text.
func TestChannelReplySuppressesDuplicateMirrorAndRelayOmitsAskedElsewhere(t *testing.T) {
	const (
		handoff = "Internal milestone handoff: checks green, reply to user with summary."
		reply   = "All checks passed and the result is ready."
		wrapUp  = "Sent the final reply to ChatA via channel_reply."
	)
	convSrc := &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "dir-1", Title: "Direction"}
	relayText := prompts.RelayMessageText(
		prompts.RenderRelay(prompts.Relay{
			FromID: "dir-1", FromTitle: "Direction", Tool: "conversation_send", Hop: 1, MaxHops: 3, Text: handoff,
		}),
		convSrc,
		"relay-1",
	)
	items := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: relayText, Source: convSrc},
		{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: wrapUp},
	}
	anchors := channelroute.Anchors(nil).With(machine, "m1", assistantwire.ChannelAnchor{
		Contribution: "chat_a", ReplyTo: "msg-a-1", Private: true, Sequence: 1,
	})
	hub := newChannelReplyMirrorHub(items, true)
	s := newMirrorTestService(t, hub, anchors)

	args, err := json.Marshal(map[string]string{"text": reply})
	if err != nil {
		t.Fatal(err)
	}
	res := s.Tool(t.Context(), assistant.ToolCall{
		Name: channelroute.ReplyTool, Arguments: args, MachineID: machine, SessionID: "m1",
	})
	if res.IsError {
		t.Fatalf("channel_reply error: %+v", res)
	}

	s.TurnEnded(t.Context(), assistant.SessionRef{MachineID: machine, SessionID: "m1"})

	waitUntil(t, "chat_b and Feishu mirrors", func() bool {
		return len(hub.sendsByChannel("chat_b")) == 1 && len(hub.snapshotFeishuPosts()) == 1
	})

	// chat_a received only the explicit channel_reply, never the duplicate turn-end mirror.
	chatASends := hub.sendsByChannel("chat_a")
	if len(chatASends) != 1 || chatASends[0]["kind"] != channel.OutAnswer || chatASends[0]["text"] != reply {
		t.Fatalf("chat_a sends = %+v, want only the single channel_reply answer", chatASends)
	}

	// chat_b received the mirror without asked_elsewhere and without the internal handoff text.
	chatBText, _ := hub.sendsByChannel("chat_b")[0]["text"].(string)
	if !strings.HasSuffix(chatBText, "\n\n"+wrapUp) || strings.Contains(chatBText, "asked elsewhere") || strings.Contains(chatBText, handoff) {
		t.Fatalf("chat_b mirror leaked relay or asked_elsewhere: %q", chatBText)
	}

	// Feishu received the mirror card without Asked elsewhere and without the internal handoff text.
	feishuCard, _ := hub.snapshotFeishuPosts()[0]["card"].(string)
	if !strings.Contains(feishuCard, wrapUp) || strings.Contains(feishuCard, "Asked elsewhere") || strings.Contains(feishuCard, handoff) {
		t.Fatalf("Feishu mirror card leaked relay or Asked elsewhere: %s", feishuCard)
	}
}

// A failed channel_reply must not suppress the turn-end mirror for that channel.
func TestFailedChannelReplyDoesNotSuppressMirror(t *testing.T) {
	const (
		handoff = "Internal milestone handoff for failed reply test."
		wrapUp  = "Turn completed."
	)
	convSrc := &proto.MessageSource{Kind: proto.SourceConversation, ConversationID: "dir-2", Title: "Direction"}
	relayText := prompts.RelayMessageText(
		prompts.RenderRelay(prompts.Relay{
			FromID: "dir-2", FromTitle: "Direction", Tool: "conversation_send", Hop: 1, MaxHops: 3, Text: handoff,
		}),
		convSrc,
		"relay-2",
	)
	items := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: relayText, Source: convSrc},
		{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: wrapUp},
	}
	anchors := channelroute.Anchors(nil).With(machine, "m1", assistantwire.ChannelAnchor{
		Contribution: "chat_a", ReplyTo: "msg-a-2", Private: true, Sequence: 1,
	})
	hub := newChannelReplyMirrorHub(items, false)
	hub.failChannel = "chat_a"
	s := newMirrorTestService(t, hub, anchors)

	args, _ := json.Marshal(map[string]string{"text": "Attempting reply"})
	res := s.Tool(t.Context(), assistant.ToolCall{
		Name: channelroute.ReplyTool, Arguments: args, MachineID: machine, SessionID: "m1",
	})
	if !res.IsError {
		t.Fatal("expected channel_reply to fail on first send")
	}

	s.TurnEnded(t.Context(), assistant.SessionRef{MachineID: machine, SessionID: "m1"})
	waitUntil(t, "chat_a fallback mirror after failed channel_reply", func() bool {
		return len(hub.sendsByChannel("chat_a")) == 1 && len(hub.sendsByChannel("chat_b")) == 1
	})
	got, _ := hub.sendsByChannel("chat_a")[0]["text"].(string)
	if !strings.HasSuffix(got, "\n\n"+wrapUp) || strings.Contains(got, "asked elsewhere") || strings.Contains(got, handoff) {
		t.Fatalf("chat_a mirror = %q", got)
	}
}

// Normal cross-device owner questions continue to render asked_elsewhere on both plugin channels and Feishu.
func TestCrossDeviceOwnerQuestionPreservesAskedElsewhere(t *testing.T) {
	const (
		question = "What is tomorrow's weather?"
		answer   = "Sunny and 22C."
	)
	items := []proto.Item{
		{ID: "u1", Seq: 1, Role: "user", Kind: proto.KindText, Text: question, ClientMsgID: "app-q-1"},
		{ID: "a1", Seq: 2, Role: "assistant", Kind: proto.KindText, Text: answer},
	}
	hub := newChannelReplyMirrorHub(items, true)
	s := newMirrorTestService(t, hub, nil)

	s.TurnEnded(t.Context(), assistant.SessionRef{MachineID: machine, SessionID: "m1"})
	waitUntil(t, "plugin and Feishu mirrors for owner question", func() bool {
		return len(hub.sendsByChannel("chat_a")) == 1 && len(hub.sendsByChannel("chat_b")) == 1 && len(hub.snapshotFeishuPosts()) == 1
	})

	for _, ch := range []string{"chat_a", "chat_b"} {
		got, _ := hub.sendsByChannel(ch)[0]["text"].(string)
		if !strings.Contains(got, "asked elsewhere: "+question) || !strings.HasSuffix(got, "\n\n"+answer) {
			t.Fatalf("%s mirror = %q, want asked elsewhere + answer", ch, got)
		}
	}
	feishuCard, _ := hub.snapshotFeishuPosts()[0]["card"].(string)
	if !strings.Contains(feishuCard, "Asked elsewhere: "+question) || !strings.Contains(feishuCard, answer) {
		t.Fatalf("Feishu mirror card = %s, want Asked elsewhere + answer", feishuCard)
	}
}
