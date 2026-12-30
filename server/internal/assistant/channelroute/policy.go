package channelroute

import (
	"fmt"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/channel"
)

// maxGroupOverrides bounds the per-group override list (one entry per distinct chat id).
const maxGroupOverrides = 100

// ParseOverrides validates and canonicalizes override entries. Duplicate chat ids collapse to the last entry,
// preserving first-seen order.
func ParseOverrides(raw []channel.GroupOverride) ([]channel.GroupOverride, error) {
	if len(raw) > maxGroupOverrides {
		return nil, fmt.Errorf("group_overrides: at most %d entries", maxGroupOverrides)
	}
	byChat := map[string]channel.GroupOverride{}
	order := make([]string, 0, len(raw))
	for _, entry := range raw {
		chatID := strings.TrimSpace(entry.ChatID())
		if chatID == "" {
			return nil, fmt.Errorf("group_overrides: each entry needs a non-empty chat_id")
		}
		if len(chatID) > 256 {
			return nil, fmt.Errorf("group_overrides: chat_id must be at most 256 characters")
		}
		policy := entry.GroupPolicy()
		if policy.IsZero() || !policy.Valid() {
			return nil, fmt.Errorf("group_overrides: group_policy must be one of default, hybrid, topic, message or shared")
		}
		if _, exists := byChat[chatID]; !exists {
			order = append(order, chatID)
		}
		byChat[chatID] = channel.NewGroupOverride(chatID, policy)
	}
	out := make([]channel.GroupOverride, 0, len(order))
	for _, chatID := range order {
		out = append(out, byChat[chatID])
	}
	return out, nil
}

// ValidatePolicy checks the saved policy fields. A zero policy leaves that side unset.
func ValidatePolicy(private channel.PrivatePolicy, group channel.GroupPolicy, overrides []channel.GroupOverride) error {
	if !private.Valid() {
		return fmt.Errorf("private_policy must be target or per_chat")
	}
	if !group.Valid() {
		return fmt.Errorf("group_policy must be default, hybrid, topic, message or shared")
	}
	seen := map[string]bool{}
	for _, o := range overrides {
		if p := o.GroupPolicy(); p.IsZero() || !p.Valid() {
			return fmt.Errorf("group_overrides: group_policy must be one of default, hybrid, topic, message or shared")
		}
		chatID := o.ChatID()
		if chatID == "" || seen[chatID] {
			return fmt.Errorf("group_overrides: chat_id entries must be non-empty and unique")
		}
		seen[chatID] = true
	}
	return nil
}

// PolicyActive reports whether any orthogonal settings are present. Otherwise the legacy mode drives routing.
func PolicyActive(private channel.PrivatePolicy, group channel.GroupPolicy, overrides []channel.GroupOverride) bool {
	return !private.IsZero() || !group.IsZero() || len(overrides) > 0
}

// ProjectMode maps an explicit orthogonal policy onto the legacy thread_mode advertised to older managers and clients.
// The mapping is lossless for the four legacy combinations; the new message/shared modes project to the closest group
// sharing mode.
func ProjectMode(private channel.PrivatePolicy, group channel.GroupPolicy) channel.ThreadMode {
	if private == channel.PrivatePolicyPerChat() {
		// per_chat is the only policy that routes direct chats; the legacy enum carrying it also splits direct topics.
		return channel.ThreadModePerChatAndTopic
	}
	switch group {
	case channel.GroupPolicyHybrid():
		return channel.ThreadModePerGroupAndTopic
	case channel.GroupPolicyTopic():
		return channel.ThreadModePerTopic
	case channel.GroupPolicyMessage(), channel.GroupPolicyShared():
		// Group sharing without topic splits is closest to per_group_and_topic for legacy observers; the authoritative
		// resolution still uses the explicit policy.
		return channel.ThreadModePerGroupAndTopic
	default:
		return channel.ThreadModeChannelDefault
	}
}

// DisplayRouting shows both effective policies without changing saved prefs or their revision.
func DisplayRouting(mode channel.ThreadMode, private channel.PrivatePolicy, group channel.GroupPolicy, overrides []channel.GroupOverride) (channel.PrivatePolicy, channel.GroupPolicy, []channel.GroupOverride) {
	private, group = effectivePolicies(mode, private, group, overrides)
	return private, group, SortOverrides(overrides)
}

