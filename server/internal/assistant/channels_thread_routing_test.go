package assistant

import (
	"net/http"
	"testing"

	"github.com/nwverse/persona/server/internal/channel"
)

// per_chat_and_topic keeps one conversation per direct chat and per topic inside one; the other modes keep sending
// direct chats to the channel's target.
func TestChannelRouteKeysPerChatAndTopic(t *testing.T) {
	direct := channelDirectRouteKey("dm")
	for _, tc := range []struct {
		name              string
		kind              channel.ChatKind
		chat, topic, want string
	}{
		{"direct chat", channel.ChatKindDirect, "dm", "", direct},
		{"topic in a direct chat", channel.ChatKindDirect, "dm", "root", channelTopicRouteKey("dm", "root")},
		{"group", channel.ChatKindGroup, "group", "", channelGroupRouteKey("group")},
		{"group topic", channel.ChatKindTopic, "group", "root", channelTopicRouteKey("group", "root")},
		{"direct without chat", channel.ChatKindDirect, " ", "", "legacy"},
		{"topic without topic ID", channel.ChatKindTopic, "group", "", "legacy"},
		{"future kind", "future", "chat", "", "legacy"},
	} {
		routing := threadRouting(channel.View{}, channel.ThreadModePerChatAndTopic)
		m := channel.Message{ChatKind: tc.kind, ChatID: tc.chat, TopicID: tc.topic, Thread: " legacy "}
		if got := routing.keys(m).primary; got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
	if channelDirectRouteKey("x") == channelGroupRouteKey("x") {
		t.Fatal("a direct chat and a group with the same id must not share a conversation")
	}
	m := channel.Message{ChatKind: channel.ChatKindDirect, ChatID: "dm", TopicID: "root", Thread: "dm:root"}
	for _, mode := range []channel.ThreadMode{channel.ThreadModePerTopic, channel.ThreadModePerGroupAndTopic, channel.ThreadModeChannelDefault} {
		if got := threadRouting(channel.View{}, mode).keys(m); got.primary != "" || got.alias != "" || got.topic != "" {
			t.Errorf("%s: direct chat routed to %+v, want the channel's target", mode, got)
		}
	}
	if got := threadRouting(channel.View{}, channel.ThreadModePerChatAndTopic).keys(m); got.alias != "dm:root" || got.topic != got.primary {
		t.Errorf("topic in a direct chat keeps the plugin's thread as an alias: %+v", got)
	}
}

func TestPerChatAndTopicDeliversEachChatToItsOwnConversation(t *testing.T) {
	s, f, _ := threadsChannelService(t, true)
	ctx := t.Context()
	rec := channelAPIRequest(t, s, http.MethodPut, "/api/v1/channels/examplechat", "full", `{"thread_mode":"per_chat_and_topic"}`)
	if rec.Code != http.StatusOK {
		t.Fatal(rec.Code, rec.Body.String())
	}
	if d := getChannelDetail(t, s, "examplechat"); d.ThreadMode != channel.ThreadModePerChatAndTopic ||
		d.TargetOverride == nil || d.TargetOverride.Mode != channel.TargetOverrideChatsAndTopics {
		t.Fatalf("detail mode %q, override %+v", d.ThreadMode, d.TargetOverride)
	}
	// The first message of each chat or topic starts a conversation of its own and binds that chat's route key.
	first := func(m channel.Message, key string) string {
		t.Helper()
		starts := f.sent()
		if err := s.channelForward(ctx, "examplechat", m); err != nil {
			t.Fatalf("%s: %v", m.ID, err)
		}
		bound := boundThread(s, key)
		if f.sent() != starts+1 || bound == "" || bound == "m1" {
			t.Fatalf("%s: %d starts (was %d), bound to %q, want a new conversation", m.ID, f.sent(), starts, bound)
		}
		registerAssistantSession(f, bound)
		return bound
	}
	dmA := first(channel.Message{ID: "a1", Text: "first in A", ChatID: "dm-a", ChatKind: channel.ChatKindDirect, Thread: "dm-a:a1"}, channelDirectRouteKey("dm-a"))
	dmB := first(channel.Message{ID: "b1", Text: "first in B", ChatID: "dm-b", ChatKind: channel.ChatKindDirect, Thread: "dm-b:b1"}, channelDirectRouteKey("dm-b"))
	group := first(channel.Message{ID: "g1", Text: "in the group", ChatID: "group", ChatKind: channel.ChatKindGroup, Thread: "group:g1"}, channelGroupRouteKey("group"))
	topic := first(channel.Message{ID: "t1", Text: "in a topic", ChatID: "dm-a", ChatKind: channel.ChatKindDirect, TopicID: "root", Thread: "dm-a:root"}, channelTopicRouteKey("dm-a", "root"))
	seen := map[string]bool{}
	for _, session := range []string{dmA, dmB, group, topic} {
		if seen[session] {
			t.Fatalf("two chats share conversation %q: %v", session, []string{dmA, dmB, group, topic})
		}
		seen[session] = true
	}
	// A later message in the same chat goes to that chat's conversation, whatever the plugin's own thread says.
	again := func(m channel.Message, want string) {
		t.Helper()
		starts := f.sent()
		if err := s.channelForward(ctx, "examplechat", m); err != nil {
			t.Fatalf("%s: %v", m.ID, err)
		}
		if f.sent() != starts || lastSendOnceSession(f) != want {
			t.Fatalf("%s: %d starts (was %d), sent to %q, want %q", m.ID, f.sent(), starts, lastSendOnceSession(f), want)
		}
	}
	again(channel.Message{ID: "a2", Text: "again in A", ChatID: "dm-a", ChatKind: channel.ChatKindDirect, Thread: "dm-a:a2"}, dmA)
	again(channel.Message{ID: "g2", Text: "again in the group", ChatID: "group", ChatKind: channel.ChatKindGroup, Thread: "group:g2"}, group)
	again(channel.Message{ID: "t2", Text: "again in the topic", ChatID: "dm-a", ChatKind: channel.ChatKindDirect, TopicID: "root", Thread: "dm-a:root"}, topic)
	if rt, err := s.channelTarget(ctx, "examplechat"); err != nil || !rt.main || rt.session.SessionID != "m1" {
		t.Fatalf("per-chat routing moved the default target: %+v, %v", rt, err)
	}
}
