package channelroute_test

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/channelroute"
	"github.com/nwverse/persona/server/internal/channel"
)

func policyView() channel.View {
	return channel.View{ID: "examplechat", Source: channel.SourcePlugin, Installed: true, Capabilities: channel.Capabilities{Threads: true}}
}

func savedRouting(t *testing.T, private channel.PrivatePolicy, group channel.GroupPolicy, overrides ...channel.GroupOverride) channelroute.Routing {
	t.Helper()
	if err := channelroute.ValidatePolicy(private, group, overrides); err != nil {
		t.Fatalf("validate: %v", err)
	}
	return channelroute.ForSaved(policyView(), channel.ThreadModePerTopic, private, group, overrides)
}

func msg(kind channel.ChatKind, chat, topicID, thread string) channel.Message {
	return channel.Message{ChatKind: kind, ChatID: chat, TopicID: topicID, Thread: thread}
}

// The four legacy-equivalent combinations delegate to the untouched enum implementation and keep every alias and
// fallback exactly as before.
func TestPolicyLegacyEquivalentCombinations(t *testing.T) {
	cases := []struct {
		private channel.PrivatePolicy
		group   channel.GroupPolicy
		mode    channel.ThreadMode
	}{
		{channel.PrivatePolicyTarget(), channel.GroupPolicyDefault(), channel.ThreadModeChannelDefault},
		{channel.PrivatePolicyTarget(), channel.GroupPolicyHybrid(), channel.ThreadModePerGroupAndTopic},
		{channel.PrivatePolicyTarget(), channel.GroupPolicyTopic(), channel.ThreadModePerTopic},
		{channel.PrivatePolicyPerChat(), channel.GroupPolicyHybrid(), channel.ThreadModePerChatAndTopic},
	}
	for _, tc := range cases {
		want := channelroute.For(policyView(), tc.mode)
		got := channelroute.ForSaved(policyView(), channel.ThreadModePerTopic, tc.private, tc.group, nil)
		for _, m := range []channel.Message{
			msg(channel.ChatKindDirect, "dm", "", "dm:1"),
			msg(channel.ChatKindDirect, "dm", "root", "dm:root"),
			msg(channel.ChatKindGroup, "g", "", "g:1"),
			msg(channel.ChatKindGroup, "g", "root", "g:root"),
			msg(channel.ChatKindTopic, "g", "root", "g:root"),
			msg("", "", "", "opaque"),
			msg(channel.ChatKindTopic, "g", "", "g:thread"),
		} {
			w, g := want.Keys(m), got.Keys(m)
			if w.Primary() != g.Primary() || w.Alias() != g.Alias() || w.Topic() != g.Topic() || w.DirectChat() != g.DirectChat() {
				t.Errorf("%s/%s %+v:\n legacy %+v\n policy %+v", tc.private, tc.group, m, w, g)
			}
		}
	}
}

// Message mode binds every group message (topics included) to the group key, attaching the structured topic alias.
func TestPolicyMessageModeSharesGroupAndKeepsTopicAlias(t *testing.T) {
	r := savedRouting(t, channel.PrivatePolicyTarget(), channel.GroupPolicyMessage())
	group := channelroute.GroupKey("oc_g")

	k := r.Keys(msg(channel.ChatKindGroup, "oc_g", "", "oc_g:msg1"))
	if k.Primary() != group {
		t.Fatalf("flat group primary = %q, want %q", k.Primary(), group)
	}

	k = r.Keys(msg(channel.ChatKindGroup, "oc_g", "omt_1", "oc_g:topic1"))
	if k.Primary() != group {
		t.Fatalf("topic-bearing group primary = %q, want %q", k.Primary(), group)
	}
	if topic := channelroute.TopicKey("oc_g", "omt_1"); k.Alias() != topic {
		t.Fatalf("message-mode alias = %q, want structured topic %q", k.Alias(), topic)
	} else if k.Topic() != topic {
		t.Fatalf("Topic() = %q, want %q", k.Topic(), topic)
	}

	k = r.Keys(msg(channel.ChatKindTopic, "oc_g", "omt_2", "oc_g:t2"))
	if k.Primary() != group || k.Alias() != channelroute.TopicKey("oc_g", "omt_2") {
		t.Fatalf("topic-kind message = %+v, want group key with topic alias", k)
	}

	// An incomplete topic pair falls back to the opaque thread rather than inventing a topic key.
	k = r.Keys(msg(channel.ChatKindTopic, "oc_g", "", "opaque-thread"))
	if k.Primary() != group {
		t.Fatalf("incomplete topic under message mode primary = %q, want %q", k.Primary(), group)
	}
}