// effectivePolicies fills absent choices from legacy modes or the routes of previously saved partial policies.
func effectivePolicies(mode channel.ThreadMode, private channel.PrivatePolicy, group channel.GroupPolicy, overrides []channel.GroupOverride) (channel.PrivatePolicy, channel.GroupPolicy) {
	if !PolicyActive(private, group, overrides) {
		switch mode {
		case channel.ThreadModePerChatAndTopic:
			return channel.PrivatePolicyPerChat(), channel.GroupPolicyHybrid()
		case channel.ThreadModePerGroupAndTopic:
			return channel.PrivatePolicyTarget(), channel.GroupPolicyHybrid()
		case channel.ThreadModePerTopic:
			return channel.PrivatePolicyTarget(), channel.GroupPolicyTopic()
		default:
			return channel.PrivatePolicyTarget(), channel.GroupPolicyDefault()
		}
	}
	if private.IsZero() {
		private = channel.PrivatePolicyTarget()
	}
	if group.IsZero() {
		group = channel.GroupPolicyDefault()
		if private == channel.PrivatePolicyPerChat() && len(overrides) == 0 {
			// A private-only write used to delegate to per_chat_and_topic.
			group = channel.GroupPolicyHybrid()
		}
	}
	return private, group
}

// SortOverrides returns a canonical, order-independent copy for hashing and display.
func SortOverrides(in []channel.GroupOverride) []channel.GroupOverride {
	out := append([]channel.GroupOverride(nil), in...)
	sort.Slice(out, func(i, j int) bool { return out[i].ChatID() < out[j].ChatID() })
	return out
}

// policyConfig is the explicit orthogonal routing state used by Keys.
type policyConfig struct {
	private   channel.PrivatePolicy
	group     channel.GroupPolicy
	overrides map[string]channel.GroupPolicy
}

// ForSaved is the routing of a channel prefs row: when the orthogonal policy was written it drives resolution;
// otherwise the saved legacy thread_mode keeps its exact historical behavior. The four policy combinations that
// reproduce a legacy enum, with no overrides, delegate to the untouched legacy implementation so their output (including
// aliases and guest anchors) is byte-identical.
func ForSaved(v channel.View, mode channel.ThreadMode, private channel.PrivatePolicy, group channel.GroupPolicy, overrides []channel.GroupOverride) Routing {
	r := For(v, mode)
	if !PolicyActive(private, group, overrides) {
		return r
	}
	private, group = effectivePolicies(mode, private, group, overrides)
	if len(overrides) == 0 && legacyEquivalent(private, group) {
		return For(v, ProjectMode(private, group))
	}
	cfg := policyConfig{
		private:   private,
		group:     group,
		overrides: make(map[string]channel.GroupPolicy, len(overrides)),
	}
	for _, o := range overrides {
		cfg.overrides[o.ChatID()] = o.GroupPolicy()
	}
	r.policy = &cfg
	return r
}

// ValidatePolicyInput validates an optional partial update without reading saved state.
func ValidatePolicyInput(private *channel.PrivatePolicy, group *channel.GroupPolicy, overrides *[]channel.GroupOverride) error {
	if private != nil && !private.Valid() {
		return fmt.Errorf("invalid private_policy")
	}
	if group != nil && !group.Valid() {
		return fmt.Errorf("invalid group_policy")
	}
	if overrides != nil {
		if _, err := ParseOverrides(*overrides); err != nil {
			return err
		}
	}
	return nil
}

