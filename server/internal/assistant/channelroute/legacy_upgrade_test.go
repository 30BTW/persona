package channelroute_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
)

func TestTopicOpenedOnLegacyDirectMessageKeepsItsOwnBinding(t *testing.T) {
	routing := sharedDMRouting(t, sharedDMView(), channel.PrivatePolicyPerChat(), channel.GroupPolicyShared())
	now := time.Unix(1_800_000_000, 0).UTC()
	const ttl = time.Hour
	const chat, root, thread = "direct-chat", "root-message", "direct-chat:root-message"
	chatKey, topicKey := channelroute.DirectKey(chat), channelroute.TopicKey(chat, root)
	main := assistantwire.ChannelTopic{Generation: 3, Binding: assistantwire.ChannelThreadBinding{
		MachineID: "server", SessionID: "main-session", At: now.Add(-time.Minute),
	}}
	// Larkx sent chat:message for the bare message and sends the same chat:root after a topic is opened on it.
	// Old per_chat + shared saved both keys on the main conversation, without a StructuredKey.
	stored := &assistantwire.ChannelTopics{
		Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{"main": main},
		Aliases:  map[string]assistantwire.ChannelTopicID{chatKey: "main", thread: "main"},
	}
	bare := channelroute.ResolveRouteKeys(stored, routing.Keys(sharedDMMsg(channel.ChatKindDirect, chat, "", thread)), now, ttl)
	if bare.Primary() != chatKey || bare.Alias() != "" || stored.Aliases[bare.Primary()] != "main" {
		t.Fatalf("bare message lost the saved main route: %+v", bare)
	}

	for _, name := range []string{"no root anchor", "with root anchor"} {
		t.Run(name, func(t *testing.T) {
			var anchors channelroute.Anchors
			var wantSession string
			if name == "with root anchor" {
				wantSession = string(main.Binding.SessionID)
				anchors = anchors.With("server", wantSession, assistantwire.ChannelAnchor{
					Contribution: "larkx", ChatID: chat, ReplyTo: root, Sequence: 1,
				})
			}
			keys := channelroute.ResolveRouteKeys(stored, routing.Keys(sharedDMMsg(channel.ChatKindDirect, chat, root, thread)), now, ttl)
			if keys.Primary() != topicKey || keys.Alias() != "" || keys.Topic() != topicKey {
				t.Fatalf("topic matched the main conversation's opaque alias: %+v", keys)
			}
			next := channelroute.BindKeysWithRoot(stored, keys, "topic", now, ttl, anchors, "larkx")
			if want := map[string]assistantwire.ChannelTopicID{chatKey: "main", thread: "main", topicKey: "topic"}; !reflect.DeepEqual(next.Aliases, want) {
				t.Fatalf("aliases after first topic message = %v, want %v", next.Aliases, want)
			}
			if got := next.Entities["topic"]; got.Generation != 1 || got.StructuredKey != topicKey || string(got.Binding.SessionID) != wantSession {
				t.Fatalf("new topic = %+v, want its own route seeded with session %q", got, wantSession)
			}
			reset := channelroute.ResetBinding(next, "topic", now)
			if next.Entities["main"] != main || reset.Entities["main"] != main {
				t.Fatal("creating or resetting the topic changed the main route")
			}
		})
	}
}

func TestHybridTopicDoesNotJoinLegacySharedTopic(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	const ttl = time.Hour
	const chat, rootA, rootB, reused = "direct-chat", "root-a", "root-b", "reused-thread"
	view := sharedDMView()
	hybrid := sharedDMRouting(t, view, channel.PrivatePolicyPerChat(), channel.GroupPolicyHybrid())
	shared := sharedDMRouting(t, view, channel.PrivatePolicyPerChat(), channel.GroupPolicyShared())
	topicA, topicB := channelroute.TopicKey(chat, rootA), channelroute.TopicKey(chat, rootB)
	// Hybrid saved both the alias and StructuredKey for A. Old shared saved B's structured alias in the index,
	// but omitted the entity's StructuredKey. Both saved conversations must survive when A later reports B's thread.
	stored := &assistantwire.ChannelTopics{
		Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{
			"a": {Generation: 2, StructuredKey: topicA, Binding: assistantwire.ChannelThreadBinding{MachineID: "server", SessionID: "session-a", At: now}},
			"b": {Generation: 3, Binding: assistantwire.ChannelThreadBinding{MachineID: "server", SessionID: "session-b", At: now}},
		},
		Aliases: map[string]assistantwire.ChannelTopicID{topicA: "a", "original-thread-a": "a", topicB: "b", reused: "b"},
	}
	a := channelroute.ResolveRouteKeys(stored, hybrid.Keys(sharedDMMsg(channel.ChatKindDirect, chat, rootA, reused)), now, ttl)
	if a.Primary() != topicA || a.Alias() != "" || a.Topic() != topicA {
		t.Fatalf("topic A matched topic B's thread: %+v", a)
	}
	if got := channelroute.BindKeys(stored, a, "a", now, ttl); !reflect.DeepEqual(got, stored) {
		t.Fatalf("binding topic A changed the saved routes: %+v", got)
	}

	b := channelroute.ResolveRouteKeys(stored, shared.Keys(sharedDMMsg(channel.ChatKindDirect, chat, rootB, reused)), now, ttl)
	if b.Primary() != topicB || b.Alias() != reused || b.Topic() != topicB {
		t.Fatalf("topic B did not keep its own old alias: %+v", b)
	}
	wantB := stored.Entities["b"]
	wantB.StructuredKey = topicB
	if got := channelroute.BindKeys(stored, b, "b", now, ttl); got.Entities["b"] != wantB || !reflect.DeepEqual(got.Aliases, stored.Aliases) {
		t.Fatalf("binding topic B did not keep its conversation and aliases: %+v", got)
	}
}

