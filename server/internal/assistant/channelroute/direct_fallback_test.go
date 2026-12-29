package channelroute_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
)

// legacyTopLevelDirect is the owner's bare "@self" / "/agent" message in a private chat main window on the empty
// (legacy) thread mode the shipped larkx default uses: the connector keys it by the message's own id, unique per
// top-level message.
func legacyTopLevelDirect(chat, msgID string) channel.Message {
	return channel.Message{ID: msgID, ChatID: chat, ChatKind: channel.ChatKindDirect, Thread: chat + ":" + msgID}
}

func legacyRouting() channelroute.Routing {
	return channelroute.For(channel.View{Capabilities: channel.Capabilities{Threads: true}}, "")
}

// The full-session visitor anchor binds the stable direct-chat window key as primary and the answer thread key as
// alias, so the ordinary dual-key path stores both on one topic.
func TestGuestWindowAnchorKeysPairDirectAndTopic(t *testing.T) {
	const chat, root = "oc_chat_main", "om_root_1"
	k := legacyRouting().Keys(channelroute.GuestThreadMessage(chat, root))
	if k.Primary() != channelroute.DirectKey(chat) {
		t.Fatalf("anchor primary = %q, want %q", k.Primary(), channelroute.DirectKey(chat))
	}
	if k.Alias() != chat+":"+root {
		t.Fatalf("anchor alias = %q, want legacy topic %q", k.Alias(), chat+":"+root)
	}
}

// End-to-end routing-state closure: after the visitor anchor binds DirectKey + chat:root to one topic, every later
// bare top-level owner message (each with a different unique legacy thread) resolves to that same direct key, while
// an in-topic reply keeps resolving by the stable chat:root key.
func TestMainWindowAndTopicConvergeOnVisitorPin(t *testing.T) {
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	const chat, root = "oc_chat_main", "om_root_1"
	topics := &assistantwire.ChannelTopics{
		Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{},
		Aliases:  map[string]assistantwire.ChannelTopicID{},
	}
	// Mirror resolveThreadTopicLocked's BindKeys for the guest anchor, then record the binding like refreshedThreadPrefs.
	anchor := legacyRouting().Keys(channelroute.GuestThreadMessage(chat, root))
	topics = channelroute.BindKeys(topics, anchor, "topic_guest", now, channelroute.ThreadsKeepFor)
	topics.Entities["topic_guest"] = assistantwire.ChannelTopic{Generation: 1, Binding: assistantwire.ChannelThreadBinding{
		MachineID: "mac-1", SessionID: "sess_guest_full", At: now,
	}}

	for i, msgID := range []string{"om_owner_1", "om_owner_2", "om_owner_3"} {
		k := legacyRouting().Keys(legacyTopLevelDirect(chat, msgID))
		if k.DirectChat() != chat {
			t.Fatalf("msg %d: DirectChat = %q", i, k.DirectChat())
		}
		got := channelroute.ResolveRouteKeys(topics, k, now, channelroute.ThreadsKeepFor)
		if got.Primary() != channelroute.DirectKey(chat) {
			t.Fatalf("top-level %s resolved to %q, want %q", msgID, got.Primary(), channelroute.DirectKey(chat))
		}
		if topics.Aliases[got.Primary()] != "topic_guest" {
			t.Fatalf("top-level %s did not reach the guest topic", msgID)
		}
	}

	// An in-topic reply uses the stable root thread and must not be redirected to the window key.
	reply := legacyRouting().Keys(channel.Message{ChatID: chat, ChatKind: channel.ChatKindDirect, TopicID: root, Thread: chat + ":" + root})
	if reply.Primary() != chat+":"+root || reply.DirectChat() != "" {
		t.Fatalf("topic reply keys = %+v", reply)
	}
	if got := channelroute.ResolveRouteKeys(topics, reply, now, channelroute.ThreadsKeepFor); topics.Aliases[got.Primary()] != "topic_guest" {
		t.Fatalf("topic reply %q did not reach the guest topic", got.Primary())
	}
}

// The read fallback is read-only: the producer's unique per-message keys are never written into the alias map, so many
// top-level messages keep the alias budget flat.
func TestMainWindowFallbackDoesNotAliasDynamicKeys(t *testing.T) {
	now := time.Now().UTC()
	const chat = "oc_budget"
	topics := channelroute.BindKeys(nil, channelroute.Keys{}, "", now, channelroute.ThreadsKeepFor)
	id := assistantwire.ChannelTopicID("topic_guest")
	topics.Entities[id] = assistantwire.ChannelTopic{Generation: 1, Binding: assistantwire.ChannelThreadBinding{SessionID: "s", At: now}}
	topics.Aliases[channelroute.DirectKey(chat)] = id
	before := len(topics.Aliases)
	for _, msgID := range []string{"om_a", "om_b", "om_c"} {
		k := legacyRouting().Keys(legacyTopLevelDirect(chat, msgID))
		_ = channelroute.ResolveRouteKeys(topics, k, now, channelroute.ThreadsKeepFor)
	}
	if len(topics.Aliases) != before {
		t.Fatalf("fallback mutated aliases %d -> %d", before, len(topics.Aliases))
	}
}