// ApplyRoutingUpdate treats an explicit legacy mode write as authoritative. Policy writes start from the effective
// settings and replace only the supplied fields before projecting a legacy mode for older managers.
func ApplyRoutingUpdate(v channel.View, threadMode *channel.ThreadMode, private *channel.PrivatePolicy, group *channel.GroupPolicy, overrides *[]channel.GroupOverride,
	currentMode channel.ThreadMode, currentPrivate channel.PrivatePolicy, currentGroup channel.GroupPolicy, currentOverrides []channel.GroupOverride) (
	channel.ThreadMode, channel.PrivatePolicy, channel.GroupPolicy, []channel.GroupOverride, error) {
	if threadMode != nil {
		return *threadMode, channel.PrivatePolicy{}, channel.GroupPolicy{}, nil, nil
	}
	if private == nil && group == nil && (overrides == nil || len(*overrides) == 0 && len(currentOverrides) == 0) {
		return currentMode, currentPrivate, currentGroup, currentOverrides, nil
	}
	nextPrivate, nextGroup := effectivePolicies(currentMode.ForDisplay(v.Capabilities.Threads), currentPrivate, currentGroup, currentOverrides)
	nextOverrides := currentOverrides
	if private != nil {
		nextPrivate = *private
	}
	if group != nil {
		nextGroup = *group
	}
	if overrides != nil {
		parsed, err := ParseOverrides(*overrides)
		if err != nil {
			return "", channel.PrivatePolicy{}, channel.GroupPolicy{}, nil, err
		}
		nextOverrides = parsed
	}
	if err := ValidatePolicy(nextPrivate, nextGroup, nextOverrides); err != nil {
		return "", channel.PrivatePolicy{}, channel.GroupPolicy{}, nil, err
	}
	if !PolicyActive(nextPrivate, nextGroup, nextOverrides) {
		return channel.ThreadModeChannelDefault, nextPrivate, nextGroup, nil, nil
	}
	nextPrivate, nextGroup = effectivePolicies(currentMode, nextPrivate, nextGroup, nextOverrides)
	return ProjectMode(nextPrivate, nextGroup), nextPrivate, nextGroup, nextOverrides, nil
}

// legacyEquivalent reports whether the effective pair reproduces one of the four legacy modes.
func legacyEquivalent(private channel.PrivatePolicy, group channel.GroupPolicy) bool {
	if private == channel.PrivatePolicyPerChat() {
		return group == channel.GroupPolicyHybrid()
	}
	return private == channel.PrivatePolicyTarget() &&
		(group == channel.GroupPolicyDefault() || group == channel.GroupPolicyHybrid() || group == channel.GroupPolicyTopic())
}

// policyKeys resolves a message under the orthogonal policy. The legacy identifier fallback mirrors the old switch
// branch for equivalent modes, so incomplete topics and unknown kinds keep the same behavior.
func (r Routing) policyKeys(m channel.Message) Keys {
	cfg := r.policy
	legacy := strings.TrimSpace(m.Thread)
	chatID, topicID := strings.TrimSpace(m.ChatID), strings.TrimSpace(m.TopicID)
	kind := m.ChatKind.Known()
	perChat := cfg.private == channel.PrivatePolicyPerChat()
	var topic string
	if (kind != channel.ChatKindDirect || perChat) && chatID != "" && topicID != "" {
		topic = TopicKey(chatID, topicID)
	}

	groupPolicy := cfg.group
	if isGroupLike(kind) {
		if p, ok := cfg.overrides[chatID]; ok {
			groupPolicy = p
		}
	}

	var primary string
	switch {
	case kind == channel.ChatKindDirect:
		if perChat {
			switch {
			case topic != "":
				primary = topic
			case topicID != "" || chatID == "":
				primary = legacy
			default:
				return bareDirectKeys(m, chatID, legacy)
			}
		}
		// target policy: direct chats follow the channel destination, matching the legacy modes that leave DMs
		// unrouted.

	case isGroupLike(kind):
		switch groupPolicy {
		case channel.GroupPolicyHybrid():
			switch {
			case topic != "":
				primary = topic
			case kind == channel.ChatKindGroup && topicID == "" && chatID != "":
				primary = GroupKey(chatID)
			default:
				primary = legacy
			}
		case channel.GroupPolicyTopic():
			if topic != "" {
				primary = topic
			} else {
				primary = legacy
			}
		case channel.GroupPolicyMessage(), channel.GroupPolicyShared():
			if chatID != "" {
				primary = GroupKey(chatID)
			} else {
				primary = legacy
			}
		default: // GroupPolicyDefault
			primary = ""
		}

	default:
		// Unclassified or future chat kinds mirror the legacy split modes: a complete structured topic pair still
		// routes, the opaque thread is the fallback, and the explicit default policy leaves the message on the target.
		switch groupPolicy {
		case channel.GroupPolicyHybrid(), channel.GroupPolicyTopic():
			if topic != "" {
				primary = topic
			} else {
				primary = legacy
			}
		case channel.GroupPolicyMessage(), channel.GroupPolicyShared():
			primary = legacy
		default: // GroupPolicyDefault
			primary = ""
		}
	}

	keys := Keys{primary: primary}
	// Shared mode's alias and topic suppression applies only to non-direct chats, including unknown or empty
	// ChatKind. Direct chats keep their private-policy rules, so per_chat direct topics (including guest direct
	// topics) keep the structured topic key, and only the target guest branch in Keys() keeps its legacy delegation.
	shared := groupPolicy == channel.GroupPolicyShared() && kind != channel.ChatKindDirect
	if groupPolicy == channel.GroupPolicyMessage() && isGroupLike(kind) && topic != "" && primary == GroupKey(chatID) {
		// The stable group and topic keys can join existing bindings. There is no opaque key in this pair.
		keys.groupPrimary = true
		keys.alias = topic
	} else if legacy != "" && topic != "" && legacy != topic && !shared {
		// Hybrid/topic modes keep the old dual-key pairing: the two candidate keys swap primary/alias. For non-direct
		// chats under shared mode, the structured topic is never exposed, so only the opaque thread can be aliased.
		switch primary {
		case legacy:
			keys.alias = topic
		case topic:
			keys.alias = legacy
		}
	} else if legacy != "" && legacy != primary && shared {
		keys.alias = legacy
	}
	if !shared && (keys.primary == topic || keys.alias == topic) {
		keys.topic = topic
	}
	switch {
	case kind == channel.ChatKindDirect && perChat:
		markRootAnchor(&keys, m, chatID, topic, DirectKey(chatID))
	case isGroupLike(kind) && groupPolicy == channel.GroupPolicyHybrid():
		markRootAnchor(&keys, m, chatID, topic, GroupKey(chatID))
	}
	return keys
}

