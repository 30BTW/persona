package channelroute

import (
	"testing"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"github.com/nwverse/persona/server/internal/wireids"
)

func rootAnchorKeys(mode channel.ThreadMode, private channel.PrivatePolicy, group channel.GroupPolicy, m channel.Message) Keys {
	v := channel.View{Capabilities: channel.Capabilities{Threads: true}}
	return ForSaved(v, mode, private, group, nil).Keys(m)
}

func TestRootAnchorMarksPerChatDirectAndHybridGroup(t *testing.T) {
	direct := channel.Message{
		ChatID: "dm-a", TopicID: "root-1", ChatKind: channel.ChatKindDirect,
		Thread: "dm-a:root-1", Owner: boolPtr(true),
	}
	group := channel.Message{
		ChatID: "g-a", TopicID: "root-1", ChatKind: channel.ChatKindGroup,
		Thread: "g-a:root-1", Owner: boolPtr(true),
	}

	for _, tc := range []struct {
		name    string
		mode    channel.ThreadMode
		private channel.PrivatePolicy
		group   channel.GroupPolicy
		msg     channel.Message
		wantKey string
	}{
		{"legacy per_chat_and_topic direct", channel.ThreadModePerChatAndTopic, channel.PrivatePolicy{}, channel.GroupPolicy{}, direct, DirectKey("dm-a")},
		{"explicit per_chat hybrid direct", "", channel.PrivatePolicyPerChat(), channel.GroupPolicyHybrid(), direct, DirectKey("dm-a")},
		{"explicit per_chat hybrid group", "", channel.PrivatePolicyPerChat(), channel.GroupPolicyHybrid(), group, GroupKey("g-a")},
		{"legacy per_group_and_topic group", channel.ThreadModePerGroupAndTopic, channel.PrivatePolicy{}, channel.GroupPolicy{}, group, GroupKey("g-a")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keys := rootAnchorKeys(tc.mode, tc.private, tc.group, tc.msg)
			chatID, topicID, chatKey, ok := keys.RootAnchor()
			if !ok || chatID != tc.msg.ChatID || topicID != "root-1" || chatKey != tc.wantKey {
				t.Fatalf("RootAnchor = %q/%q/%q/%v, want %s", chatID, topicID, chatKey, ok, tc.wantKey)
			}
		})
	}
}

func TestRootAnchorExcludesGuestAndOtherGroupPolicies(t *testing.T) {
	direct := channel.Message{
		ChatID: "dm-a", TopicID: "root-1", ChatKind: channel.ChatKindDirect,
		Thread: "dm-a:root-1", Owner: boolPtr(true),
	}
	guest := direct
	guest.GuestWindowRoute = true

	for _, tc := range []struct {
		name    string
		mode    channel.ThreadMode
		private channel.PrivatePolicy
		group   channel.GroupPolicy
		msg     channel.Message
	}{
		{"guest window", channel.ThreadModePerChatAndTopic, channel.PrivatePolicy{}, channel.GroupPolicy{}, guest},
		{"guest identity", channel.ThreadModePerChatAndTopic, channel.PrivatePolicy{}, channel.GroupPolicy{}, func() channel.Message {
			m := direct
			m.Guest = &wire.ChannelGuestIdentity{SenderID: "guest-1"}
			return m
		}()},
		{"topic group policy", "", channel.PrivatePolicyTarget(), channel.GroupPolicyTopic(), channel.Message{
			ChatID: "g-a", TopicID: "root-1", ChatKind: channel.ChatKindGroup, Owner: boolPtr(true),
		}},
		{"message group policy", "", channel.PrivatePolicyTarget(), channel.GroupPolicyMessage(), channel.Message{
			ChatID: "g-a", TopicID: "root-1", ChatKind: channel.ChatKindGroup, Owner: boolPtr(true),
		}},
		{"shared group policy", "", channel.PrivatePolicyTarget(), channel.GroupPolicyShared(), channel.Message{
			ChatID: "g-a", TopicID: "root-1", ChatKind: channel.ChatKindGroup, Owner: boolPtr(true),
		}},
		{"opaque legacy thread", "", channel.PrivatePolicy{}, channel.GroupPolicy{}, channel.Message{
			ChatID: "dm-a", ChatKind: channel.ChatKindDirect, Thread: "opaque", Owner: boolPtr(true),
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			keys := rootAnchorKeys(tc.mode, tc.private, tc.group, tc.msg)
			if _, _, _, ok := keys.RootAnchor(); ok {
				t.Fatalf("unexpected root anchor eligibility for %+v", keys)
			}
		})
	}
}

func boolPtr(v bool) *bool { return &v }

func seedChatTopic(t *testing.T, topics *assistantwire.ChannelTopics, chatKey, machine, session string, at time.Time) *assistantwire.ChannelTopics {
	t.Helper()
	topics = CloneTopics(topics)
	id := assistantwire.ChannelTopicID("chat-entity")
	topics.Entities[id] = assistantwire.ChannelTopic{
		Generation: 1,
		Binding:    assistantwire.ChannelThreadBinding{MachineID: wireids.MachineID(machine), SessionID: wireids.SessionID(session), At: at},
	}
	topics.Aliases[chatKey] = id
	return topics
}

func rootAnchors(chatID, rootID, machine, session string) Anchors {
	return Anchors(nil).With(machine, session, assistantwire.ChannelAnchor{
		Contribution: "examplechat",
		ChatID:       assistantwire.ChannelChatID(chatID),
		ReplyTo:      rootID,
		Sequence:     1,
	})
}

