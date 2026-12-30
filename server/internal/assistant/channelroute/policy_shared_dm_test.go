package channelroute_test

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/channel"
	"pgregory.net/rapid"
)

func sharedDMView() channel.View {
	return channel.View{ID: "examplechat", Source: channel.SourcePlugin, Installed: true, Capabilities: channel.Capabilities{Threads: true}}
}

func sharedDMRouting(t *testing.T, view channel.View, private channel.PrivatePolicy, group channel.GroupPolicy, overrides ...channel.GroupOverride) channelroute.Routing {
	t.Helper()
	if err := channelroute.ValidatePolicy(private, group, overrides); err != nil {
		t.Fatalf("validate policy: %v", err)
	}
	return channelroute.ForSaved(view, channel.ThreadModePerTopic, private, group, overrides)
}

func sharedDMMsg(kind channel.ChatKind, chatID, topicID, thread string) channel.Message {
	return channel.Message{ChatKind: kind, ChatID: chatID, TopicID: topicID, Thread: thread}
}

// Under the target private policy, direct chats follow the channel destination even when the group policy is shared.
func TestSharedGroupPolicyTargetDirectKeysStayUnrouted(t *testing.T) {
	view := sharedDMView()
	shared := sharedDMRouting(t, view, channel.PrivatePolicyTarget(), channel.GroupPolicyShared())
	legacy := channelroute.For(view, channel.ThreadModePerGroupAndTopic)
	for _, m := range []channel.Message{
		sharedDMMsg(channel.ChatKindDirect, "dm", "", "dm:1"),
		sharedDMMsg(channel.ChatKindDirect, "dm", "root", "dm:root"),
		sharedDMMsg(channel.ChatKindDirect, "dm", "root", ""),
		sharedDMMsg(channel.ChatKindDirect, "", "", "opaque"),
	} {
		got := shared.Keys(m)
		if got.Primary() != "" || got.Alias() != "" || got.Topic() != "" || got.DirectChat() != "" {
			t.Errorf("target+shared %+v keys = primary %q alias %q topic %q directChat %q, want zero keys",
				m, got.Primary(), got.Alias(), got.Topic(), got.DirectChat())
		}
		if want := legacy.Keys(m); got != want {
			t.Errorf("target+shared %+v keys = %+v, want legacy target keys %+v", m, got, want)
		}
	}
}

// An explicit default group policy is a normal policy, not the empty legacy mode: with threads enabled and no
// overrides, explicit default leaves target direct chats unrouted and routes per_chat direct chats by their private
// keys, while the empty legacy mode falls back to the opaque thread.
func TestExplicitDefaultGroupPolicyDiffersFromEmptyLegacyMode(t *testing.T) {
	view := sharedDMView()
	if !view.Capabilities.Threads {
		t.Fatal("test view must enable threads")
	}
	m := sharedDMMsg(channel.ChatKindDirect, "dm", "", "dm:1")

	legacy := channelroute.For(view, "").Keys(m)
	if legacy.Primary() != "dm:1" || legacy.DirectChat() != "dm" {
		t.Fatalf("empty legacy mode keys = primary %q directChat %q, want opaque thread dm:1 and direct chat dm",
			legacy.Primary(), legacy.DirectChat())
	}
	if got := channelroute.ForSaved(view, "", channel.PrivatePolicy{}, channel.GroupPolicy{}, nil).Keys(m); got != legacy {
		t.Fatalf("ForSaved without policy keys = %+v, want empty legacy mode keys %+v", got, legacy)
	}

	targetDefault := sharedDMRouting(t, view, channel.PrivatePolicyTarget(), channel.GroupPolicyDefault())
	if got := targetDefault.Keys(m); got != (channelroute.Keys{}) {
		t.Fatalf("target+explicit default keys = %+v, want zero keys instead of empty legacy thread mode", got)
	}
	if got := sharedDMRouting(t, view, channel.PrivatePolicyTarget(), channel.GroupPolicyShared()).Keys(m); targetDefault.Keys(m) != got {
		t.Fatalf("target+explicit default keys = %+v, want shared keys %+v", targetDefault.Keys(m), got)
	}

	perChatDefault := sharedDMRouting(t, view, channel.PrivatePolicyPerChat(), channel.GroupPolicyDefault())
	if got := perChatDefault.Keys(m); got.Primary() != channelroute.DirectKey("dm") || got.Alias() != "" || got.Topic() != "" || got.DirectChat() != "" {
		t.Fatalf("per_chat+explicit default keys = %+v, want direct key without legacy thread fallback", got)
	}
	if got := sharedDMRouting(t, view, channel.PrivatePolicyPerChat(), channel.GroupPolicyShared()).Keys(m); perChatDefault.Keys(m) != got {
		t.Fatalf("per_chat+explicit default keys = %+v, want shared keys %+v", perChatDefault.Keys(m), got)
	}
}