func isGroupLike(kind channel.ChatKind) bool {
	return kind == channel.ChatKindGroup || kind == channel.ChatKindTopic
}

// TargetOverrideFor reports the precedence hint shown on channel details. The transport hint is the manager's own
// extension-level decision; when the saved policy is explicit it takes precedence over the legacy mode projection.
func TargetOverrideFor(v channel.View, mode channel.ThreadMode, private channel.PrivatePolicy, group channel.GroupPolicy, overrides []channel.GroupOverride, transport map[string]*channel.TargetOverride) *channel.TargetOverride {
	if v.ReadOnly || v.Source == channel.SourceMarket || v.Target == nil {
		return nil
	}
	plugin := v.Source == channel.SourcePlugin && v.Installed
	if PolicyActive(private, group, overrides) {
		// An explicit policy is authoritative, including "no precedence": it clears the manager's transport hint.
		private, group = effectivePolicies(mode, private, group, overrides)
		return policyHintOrNil(PolicyOverrideHint(private, group))
	} else if plugin && mode != "" {
		switch mode {
		case channel.ThreadModePerGroupAndTopic:
			return &channel.TargetOverride{Mode: channel.TargetOverrideGroupsAndTopics}
		case channel.ThreadModePerTopic:
			return &channel.TargetOverride{Mode: channel.TargetOverrideTopics}
		case channel.ThreadModePerChatAndTopic:
			return &channel.TargetOverride{Mode: channel.TargetOverrideChatsAndTopics}
		default:
			// An explicit channel_default clears the hint; do not fall back to the transport hint.
			return nil
		}
	}
	if hint := transport[v.ID]; hint != nil {
		return hint
	}
	// A missing map is an older manager. A map without an entry explicitly clears the transport hint.
	if transport == nil && plugin && v.Capabilities.Threads {
		return &channel.TargetOverride{Mode: channel.TargetOverrideThreads}
	}
	return nil
}

func policyHintOrNil(mode string) *channel.TargetOverride {
	if mode == "" {
		return nil
	}
	return &channel.TargetOverride{Mode: mode}
}

// PolicyOverrideHint maps the orthogonal policy to the target_override mode string, or "" when no routing precedence
// applies (everything follows the channel target).
func PolicyOverrideHint(private channel.PrivatePolicy, group channel.GroupPolicy) string {
	switch group {
	case channel.GroupPolicyHybrid():
		if private == channel.PrivatePolicyPerChat() {
			return channel.TargetOverrideChatsAndTopics
		}
		return channel.TargetOverrideGroupsAndTopics
	case channel.GroupPolicyTopic():
		return channel.TargetOverrideTopics
	case channel.GroupPolicyMessage(), channel.GroupPolicyShared():
		// Shared group context still bypasses the channel target for group messages, so keep the group hint.
		return channel.TargetOverrideGroupsAndTopics
	default: // GroupPolicyDefault
		if private == channel.PrivatePolicyPerChat() {
			return channel.TargetOverrideChatsAndTopics
		}
		return ""
	}
}