// Without a pin the dynamic key is left untouched so the ordinary first-message route is created.
func TestMainWindowFallbackWithoutPinKeepsDynamicKey(t *testing.T) {
	now := time.Now().UTC()
	topics := &assistantwire.ChannelTopics{Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{}, Aliases: map[string]assistantwire.ChannelTopicID{}}
	k := legacyRouting().Keys(legacyTopLevelDirect("oc_unpinned", "om_x"))
	got := channelroute.ResolveRouteKeys(topics, k, now, channelroute.ThreadsKeepFor)
	if got.Primary() != "oc_unpinned:om_x" {
		t.Fatalf("unpinned primary = %q, want the dynamic legacy key", got.Primary())
	}
}

// An expired pin must not catch a top-level message; a dead route is not a fallback and a fresh route may start.
func TestMainWindowFallbackIgnoresExpiredPin(t *testing.T) {
	now := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC)
	const chat = "oc_expired"
	id := assistantwire.ChannelTopicID("topic_old")
	topics := &assistantwire.ChannelTopics{
		Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{id: {Generation: 1, Binding: assistantwire.ChannelThreadBinding{SessionID: "old", At: now.Add(-channelroute.ThreadsKeepFor - time.Hour)}}},
		Aliases:  map[string]assistantwire.ChannelTopicID{channelroute.DirectKey(chat): id},
	}
	k := legacyRouting().Keys(legacyTopLevelDirect(chat, "om_new"))
	got := channelroute.ResolveRouteKeys(topics, k, now, channelroute.ThreadsKeepFor)
	if got.Primary() != chat+":om_new" {
		t.Fatalf("expired pin resolved to %q, want dynamic key", got.Primary())
	}
}

// Different chats never share a pin: chat B's top-level message cannot resolve chat A's direct key.
func TestMainWindowFallbackDoesNotCrossChats(t *testing.T) {
	now := time.Now().UTC()
	topics := &assistantwire.ChannelTopics{
		Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{"t": {Binding: assistantwire.ChannelThreadBinding{SessionID: "sess_a", At: now}}},
		Aliases:  map[string]assistantwire.ChannelTopicID{channelroute.DirectKey("oc_a"): "t"},
	}
	k := legacyRouting().Keys(legacyTopLevelDirect("oc_b", "om_b1"))
	got := channelroute.ResolveRouteKeys(topics, k, now, channelroute.ThreadsKeepFor)
	if got.Primary() != "oc_b:om_b1" {
		t.Fatalf("chat B resolved to %q, must stay on its own dynamic key", got.Primary())
	}
}

// per_chat_and_topic already routes a bare direct message to DirectKey natively; the legacy fallback must not alter it.
func TestMainWindowFallbackOnlyAppliesToLegacyMode(t *testing.T) {
	routing := channelroute.For(channel.View{Capabilities: channel.Capabilities{Threads: true}}, channel.ThreadModePerChatAndTopic)
	k := routing.Keys(channel.Message{ID: "om_1", ChatID: "oc_pct", ChatKind: channel.ChatKindDirect, Thread: "oc_pct:om_1"})
	if k.Primary() != channelroute.DirectKey("oc_pct") || k.DirectChat() != "" {
		t.Fatalf("per_chat keys = %+v, want native DirectKey without legacy directChat hint", k)
	}
}

// In per_chat_and_topic the product semantics keep each topic separate from the chat window, so the guest hint must
// not collapse them: the anchor stays on the structured topic key.
func TestGuestWindowHintDoesNotCollapsePerChatAndTopic(t *testing.T) {
	routing := channelroute.For(channel.View{Capabilities: channel.Capabilities{Threads: true}}, channel.ThreadModePerChatAndTopic)
	k := routing.Keys(channelroute.GuestThreadMessage("oc_pct", "om_root"))
	if k.Primary() != channelroute.TopicKey("oc_pct", "om_root") {
		t.Fatalf("per_chat anchor primary = %q, want structured topic key", k.Primary())
	}
}

// The GuestWindowRoute hint is in-process only: a JSON payload carrying it cannot set the field.
func TestGuestWindowHintNeverCrossesWire(t *testing.T) {
	var m channel.Message
	if err := json.Unmarshal([]byte(`{"chat_id":"oc","chat_kind":"direct","guest_window_route":true}`), &m); err != nil {
		t.Fatal(err)
	}
	if m.GuestWindowRoute {
		t.Fatal("a plugin JSON payload must not set GuestWindowRoute")
	}
}