// Under the per_chat private policy, direct chats keep the exact legacy per_chat_and_topic keys even when the group
// policy is shared, including complete and incomplete topic pairs.
func TestSharedGroupPolicyPerChatDirectKeysMatchLegacy(t *testing.T) {
	view := sharedDMView()
	shared := sharedDMRouting(t, view, channel.PrivatePolicyPerChat(), channel.GroupPolicyShared())
	legacy := channelroute.For(view, channel.ThreadModePerChatAndTopic)
	topicKey := channelroute.TopicKey("dm", "root")
	cases := []struct {
		name        string
		m           channel.Message
		wantPrimary string
		wantAlias   string
		wantTopic   string
	}{
		{"bare direct message", sharedDMMsg(channel.ChatKindDirect, "dm", "", "dm:1"), channelroute.DirectKey("dm"), "", ""},
		{"topic inside direct chat", sharedDMMsg(channel.ChatKindDirect, "dm", "root", "dm:root"), topicKey, "dm:root", topicKey},
		{"topic thread equals structured key", sharedDMMsg(channel.ChatKindDirect, "dm", "root", topicKey), topicKey, "", topicKey},
		{"topic without opaque thread", sharedDMMsg(channel.ChatKindDirect, "dm", "root", ""), topicKey, "", topicKey},
		{"padded topic fields", sharedDMMsg(channel.ChatKindDirect, " dm ", " root ", " dm:root "), topicKey, "dm:root", topicKey},
		{"topic without chat id", sharedDMMsg(channel.ChatKindDirect, "", "root", "opaque"), "opaque", "", ""},
		{"chat id without topic", sharedDMMsg(channel.ChatKindDirect, "dm", "", "dm:1"), channelroute.DirectKey("dm"), "", ""},
		{"missing chat and topic ids", sharedDMMsg(channel.ChatKindDirect, "", "", "opaque"), "opaque", "", ""},
		{"empty message", sharedDMMsg(channel.ChatKindDirect, "", "", ""), "", "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := shared.Keys(tc.m)
			if got.Primary() != tc.wantPrimary || got.Alias() != tc.wantAlias || got.Topic() != tc.wantTopic || got.DirectChat() != "" {
				t.Fatalf("per_chat+shared keys = primary %q alias %q topic %q directChat %q, want primary %q alias %q topic %q",
					got.Primary(), got.Alias(), got.Topic(), got.DirectChat(), tc.wantPrimary, tc.wantAlias, tc.wantTopic)
			}
			if want := legacy.Keys(tc.m); got != want {
				t.Fatalf("per_chat+shared keys = %+v, want legacy per_chat_and_topic keys %+v", got, want)
			}
		})
	}
}