func TestMessagePolicyPreservesLaterTopicBindings(t *testing.T) {
	r := savedRouting(t, channel.PrivatePolicyTarget(), channel.GroupPolicyMessage())
	now := time.Unix(100, 0)
	second := msg(channel.ChatKindTopic, "group", "second", "opaque-second")
	old := savedRouting(t, channel.PrivatePolicyTarget(), channel.GroupPolicyTopic()).Keys(second)
	topics := channelroute.BindKeys(nil, old, "previous-topic", now, channelroute.ThreadsKeepFor)
	bound := topics.Entities["previous-topic"]
	bound.Binding.SessionID = "previous-conversation"
	topics.Entities["previous-topic"] = bound

	first := r.Keys(msg(channel.ChatKindTopic, "group", "first", "opaque-first"))
	topics = channelroute.BindKeys(topics, first, "group-topic", now, channelroute.ThreadsKeepFor)
	keys := channelroute.ResolveRouteKeys(topics, r.Keys(second), now, channelroute.ThreadsKeepFor)
	if keys.Primary() != first.Primary() || keys.Alias() != old.Primary() || keys.Topic() != old.Primary() {
		t.Fatalf("second topic keys = %+v, want group primary and structured topic alias %q", keys, old.Primary())
	}
	topics = channelroute.BindKeys(topics, keys, "group-topic", now, channelroute.ThreadsKeepFor)
	if topics.Aliases[first.Alias()] != "group-topic" || topics.Aliases[old.Primary()] != "group-topic" {
		t.Fatalf("aliases = %+v, want both topics bound to the group", topics.Aliases)
	}
	if got := topics.Entities["group-topic"].Binding.SessionID; got != "previous-conversation" {
		t.Fatalf("group binding = %q, want the existing conversation", got)
	}
}

func TestDefaultGroupPolicyIgnoresOpaqueTopicThread(t *testing.T) {
	for _, r := range []channelroute.Routing{
		savedRouting(t, channel.PrivatePolicyPerChat(), channel.GroupPolicyDefault()),
		savedRouting(t, channel.PrivatePolicyTarget(), channel.GroupPolicyHybrid(),
			channel.NewGroupOverride("group", channel.GroupPolicyDefault())),
	} {
		for _, topic := range []string{"", "root"} {
			keys := r.Keys(msg(channel.ChatKindTopic, "group", topic, "opaque-topic"))
			if keys.Primary() != "" || keys.Alias() != "" || keys.Topic() != "" {
				t.Errorf("topic %q keys = %+v, want the channel target", topic, keys)
			}
		}
	}
}

// Shared mode binds everything to the group key but never exposes the structured topic identity.
func TestPolicySharedModeHidesTopicIdentity(t *testing.T) {
	r := savedRouting(t, channel.PrivatePolicyTarget(), channel.GroupPolicyShared())
	group := channelroute.GroupKey("oc_g")

	for _, m := range []channel.Message{
		msg(channel.ChatKindGroup, "oc_g", "", "oc_g:msg1"),
		msg(channel.ChatKindGroup, "oc_g", "omt_1", "oc_g:topic1"),
		msg(channel.ChatKindTopic, "oc_g", "omt_2", "oc_g:t2"),
	} {
		k := r.Keys(m)
		if k.Primary() != group {
			t.Errorf("%+v primary = %q, want %q", m, k.Primary(), group)
		}
		if k.Topic() != "" {
			t.Errorf("%+v Topic() = %q, shared mode must not expose a structured topic", m, k.Topic())
		}
	}

	// The opaque producer thread can still alias to the shared group key for legacy binding folds.
	k := r.Keys(msg(channel.ChatKindGroup, "oc_g", "omt_1", "oc_g:topic1"))
	if k.Alias() != "oc_g:topic1" {
		t.Fatalf("shared alias = %q, want the opaque thread key", k.Alias())
	}
}

