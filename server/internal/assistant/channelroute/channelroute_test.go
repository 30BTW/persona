package channelroute_test

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/channel"
)

// per_chat_and_topic keeps one conversation per direct chat and per topic inside one; the other modes keep sending
// direct chats to the channel's target.
func TestChannelRouteKeysPerChatAndTopic(t *testing.T) {
	direct := channelroute.DirectKey("dm")
	for _, tc := range []struct {
		name              string
		kind              channel.ChatKind
		chat, topic, want string
	}{
		{"direct chat", channel.ChatKindDirect, "dm", "", direct},
		{"topic in a direct chat", channel.ChatKindDirect, "dm", "root", channelroute.TopicKey("dm", "root")},
		{"group", channel.ChatKindGroup, "group", "", channelroute.GroupKey("group")},
		{"group topic", channel.ChatKindTopic, "group", "root", channelroute.TopicKey("group", "root")},
		{"direct without chat", channel.ChatKindDirect, " ", "", "legacy"},
		{"topic without topic ID", channel.ChatKindTopic, "group", "", "legacy"},
		{"future kind", "future", "chat", "", "legacy"},
	} {
		routing := channelroute.For(channel.View{}, channel.ThreadModePerChatAndTopic)
		m := channel.Message{ChatKind: tc.kind, ChatID: tc.chat, TopicID: tc.topic, Thread: " legacy "}
		if got := routing.Keys(m).Primary(); got != tc.want {
			t.Errorf("%s: got %q, want %q", tc.name, got, tc.want)
		}
	}
	if channelroute.DirectKey("x") == channelroute.GroupKey("x") {
		t.Fatal("a direct chat and a group with the same id must not share a conversation")
	}
	m := channel.Message{ChatKind: channel.ChatKindDirect, ChatID: "dm", TopicID: "root", Thread: "dm:root"}
	for _, mode := range []channel.ThreadMode{channel.ThreadModePerTopic, channel.ThreadModePerGroupAndTopic, channel.ThreadModeChannelDefault} {
		if got := channelroute.For(channel.View{}, mode).Keys(m); got.Primary() != "" || got.Alias() != "" || got.Topic() != "" {
			t.Errorf("%s: direct chat routed to %+v, want the channel's target", mode, got)
		}
	}
	if got := channelroute.For(channel.View{}, channel.ThreadModePerChatAndTopic).Keys(m); got.Alias() != "dm:root" || got.Topic() != got.Primary() {
		t.Errorf("topic in a direct chat keeps the plugin's thread as an alias: %+v", got)
	}
}