func TestRootBindingSeedsFromActiveChatRouteAndAnchor(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	chatID, rootID := "dm-a", "root-1"
	keys := rootAnchorKeys(channel.ThreadModePerChatAndTopic, channel.PrivatePolicy{}, channel.GroupPolicy{},
		channel.Message{ChatID: chatID, TopicID: rootID, ChatKind: channel.ChatKindDirect, Thread: chatID + ":" + rootID})
	topics := seedChatTopic(t, nil, DirectKey(chatID), "server", "root-session", now)
	anchors := rootAnchors(chatID, rootID, "server", "root-session")

	binding := RootBinding(topics, anchors, "examplechat", keys, now, ThreadsKeepFor)
	if binding == nil || binding.SessionID != "root-session" || binding.MachineID != "server" {
		t.Fatalf("binding = %+v, want root-session", binding)
	}
}

func TestRootBindingFailsClosed(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	chatID, rootID := "dm-a", "root-1"
	msg := channel.Message{ChatID: chatID, TopicID: rootID, ChatKind: channel.ChatKindDirect, Thread: chatID + ":" + rootID}
	keys := rootAnchorKeys(channel.ThreadModePerChatAndTopic, channel.PrivatePolicy{}, channel.GroupPolicy{}, msg)

	cases := []struct {
		name    string
		topics  *assistantwire.ChannelTopics
		anchors Anchors
		ttl     time.Duration
	}{
		{"no chat route", nil, rootAnchors(chatID, rootID, "server", "root-session"), ThreadsKeepFor},
		{"expired chat route", seedChatTopic(t, nil, DirectKey(chatID), "server", "root-session", now.Add(-48*time.Hour)),
			rootAnchors(chatID, rootID, "server", "root-session"), 24 * time.Hour},
		{"missing anchor", seedChatTopic(t, nil, DirectKey(chatID), "server", "root-session", now),
			Anchors(nil), ThreadsKeepFor},
		{"other chat anchor", seedChatTopic(t, nil, DirectKey(chatID), "server", "root-session", now),
			rootAnchors("dm-b", rootID, "server", "root-session"), ThreadsKeepFor},
		{"other channel anchor", seedChatTopic(t, nil, DirectKey(chatID), "server", "root-session", now),
			rootAnchors(chatID, rootID, "server", "root-session"), ThreadsKeepFor},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			anchors := tc.anchors
			if tc.name == "other channel anchor" {
				anchors = Anchors(nil).With("server", "root-session", assistantwire.ChannelAnchor{
					Contribution: "other", ChatID: assistantwire.ChannelChatID(chatID), ReplyTo: rootID, Sequence: 1,
				})
			}
			if got := RootBinding(tc.topics, anchors, "examplechat", keys, now, tc.ttl); got != nil {
				t.Fatalf("unexpected binding %+v", got)
			}
		})
	}
}

func TestBindKeysWithRootDoesNotOverwriteExistingTopic(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	chatID, rootID := "dm-a", "root-1"
	topicKey := TopicKey(chatID, rootID)
	keys := rootAnchorKeys(channel.ThreadModePerChatAndTopic, channel.PrivatePolicy{}, channel.GroupPolicy{},
		channel.Message{ChatID: chatID, TopicID: rootID, ChatKind: channel.ChatKindDirect, Thread: chatID + ":" + rootID})

	// Existing structured topic entity must not be replaced by the anchor.
	topics := seedChatTopic(t, nil, DirectKey(chatID), "server", "root-session", now)
	existing := assistantwire.ChannelTopicID("topic-existing")
	topics.Entities[existing] = assistantwire.ChannelTopic{
		Generation: 3,
		Binding:    assistantwire.ChannelThreadBinding{MachineID: "server", SessionID: "topic-session", At: now},
	}
	topics.Aliases[topicKey] = existing
	anchors := rootAnchors(chatID, rootID, "server", "root-session")

	next := BindKeysWithRoot(topics, keys, "new-topic", now, ThreadsKeepFor, anchors, "examplechat")
	got := next.Entities[existing]
	if got.Binding.SessionID != "topic-session" || got.Generation != 3 {
		t.Fatalf("existing topic overwritten: %+v", got)
	}

	// First topic key gets the inherited binding on the new entity.
	fresh := seedChatTopic(t, nil, DirectKey(chatID), "server", "root-session", now)
	next = BindKeysWithRoot(fresh, keys, "new-topic", now, ThreadsKeepFor, anchors, "examplechat")
	topic := next.Entities["new-topic"]
	if topic.Binding.SessionID != "root-session" || topic.Generation != 1 {
		t.Fatalf("new topic not seeded: %+v", topic)
	}
	if next.Aliases[topicKey] != "new-topic" {
		t.Fatalf("topic alias not bound: %+v", next.Aliases)
	}
}

func TestRootBindingRejectsRewrittenPrimaryKey(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	chatID, rootID := "dm-a", "root-1"
	keys := rootAnchorKeys(channel.ThreadModePerChatAndTopic, channel.PrivatePolicy{}, channel.GroupPolicy{},
		channel.Message{ChatID: chatID, TopicID: rootID, ChatKind: channel.ChatKindDirect, Thread: chatID + ":" + rootID})
	// Simulate key rewriting by clearing the topic primary: the caller checks Primary against TopicKey.
	keys.primary = DirectKey(chatID)
	topics := seedChatTopic(t, nil, DirectKey(chatID), "server", "root-session", now)
	anchors := rootAnchors(chatID, rootID, "server", "root-session")
	if got := RootBinding(topics, anchors, "examplechat", keys, now, ThreadsKeepFor); got != nil {
		t.Fatalf("rewritten key inherited: %+v", got)
	}
}