// Per-chat private policy gives each DM its own key while target policy leaves DMs on the channel target.
func TestPolicyPrivatePolicies(t *testing.T) {
	perChat := savedRouting(t, channel.PrivatePolicyPerChat(), channel.GroupPolicyHybrid())
	dm := channelroute.DirectKey("dm1")
	if k := perChat.Keys(msg(channel.ChatKindDirect, "dm1", "", "dm1:m")); k.Primary() != dm {
		t.Fatalf("per_chat DM primary = %q, want %q", k.Primary(), dm)
	}
	if k := perChat.Keys(msg(channel.ChatKindDirect, "dm1", "root", "dm1:root")); k.Primary() != channelroute.TopicKey("dm1", "root") {
		t.Fatalf("per_chat DM topic primary = %q, want topic key", k.Primary())
	}
	// Missing chat id falls back to the opaque thread.
	if k := perChat.Keys(msg(channel.ChatKindDirect, " ", "", "opaque")); k.Primary() != "opaque" {
		t.Fatalf("per_chat without chat id = %q, want legacy thread", k.Primary())
	}

	target := savedRouting(t, channel.PrivatePolicyTarget(), channel.GroupPolicyHybrid())
	for _, m := range []channel.Message{
		msg(channel.ChatKindDirect, "dm1", "", "dm1:m"),
		msg(channel.ChatKindDirect, "dm1", "root", "dm1:root"),
	} {
		if k := target.Keys(m); k.Primary() != "" {
			t.Fatalf("target policy %+v primary = %q, want channel target", m, k.Primary())
		}
	}
}

// A matching override wins over the channel group policy; other chats keep the default.
func TestPolicyGroupOverrideWins(t *testing.T) {
	override := channel.NewGroupOverride("oc_oncall", channel.GroupPolicyTopic())
	r := savedRouting(t, channel.PrivatePolicyTarget(), channel.GroupPolicyShared(), override)

	// The overridden group splits its topic even though the default is shared.
	k := r.Keys(msg(channel.ChatKindGroup, "oc_oncall", "omt_9", "oc_oncall:t"))
	if k.Primary() != channelroute.TopicKey("oc_oncall", "omt_9") {
		t.Fatalf("override group primary = %q, want topic key", k.Primary())
	}
	k = r.Keys(msg(channel.ChatKindTopic, "oc_oncall", "omt_9", "oc_oncall:t"))
	if k.Primary() != channelroute.TopicKey("oc_oncall", "omt_9") {
		t.Fatalf("override topic-kind primary = %q, want topic key", k.Primary())
	}
	// Flat messages under topic policy follow the target (opaque thread fallback only).
	k = r.Keys(msg(channel.ChatKindGroup, "oc_oncall", "", "oc_oncall:flat"))
	if k.Primary() != "oc_oncall:flat" {
		t.Fatalf("override flat message = %q, want opaque fallback", k.Primary())
	}

	// Another group keeps the shared default.
	k = r.Keys(msg(channel.ChatKindTopic, "oc_other", "omt_1", "oc_other:t"))
	if k.Primary() != channelroute.GroupKey("oc_other") {
		t.Fatalf("default group primary = %q, want group key", k.Primary())
	}
}