// A reused opaque thread that is already bound to a different structured topic must not capture a new direct topic.
func TestSharedGroupPolicyOldAliasConflictProtection(t *testing.T) {
	view := sharedDMView()
	routing := sharedDMRouting(t, view, channel.PrivatePolicyPerChat(), channel.GroupPolicyShared())
	now := time.Date(2026, 12, 28, 12, 0, 0, 0, time.UTC)
	const ttl = 2 * time.Hour
	topicA := channelroute.TopicKey("dm1", "rootA")
	topicB := channelroute.TopicKey("dm1", "rootB")
	topics := &assistantwire.ChannelTopics{
		Entities: map[assistantwire.ChannelTopicID]assistantwire.ChannelTopic{
			"idA": {Generation: 1, StructuredKey: topicA},
		},
		Aliases: map[string]assistantwire.ChannelTopicID{"reused-thread": "idA"},
	}

	raw := routing.Keys(sharedDMMsg(channel.ChatKindDirect, "dm1", "rootB", "reused-thread"))
	if raw.Primary() != topicB || raw.Alias() != "reused-thread" || raw.Topic() != topicB {
		t.Fatalf("new topic keys = primary %q alias %q topic %q, want %q with reused-thread alias and topic",
			raw.Primary(), raw.Alias(), raw.Topic(), topicB)
	}
	matched := channelroute.MatchingKeys(topics, raw)
	if matched.Primary() != topicB || matched.Alias() != "" || matched.Topic() != topicB {
		t.Fatalf("conflicting alias keys = primary %q alias %q topic %q, want alias cleared and primary/topic kept",
			matched.Primary(), matched.Alias(), matched.Topic())
	}
	bound := channelroute.BindKeys(topics, matched, "idB", now, ttl)
	if got := bound.Entities["idB"].StructuredKey; got != topicB {
		t.Fatalf("new binding structured key = %q, want %q", got, topicB)
	}
	if got := bound.Aliases[topicB]; got != "idB" {
		t.Fatalf("new topic alias = %q, want idB", got)
	}
	if got := bound.Aliases["reused-thread"]; got != "idA" {
		t.Fatalf("reused thread alias = %q, want old idA binding preserved", got)
	}
	if len(bound.Entities) != 2 {
		t.Fatalf("bound entities = %+v, want both old and new topics kept separate", bound.Entities)
	}

	same := routing.Keys(sharedDMMsg(channel.ChatKindDirect, "dm1", "rootA", "reused-thread"))
	if same.Primary() != topicA || same.Alias() != "reused-thread" || same.Topic() != topicA {
		t.Fatalf("matching topic keys = primary %q alias %q topic %q, want %q with reused-thread alias",
			same.Primary(), same.Alias(), same.Topic(), topicA)
	}
	if kept := channelroute.MatchingKeys(topics, same); kept.Primary() != topicA || kept.Alias() != "reused-thread" || kept.Topic() != topicA {
		t.Fatalf("matching alias keys = primary %q alias %q topic %q, want unchanged", kept.Primary(), kept.Alias(), kept.Topic())
	}

	topicC := channelroute.TopicKey("dm2", "rootC")
	keysC := routing.Keys(sharedDMMsg(channel.ChatKindDirect, "dm2", "rootC", ""))
	if keysC.Primary() != topicC || keysC.Alias() != "" || keysC.Topic() != topicC {
		t.Fatalf("threadless topic keys = primary %q alias %q topic %q, want %q",
			keysC.Primary(), keysC.Alias(), keysC.Topic(), topicC)
	}
	boundC := channelroute.BindKeys(nil, keysC, "idC", now, ttl)
	if got := boundC.Entities["idC"].StructuredKey; got != topicC {
		t.Fatalf("threadless binding structured key = %q, want %q", got, topicC)
	}
}