func TestDirectChatWithNewChatIDOnlyReusesItsSingleOpaqueThread(t *testing.T) {
	now := time.Unix(1_800_000_000, 0).UTC()
	const ttl = time.Hour
	const chat, thread = "direct-chat", "unstructured-thread"
	chatKey := channelroute.DirectKey(chat)
	otherTopic := channelroute.TopicKey(chat, "other-root")
	old := assistantwire.ChannelTopic{Generation: 2, Binding: assistantwire.ChannelThreadBinding{
		MachineID: "server", SessionID: "old-session", At: now,
	}}
	saved := func(entity assistantwire.ChannelTopic, aliases ...string) *assistantwire.ChannelTopics {
		out := channelroute.CloneTopics(nil)
		out.Entities["old"] = entity
		for _, alias := range aliases {
			out.Aliases[alias] = "old"
		}
		return out
	}
	expired, reset, structured := old, old, old
	expired.Binding.At = now.Add(-ttl - time.Second)
	reset.Binding.SessionID = ""
	structured.StructuredKey = otherTopic
	stable := saved(old, thread)
	stable.Aliases[chatKey] = "current"
	stable.Entities["current"] = assistantwire.ChannelTopic{Generation: 2} // an existing reset still owns the chat key

	for _, tc := range []struct {
		name, thread string
		stored       *assistantwire.ChannelTopics
		want         string
	}{
		{"same single key", thread, saved(old, thread), thread},
		{"new thread", "new-thread", saved(old, thread), chatKey},
		{"no stored key", thread, nil, chatKey},
		{"existing stable route", thread, stable, chatKey},
		{"expired binding", thread, saved(expired, thread), chatKey},
		{"reset binding", thread, saved(reset, thread), chatKey},
		{"only a structured key", otherTopic, saved(old, otherTopic), chatKey},
		{"other topic marker", thread, saved(structured, thread), chatKey},
		{"other topic alias", thread, saved(old, thread, otherTopic), chatKey},
		{"other direct chat alias", thread, saved(old, thread, channelroute.DirectKey("other-chat")), chatKey},
		{"another opaque alias", thread, saved(old, thread, "another-thread"), chatKey},
	} {
		t.Run(tc.name, func(t *testing.T) {
			view := sharedDMView()
			for _, routing := range []channelroute.Routing{
				sharedDMRouting(t, view, channel.PrivatePolicyPerChat(), channel.GroupPolicyShared()),
				channelroute.For(view, channel.ThreadModePerChatAndTopic),
			} {
				missing := sharedDMMsg(channel.ChatKindDirect, "", "", tc.thread)
				if keys := routing.Keys(missing); keys.Primary() != tc.thread || keys.Alias() != "" {
					t.Fatalf("message without chat_id did not use a single thread key: %+v", keys)
				}
				complete := routing.Keys(sharedDMMsg(channel.ChatKindDirect, chat, "", tc.thread))
				if complete.Primary() != chatKey || complete.Alias() != "" {
					t.Fatalf("bare message advertised a legacy alias: %+v", complete)
				}
				before := channelroute.CloneTopics(tc.stored)
				resolved := channelroute.ResolveRouteKeys(tc.stored, complete, now, ttl)
				if resolved.Primary() != tc.want || resolved.Alias() != "" || resolved.Topic() != "" {
					t.Fatalf("resolved route = %+v, want only %q", resolved, tc.want)
				}
				if tc.stored != nil && !reflect.DeepEqual(tc.stored, before) {
					t.Fatal("resolving the route changed the saved state")
				}
				if tc.want == thread && tc.stored.Entities[tc.stored.Aliases[resolved.Primary()]] != old {
					t.Fatal("the same opaque key did not reach the old session")
				}
			}
		})
	}
}