// Overrides on direct chats never apply: only group-like kinds consult the map.
func TestPolicyOverrideIgnoresDirectChats(t *testing.T) {
	override := channel.NewGroupOverride("dm1", channel.GroupPolicyTopic())
	r := savedRouting(t, channel.PrivatePolicyPerChat(), channel.GroupPolicyHybrid(), override)
	k := r.Keys(msg(channel.ChatKindDirect, "dm1", "", "dm1:m"))
	if k.Primary() != channelroute.DirectKey("dm1") {
		t.Fatalf("direct message with matching override = %q, want direct key", k.Primary())
	}
}

// Unclassified and future chat kinds mirror the legacy split-mode fallback; the explicit default policy sends them to
// the channel target exactly like channel_default.
func TestPolicyUnknownKindFallsBackToThread(t *testing.T) {
	for _, tc := range []struct {
		group channel.GroupPolicy
		want  string
	}{
		{channel.GroupPolicyDefault(), ""},
		{channel.GroupPolicyHybrid(), "legacy-thread"},
		{channel.GroupPolicyTopic(), "legacy-thread"},
		{channel.GroupPolicyMessage(), "legacy-thread"},
		{channel.GroupPolicyShared(), "legacy-thread"},
	} {
		r := savedRouting(t, channel.PrivatePolicyTarget(), tc.group)
		for _, kind := range []channel.ChatKind{"", "future"} {
			k := r.Keys(msg(kind, "", "", "legacy-thread"))
			if k.Primary() != tc.want {
				t.Errorf("group=%s kind=%q primary = %q, want %q", tc.group, kind, k.Primary(), tc.want)
			}
		}
		// A complete structured pair still routes even when the chat kind is unrecognized, as in the legacy modes.
		if tc.group == channel.GroupPolicyHybrid() || tc.group == channel.GroupPolicyTopic() {
			k := r.Keys(msg("future", "g", "omt_1", "thread"))
			if k.Primary() != channelroute.TopicKey("g", "omt_1") {
				t.Errorf("group=%s future kind with topic pair = %q", tc.group, k.Primary())
			}
		}
	}
}

// Missing identifiers fall back to the opaque thread (or the target when no thread exists).
func TestPolicyIncompleteIdentifiers(t *testing.T) {
	hybrid := savedRouting(t, channel.PrivatePolicyTarget(), channel.GroupPolicyHybrid())
	if k := hybrid.Keys(msg(channel.ChatKindGroup, "", "omt_1", "thread")); k.Primary() != "thread" {
		t.Fatalf("hybrid group without chat = %q, want thread", k.Primary())
	}
	// A flat group message without topic id uses the group key even when the producer has an opaque thread.
	if k := hybrid.Keys(msg(channel.ChatKindGroup, "g", "", "g:m1")); k.Primary() != channelroute.GroupKey("g") {
		t.Fatalf("hybrid flat group = %q, want group key", k.Primary())
	}
	// A complete topic pair on a group message takes the topic key (same precedence as the legacy enum).
	if k := hybrid.Keys(msg(channel.ChatKindGroup, "g", "omt_1", "g:t1")); k.Primary() != channelroute.TopicKey("g", "omt_1") {
		t.Fatalf("hybrid group with topic pair = %q, want topic key", k.Primary())
	}
	topic := savedRouting(t, channel.PrivatePolicyTarget(), channel.GroupPolicyTopic())
	if k := topic.Keys(msg(channel.ChatKindTopic, "g", "", "")); k.Primary() != "" {
		t.Fatalf("topic policy without ids = %q, want channel target", k.Primary())
	}
	shared := savedRouting(t, channel.PrivatePolicyTarget(), channel.GroupPolicyShared())
	if k := shared.Keys(msg(channel.ChatKindGroup, "", "", "thread")); k.Primary() != "thread" {
		t.Fatalf("shared group without chat = %q, want thread", k.Primary())
	}
}