// Shared group behavior is unchanged for real group-like messages under both private policies.
func TestSharedGroupPolicyLeavesRealSharedGroupsUnchanged(t *testing.T) {
	view := sharedDMView()
	cases := []struct {
		name        string
		m           channel.Message
		wantPrimary string
		wantAlias   string
	}{
		{"flat group message", sharedDMMsg(channel.ChatKindGroup, "oc_g", "", "oc_g:msg1"), channelroute.GroupKey("oc_g"), "oc_g:msg1"},
		{"group message with topic pair", sharedDMMsg(channel.ChatKindGroup, "oc_g", "omt_1", "oc_g:topic1"), channelroute.GroupKey("oc_g"), "oc_g:topic1"},
		{"topic kind message", sharedDMMsg(channel.ChatKindTopic, "oc_g", "omt_2", "oc_g:t2"), channelroute.GroupKey("oc_g"), "oc_g:t2"},
		{"topic kind without topic id", sharedDMMsg(channel.ChatKindTopic, "oc_g", "", "oc_g:thread"), channelroute.GroupKey("oc_g"), "oc_g:thread"},
		{"group without chat id", sharedDMMsg(channel.ChatKindGroup, "", "", "opaque"), "opaque", ""},
		{"flat group thread equals group key", sharedDMMsg(channel.ChatKindGroup, "oc_g", "", channelroute.GroupKey("oc_g")), channelroute.GroupKey("oc_g"), ""},
	}
	for _, private := range []channel.PrivatePolicy{channel.PrivatePolicyTarget(), channel.PrivatePolicyPerChat()} {
		routing := sharedDMRouting(t, view, private, channel.GroupPolicyShared())
		for _, tc := range cases {
			got := routing.Keys(tc.m)
			if got.Primary() != tc.wantPrimary || got.Alias() != tc.wantAlias || got.Topic() != "" || got.DirectChat() != "" {
				t.Errorf("%s+shared %s keys = primary %q alias %q topic %q directChat %q, want primary %q alias %q and no topic",
					private, tc.name, got.Primary(), got.Alias(), got.Topic(), got.DirectChat(), tc.wantPrimary, tc.wantAlias)
			}
		}
	}
}

// The dedicated guest window branch keeps its legacy behavior under target and per_chat private policies.
func TestSharedGroupPolicyLeavesGuestBranchUnchanged(t *testing.T) {
	guest := channelroute.GuestThreadMessage("dm_guest", "om_root")
	withThreads := sharedDMView()
	noThreads := withThreads
	noThreads.Capabilities.Threads = false

	targetThreads := sharedDMRouting(t, withThreads, channel.PrivatePolicyTarget(), channel.GroupPolicyShared())
	got := targetThreads.Keys(guest)
	if got.Primary() != channelroute.DirectKey("dm_guest") || got.Alias() != "dm_guest:om_root" || got.Topic() != "" || got.DirectChat() != "" {
		t.Fatalf("target+shared guest keys = primary %q alias %q topic %q directChat %q, want direct key with legacy alias",
			got.Primary(), got.Alias(), got.Topic(), got.DirectChat())
	}
	if want := channelroute.For(withThreads, "").Keys(guest); got != want {
		t.Fatalf("target+shared guest keys = %+v, want legacy empty-mode keys %+v", got, want)
	}

	targetNoThreads := sharedDMRouting(t, noThreads, channel.PrivatePolicyTarget(), channel.GroupPolicyShared())
	if got := targetNoThreads.Keys(guest); got != (channelroute.Keys{}) {
		t.Fatalf("target+shared guest keys without threads = %+v, want zero keys", got)
	}

	perChat := sharedDMRouting(t, withThreads, channel.PrivatePolicyPerChat(), channel.GroupPolicyShared())
	gotPerChat := perChat.Keys(guest)
	wantTopic := channelroute.TopicKey("dm_guest", "om_root")
	if gotPerChat.Primary() != wantTopic || gotPerChat.Alias() != "dm_guest:om_root" || gotPerChat.Topic() != wantTopic || gotPerChat.DirectChat() != "" {
		t.Fatalf("per_chat+shared guest keys = primary %q alias %q topic %q directChat %q, want structured topic %q with legacy alias",
			gotPerChat.Primary(), gotPerChat.Alias(), gotPerChat.Topic(), gotPerChat.DirectChat(), wantTopic)
	}
	if want := channelroute.For(withThreads, channel.ThreadModePerChatAndTopic).Keys(guest); gotPerChat != want {
		t.Fatalf("per_chat+shared guest keys = %+v, want legacy per_chat_and_topic keys %+v", gotPerChat, want)
	}
}

// Changing the group policy never changes a non-guest direct chat's keys, for both private policies.
func TestRapidSharedGroupPolicyDoesNotChangeDirectKeys(t *testing.T) {
	privatePolicies := []channel.PrivatePolicy{channel.PrivatePolicyTarget(), channel.PrivatePolicyPerChat()}
	groupPolicies := []channel.GroupPolicy{
		channel.GroupPolicyShared(),
		channel.GroupPolicyHybrid(),
		channel.GroupPolicyTopic(),
		channel.GroupPolicyMessage(),
		channel.GroupPolicyDefault(),
	}
	chatPool := []string{"", "dm1", "dm2", "a:b", " oc ", "v2:direct:dm1"}
	topicPool := []string{"", "root", "t:2", " om_root ", "v2:topic:2:dm1:root"}
	threadPool := []string{
		"", "opaque", "dm1:root", "dm1:1",
		channelroute.DirectKey("dm1"), channelroute.TopicKey("dm1", "root"), channelroute.GroupKey("dm1"),
	}
	var sharedChecks, defaultChecks, legacyOracleChecks, targetChecks, perChatChecks int

	rapid.Check(t, func(rt *rapid.T) {
		threads := rapid.Bool().Draw(rt, "threads")
		view := channel.View{ID: "examplechat", Source: channel.SourcePlugin, Installed: true, Capabilities: channel.Capabilities{Threads: threads}}
		chatID := rapid.SampledFrom(chatPool).Draw(rt, "chat")
		topicID := rapid.SampledFrom(topicPool).Draw(rt, "topic")
		thread := rapid.SampledFrom(threadPool).Draw(rt, "thread")
		if rapid.Bool().Draw(rt, "randomStrings") {
			chatID = rapid.StringMatching(`[a-zA-Z0-9:_\- ]{0,16}`).Draw(rt, "randomChat")
			topicID = rapid.StringMatching(`[a-zA-Z0-9:_\- ]{0,16}`).Draw(rt, "randomTopic")
			thread = rapid.StringMatching(`[a-zA-Z0-9:_\- ]{0,24}`).Draw(rt, "randomThread")
		}
		m := sharedDMMsg(channel.ChatKindDirect, chatID, topicID, thread)
		var overrides []channel.GroupOverride
		if rapid.Bool().Draw(rt, "withOverride") {
			ovChat := rapid.SampledFrom([]string{"dm1", "dm2", "g1"}).Draw(rt, "overrideChat")
			ovPolicy := rapid.SampledFrom(groupPolicies[1:]).Draw(rt, "overridePolicy")
			overrides = []channel.GroupOverride{channel.NewGroupOverride(ovChat, ovPolicy)}
		}

		for _, private := range privatePolicies {
			base := sharedDMRouting(t, view, private, channel.GroupPolicyShared(), overrides...).Keys(m)
			if base.Primary() == "" && (base.Alias() != "" || base.Topic() != "") {
				rt.Fatalf("shared policy leaked alias/topic on unrouted direct message %+v under %s: %+v", m, private, base)
			}
			for _, group := range groupPolicies {
				if group == channel.GroupPolicyShared() {
					continue
				}
				if group == channel.GroupPolicyDefault() {
					defaultChecks++
				}
				sharedChecks++
				other := sharedDMRouting(t, view, private, group, overrides...).Keys(m)
				if base != other {
					rt.Fatalf("group policy %s changed direct message %+v under %s: shared=%+v other=%+v", group, m, private, base, other)
				}
			}

			legacyMode := channel.ThreadModePerGroupAndTopic
			if private == channel.PrivatePolicyPerChat() {
				legacyMode = channel.ThreadModePerChatAndTopic
			}
			if want := channelroute.For(view, legacyMode).Keys(m); base != want {
				rt.Fatalf("shared policy direct keys = %+v, want legacy keys %+v for %+v under %s", base, want, m, private)
			}
			legacyOracleChecks++
			if private == channel.PrivatePolicyTarget() {
				targetChecks++
			} else {
				perChatChecks++
			}
		}
	})

	if sharedChecks == 0 || defaultChecks == 0 || legacyOracleChecks == 0 || targetChecks == 0 || perChatChecks == 0 {
		t.Fatalf("property test coverage was vacuous: shared=%d default=%d legacy=%d target=%d per_chat=%d",
			sharedChecks, defaultChecks, legacyOracleChecks, targetChecks, perChatChecks)
	}
}