func TestPartialRoutingUpdatePreservesEffectivePolicies(t *testing.T) {
	group := channel.GroupPolicyTopic()
	mode, private, group, overrides, err := channelroute.ApplyRoutingUpdate(policyView(), nil, nil, &group, nil,
		channel.ThreadModePerChatAndTopic, channel.PrivatePolicy{}, channel.GroupPolicy{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if private != channel.PrivatePolicyPerChat() || group != channel.GroupPolicyTopic() || mode != channel.ThreadModePerChatAndTopic {
		t.Fatalf("group-only update = %q/%q (%q), want per_chat/topic (per_chat_and_topic)", private, group, mode)
	}
	routing := channelroute.ForSaved(policyView(), mode, private, group, overrides)
	if got := routing.Keys(msg(channel.ChatKindDirect, "dm", "", "opaque-direct")).Primary(); got != channelroute.DirectKey("dm") {
		t.Fatalf("direct route after group-only update = %q, want direct chat key", got)
	}
}

func TestOverrideOnlyUpdatePreservesLegacyPolicies(t *testing.T) {
	empty := []channel.GroupOverride{}
	mode, private, group, overrides, err := channelroute.ApplyRoutingUpdate(policyView(), nil, nil, nil, &empty,
		channel.ThreadModePerGroupAndTopic, channel.PrivatePolicy{}, channel.GroupPolicy{}, nil)
	if err != nil || mode != channel.ThreadModePerGroupAndTopic || !private.IsZero() || !group.IsZero() || len(overrides) != 0 {
		t.Fatalf("clearing absent overrides changed saved routing: %q/%q (%q) %v: %v", private, group, mode, overrides, err)
	}

	override := []channel.GroupOverride{channel.NewGroupOverride("group", channel.GroupPolicyDefault())}
	mode, private, group, overrides, err = channelroute.ApplyRoutingUpdate(policyView(), nil, nil, nil, &override,
		channel.ThreadModePerGroupAndTopic, channel.PrivatePolicy{}, channel.GroupPolicy{}, nil)
	if err != nil || mode != channel.ThreadModePerGroupAndTopic || private != channel.PrivatePolicyTarget() ||
		group != channel.GroupPolicyHybrid() || len(overrides) != 1 {
		t.Fatalf("setting an override changed effective defaults: %q/%q (%q) %v: %v", private, group, mode, overrides, err)
	}
}

func TestDisplayRoutingCompletesPartialPolicy(t *testing.T) {
	for _, tc := range []struct {
		name        string
		mode        channel.ThreadMode
		private     channel.PrivatePolicy
		group       channel.GroupPolicy
		overrides   []channel.GroupOverride
		wantPrivate channel.PrivatePolicy
		wantGroup   channel.GroupPolicy
	}{
		{"group only", channel.ThreadModePerGroupAndTopic, channel.PrivatePolicy{}, channel.GroupPolicyMessage(), nil,
			channel.PrivatePolicyTarget(), channel.GroupPolicyMessage()},
		{"private only", channel.ThreadModePerChatAndTopic, channel.PrivatePolicyPerChat(), channel.GroupPolicy{}, nil,
			channel.PrivatePolicyPerChat(), channel.GroupPolicyHybrid()},
		{"private and overrides", channel.ThreadModePerChatAndTopic, channel.PrivatePolicyPerChat(), channel.GroupPolicy{},
			[]channel.GroupOverride{channel.NewGroupOverride("group", channel.GroupPolicyTopic())},
			channel.PrivatePolicyPerChat(), channel.GroupPolicyDefault()},
		{"overrides only", channel.ThreadModeChannelDefault, channel.PrivatePolicy{}, channel.GroupPolicy{},
			[]channel.GroupOverride{channel.NewGroupOverride("group", channel.GroupPolicyTopic())},
			channel.PrivatePolicyTarget(), channel.GroupPolicyDefault()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			private, group, _ := channelroute.DisplayRouting(tc.mode, tc.private, tc.group, tc.overrides)
			if private != tc.wantPrivate || group != tc.wantGroup {
				t.Fatalf("display = %q/%q, want %q/%q", private, group, tc.wantPrivate, tc.wantGroup)
			}
		})
	}
}

// When no orthogonal field is present, ForSaved is exactly the legacy routing.
func TestForSavedWithoutPolicyIsLegacy(t *testing.T) {
	for _, mode := range []channel.ThreadMode{
		channel.ThreadModeChannelDefault, channel.ThreadModePerGroupAndTopic,
		channel.ThreadModePerTopic, channel.ThreadModePerChatAndTopic, "",
	} {
		want := channelroute.For(policyView(), mode)
		got := channelroute.ForSaved(policyView(), mode, channel.PrivatePolicy{}, channel.GroupPolicy{}, nil)
		m := msg(channel.ChatKindGroup, "g", "t", "thread")
		if want.Keys(m).Primary() != got.Keys(m).Primary() {
			t.Fatalf("mode %q diverged: %+v vs %+v", mode, want.Keys(m), got.Keys(m))
		}
	}
}

func TestParseOverridesValidation(t *testing.T) {
	valid, err := channelroute.ParseOverrides([]channel.GroupOverride{
		channel.NewGroupOverride(" g1 ", channel.GroupPolicyHybrid()),
		channel.NewGroupOverride("g1", channel.GroupPolicyTopic()), // duplicate collapses to last
		channel.NewGroupOverride("g2", channel.GroupPolicyShared()),
	})
	if err != nil {
		t.Fatalf("valid overrides: %v", err)
	}
	if len(valid) != 2 || valid[0].ChatID() != "g1" || valid[0].GroupPolicy() != channel.GroupPolicyTopic() {
		t.Fatalf("canonicalized = %+v", valid)
	}
	if _, err := channelroute.ParseOverrides([]channel.GroupOverride{channel.NewGroupOverride("", channel.GroupPolicyHybrid())}); err == nil {
		t.Fatal("empty chat id must fail")
	}
	if _, err := channelroute.ParseOverrides([]channel.GroupOverride{channel.NewGroupOverride("g", channel.GroupPolicyDefault())}); err != nil {
		t.Fatalf("default group policy must be allowed as a per-group override: %v", err)
	}
	var invalid struct {
		Private channel.PrivatePolicy
		Group   channel.GroupPolicy
	}
	if err := json.Unmarshal([]byte(`{"Private":"weird","Group":"nonsense"}`), &invalid); err != nil {
		t.Fatal(err)
	}
	if _, err := channelroute.ParseOverrides([]channel.GroupOverride{channel.NewGroupOverride("g", invalid.Group)}); err == nil {
		t.Fatal("unknown policy must fail")
	}
	if err := channelroute.ValidatePolicy(invalid.Private, channel.GroupPolicyHybrid(), nil); err == nil {
		t.Fatal("unknown private policy must fail")
	}
	if err := channelroute.ValidatePolicy(channel.PrivatePolicyTarget(), invalid.Group, nil); err == nil {
		t.Fatal("unknown group policy must fail")
	}
}

func TestGroupOverrideJSONRoundTrip(t *testing.T) {
	o := channel.NewGroupOverride("oc_1", channel.GroupPolicyMessage())
	raw, err := json.Marshal(o)
	if err != nil {
		t.Fatal(err)
	}
	var back channel.GroupOverride
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.ChatID() != "oc_1" || back.GroupPolicy() != channel.GroupPolicyMessage() {
		t.Fatalf("round trip = %+v", back)
	}
}

func TestProjectModeLosslessForLegacyCombinations(t *testing.T) {
	cases := map[struct {
		private channel.PrivatePolicy
		group   channel.GroupPolicy
	}]channel.ThreadMode{
		{channel.PrivatePolicyTarget(), channel.GroupPolicyDefault()}: channel.ThreadModeChannelDefault,
		{channel.PrivatePolicyTarget(), channel.GroupPolicyHybrid()}:  channel.ThreadModePerGroupAndTopic,
		{channel.PrivatePolicyTarget(), channel.GroupPolicyTopic()}:   channel.ThreadModePerTopic,
		{channel.PrivatePolicyPerChat(), channel.GroupPolicyHybrid()}: channel.ThreadModePerChatAndTopic,
	}
	for pair, want := range cases {
		if got := channelroute.ProjectMode(pair.private, pair.group); got != want {
			t.Errorf("%v -> %q, want %q", pair, got, want)
		}
	}
	// New modes project to the closest legacy group-sharing enum.
	for _, group := range []channel.GroupPolicy{channel.GroupPolicyMessage(), channel.GroupPolicyShared()} {
		if got := channelroute.ProjectMode(channel.PrivatePolicyTarget(), group); got != channel.ThreadModePerGroupAndTopic {
			t.Errorf("%s -> %q", group, got)
		}
	}
}

func TestPolicyOverrideHint(t *testing.T) {
	for _, tc := range []struct {
		private channel.PrivatePolicy
		group   channel.GroupPolicy
		want    string
	}{
		{channel.PrivatePolicyTarget(), channel.GroupPolicyDefault(), ""},
		{channel.PrivatePolicyTarget(), channel.GroupPolicyHybrid(), channel.TargetOverrideGroupsAndTopics},
		{channel.PrivatePolicyTarget(), channel.GroupPolicyTopic(), channel.TargetOverrideTopics},
		{channel.PrivatePolicyTarget(), channel.GroupPolicyMessage(), channel.TargetOverrideGroupsAndTopics},
		{channel.PrivatePolicyTarget(), channel.GroupPolicyShared(), channel.TargetOverrideGroupsAndTopics},
		{channel.PrivatePolicyPerChat(), channel.GroupPolicyDefault(), channel.TargetOverrideChatsAndTopics},
		{channel.PrivatePolicyPerChat(), channel.GroupPolicyTopic(), channel.TargetOverrideTopics},
	} {
		if got := channelroute.PolicyOverrideHint(tc.private, tc.group); got != tc.want {
			t.Errorf("%s/%s hint = %q, want %q", tc.private, tc.group, got, tc.want)
		}
	}
}

func TestPolicyTargetOverridePrecedence(t *testing.T) {
	v := policyView()
	v.Target = &channel.Target{Kind: channel.TargetMain}
	transport := map[string]*channel.TargetOverride{v.ID: {Mode: channel.TargetOverrideThreads}}

	// Explicit policy hint wins over the transport hint.
	got := channelroute.TargetOverrideFor(v, channel.ThreadModePerTopic, channel.PrivatePolicyTarget(), channel.GroupPolicyShared(), nil, transport)
	if got == nil || got.Mode != channel.TargetOverrideGroupsAndTopics {
		t.Fatalf("policy override = %+v, want groups_and_topics", got)
	}
	// Explicit default+target policy has no precedence and, like legacy channel_default, clears the transport hint.
	got = channelroute.TargetOverrideFor(v, channel.ThreadModeChannelDefault, channel.PrivatePolicyTarget(), channel.GroupPolicyDefault(), nil, transport)
	if got != nil {
		t.Fatalf("default policy override = %+v, want nil (clears transport hint)", got)
	}
	// Without an explicit policy the legacy projection is used, before transport.
	got = channelroute.TargetOverrideFor(v, channel.ThreadModePerGroupAndTopic, channel.PrivatePolicy{}, channel.GroupPolicy{}, nil, transport)
	if got == nil || got.Mode != channel.TargetOverrideGroupsAndTopics {
		t.Fatalf("legacy projection = %+v", got)
	}
	// Read-only and market views never show the hint.
	ro := v
	ro.ReadOnly = true
	if channelroute.TargetOverrideFor(ro, channel.ThreadModePerTopic, channel.PrivatePolicyTarget(), channel.GroupPolicyHybrid(), nil, transport) != nil {
		t.Fatal("read-only view must not advertise target override")
	}
}
