package channelroute

import (
	"fmt"
	"sort"
	"strings"

	"github.com/nwverse/persona/server/internal/channel"
)

// Policy value constants live in the channel contract package (channel.PrivatePolicy*, channel.GroupPolicy*) so the
// API, prefs and resolver share one closed set. This package adds the resolution rules.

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
		policy := strings.TrimSpace(entry.GroupPolicy())
		if !ValidGroupOverride(policy) {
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

// ValidPrivate reports whether a private policy value is supported ("" is accepted as unset).
func ValidPrivate(p string) bool {
	switch p {
	case "", channel.PrivatePolicyTarget, channel.PrivatePolicyPerChat:
		return true
	default:
		return false
	}
}

// ValidGroup reports whether a group policy value is supported ("" is accepted as unset).
func ValidGroup(g string) bool {
	switch g {
	case "", channel.GroupPolicyDefault, channel.GroupPolicyHybrid, channel.GroupPolicyTopic,
		channel.GroupPolicyMessage, channel.GroupPolicyShared:
		return true
	default:
		return false
	}
}

// ValidGroupOverride reports whether g may be used as a per-group override. Every channel-wide group policy is
// overridable, including default (a selected group can be forced back to the channel target).
func ValidGroupOverride(g string) bool {
	switch g {
	case channel.GroupPolicyDefault, channel.GroupPolicyHybrid, channel.GroupPolicyTopic,
		channel.GroupPolicyMessage, channel.GroupPolicyShared:
		return true
	default:
		return false
	}
}

// ValidatePolicy checks an explicit orthogonal policy payload. Empty values are allowed (the legacy mode then drives
// routing); override entries are validated separately through ParseOverrides.
func ValidatePolicy(private, group string, overrides []channel.GroupOverride) error {
	if !ValidPrivate(private) {
		return fmt.Errorf("private_policy must be target or per_chat")
	}
	if !ValidGroup(group) {
		return fmt.Errorf("group_policy must be default, hybrid, topic, message or shared")
	}
	seen := map[string]bool{}
	for _, o := range overrides {
		if !ValidGroupOverride(o.GroupPolicy()) {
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

// PolicyActive reports whether any orthogonal field was explicitly supplied. When false the legacy thread_mode keeps
// driving routing exactly as before.
func PolicyActive(private, group string, overrides []channel.GroupOverride) bool {
	return strings.TrimSpace(private) != "" || strings.TrimSpace(group) != "" || len(overrides) > 0
}

// ProjectMode maps an explicit orthogonal policy onto the legacy thread_mode advertised to older managers and clients.
// The mapping is lossless for the four legacy combinations; the new message/shared modes project to the closest group
// sharing mode.
func ProjectMode(private, group string) channel.ThreadMode {
	if private == channel.PrivatePolicyPerChat {
		// per_chat is the only policy that routes direct chats; the legacy enum carrying it also splits direct topics.
		return channel.ThreadModePerChatAndTopic
	}
	switch group {
	case channel.GroupPolicyHybrid:
		return channel.ThreadModePerGroupAndTopic
	case channel.GroupPolicyTopic:
		return channel.ThreadModePerTopic
	case channel.GroupPolicyMessage, channel.GroupPolicyShared:
		// Group sharing without topic splits is closest to per_group_and_topic for legacy observers; the authoritative
		// resolution still uses the explicit policy.
		return channel.ThreadModePerGroupAndTopic
	default:
		return channel.ThreadModeChannelDefault
	}
}

// DisplayRouting fills the orthogonal fields for a Settings view. Stored policy values win; when the stored config
// only carries the legacy mode, that mode is losslessly projected back so new clients can render the two selectors.
// It is a view-only projection: the stored prefs and revision keep using the legacy fields until an explicit write.
func DisplayRouting(mode channel.ThreadMode, storedPrivate, storedGroup string, storedOverrides []channel.GroupOverride) (string, string, []channel.GroupOverride) {
	if storedPrivate != "" || storedGroup != "" || len(storedOverrides) > 0 {
		return storedPrivate, storedGroup, SortOverrides(storedOverrides)
	}
	switch mode {
	case channel.ThreadModePerChatAndTopic:
		return channel.PrivatePolicyPerChat, channel.GroupPolicyHybrid, nil
	case channel.ThreadModePerGroupAndTopic:
		return channel.PrivatePolicyTarget, channel.GroupPolicyHybrid, nil
	case channel.ThreadModePerTopic:
		return channel.PrivatePolicyTarget, channel.GroupPolicyTopic, nil
	default:
		return channel.PrivatePolicyTarget, channel.GroupPolicyDefault, nil
	}
}

// SortOverrides returns a canonical, order-independent copy for hashing and display.
func SortOverrides(in []channel.GroupOverride) []channel.GroupOverride {
	out := append([]channel.GroupOverride(nil), in...)
	sort.Slice(out, func(i, j int) bool { return out[i].ChatID() < out[j].ChatID() })
	return out
}

// policyConfig is the explicit orthogonal routing state used by Keys.
type policyConfig struct {
	private   string
	group     string
	overrides map[string]string
}

// ForSaved is the routing of a channel prefs row: when the orthogonal policy was written it drives resolution;
// otherwise the saved legacy thread_mode keeps its exact historical behavior. The four policy combinations that
// reproduce a legacy enum, with no overrides, delegate to the untouched legacy implementation so their output (including
// aliases and guest anchors) is byte-identical.
func ForSaved(v channel.View, mode channel.ThreadMode, private, group string, overrides []channel.GroupOverride) Routing {
	r := For(v, mode)
	private = strings.TrimSpace(private)
	group = strings.TrimSpace(group)
	if !PolicyActive(private, group, overrides) {
		return r
	}
	if len(overrides) == 0 && LegacyEquivalent(private, group) {
		return For(v, ProjectMode(private, group))
	}
	cfg := policyConfig{
		private:   private,
		group:     group,
		overrides: make(map[string]string, len(overrides)),
	}
	if cfg.private == "" {
		cfg.private = channel.PrivatePolicyTarget
	}
	if cfg.group == "" {
		cfg.group = channel.GroupPolicyDefault
	}
	for _, o := range overrides {
		cfg.overrides[o.ChatID()] = o.GroupPolicy()
	}
	r.policy = &cfg
	return r
}

// ValidatePolicyInput validates an optional partial update without reading saved state.
func ValidatePolicyInput(private, group *string, overrides *[]channel.GroupOverride) error {
	if private != nil && !ValidPrivate(*private) {
		return fmt.Errorf("invalid private_policy")
	}
	if group != nil && !ValidGroup(*group) {
		return fmt.Errorf("invalid group_policy")
	}
	if overrides != nil {
		if _, err := ParseOverrides(*overrides); err != nil {
			return err
		}
	}
	return nil
}

// ApplyPolicy merges an input over saved prefs and returns the canonical policy plus its legacy projection. When the
// resulting policy is inactive (all empty), the projected mode is the explicit channel default so the stored enum and
// the new fields stay consistent for older clients.
func ApplyPolicy(private, group *string, overrides *[]channel.GroupOverride, currentPrivate, currentGroup string, currentOverrides []channel.GroupOverride) (string, string, []channel.GroupOverride, channel.ThreadMode, error) {
	if err := ValidatePolicyInput(private, group, overrides); err != nil {
		return "", "", nil, "", err
	}
	nextPrivate, nextGroup := currentPrivate, currentGroup
	nextOverrides := currentOverrides
	if private != nil {
		nextPrivate = strings.TrimSpace(*private)
	}
	if group != nil {
		nextGroup = strings.TrimSpace(*group)
	}
	if overrides != nil {
		parsed, err := ParseOverrides(*overrides)
		if err != nil {
			return "", "", nil, "", err
		}
		nextOverrides = parsed
	}
	if err := ValidatePolicy(nextPrivate, nextGroup, nextOverrides); err != nil {
		return "", "", nil, "", err
	}
	if !PolicyActive(nextPrivate, nextGroup, nextOverrides) {
		return "", "", nil, channel.ThreadModeChannelDefault, nil
	}
	return nextPrivate, nextGroup, nextOverrides, ProjectMode(nextPrivate, nextGroup), nil
}

// ApplyRoutingUpdate is the single write path for the routing fields. An explicit legacy thread_mode write is the
// source of truth and clears the additive policy; otherwise a policy write merges over the stored values and keeps
// the projected legacy enum consistent for older managers. With no routing field in the request the stored values
// are returned unchanged.
func ApplyRoutingUpdate(threadMode *channel.ThreadMode, private, group *string, overrides *[]channel.GroupOverride,
	currentMode channel.ThreadMode, currentPrivate, currentGroup string, currentOverrides []channel.GroupOverride) (
	channel.ThreadMode, string, string, []channel.GroupOverride, error) {
	if threadMode != nil {
		return *threadMode, "", "", nil, nil
	}
	if private == nil && group == nil && overrides == nil {
		return currentMode, currentPrivate, currentGroup, currentOverrides, nil
	}
	nextPrivate, nextGroup, nextOverrides, projectedMode, err := ApplyPolicy(private, group, overrides, currentPrivate, currentGroup, currentOverrides)
	return projectedMode, nextPrivate, nextGroup, nextOverrides, err
}

// LegacyEquivalent reports whether a policy combination reproduces one of the four stored thread_mode enums exactly.
// The per-chat enum only combines the hybrid group behavior with per-chat private routing; per-chat plus any other
// group policy is new behavior and keeps the explicit policy path.
func LegacyEquivalent(private, group string) bool {
	if private == channel.PrivatePolicyPerChat {
		return group == "" || group == channel.GroupPolicyHybrid
	}
	switch group {
	case channel.GroupPolicyDefault, "", channel.GroupPolicyHybrid, channel.GroupPolicyTopic:
		return true
	default:
		return false
	}
}

// policyKeys resolves a message under the orthogonal policy. The legacy identifier fallback mirrors the old switch
// branch for equivalent modes, so incomplete topics and unknown kinds keep the same behavior.
func (r Routing) policyKeys(m channel.Message) Keys {
	cfg := r.policy
	legacy := strings.TrimSpace(m.Thread)
	chatID, topicID := strings.TrimSpace(m.ChatID), strings.TrimSpace(m.TopicID)
	kind := m.ChatKind.Known()
	perChat := cfg.private == channel.PrivatePolicyPerChat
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
				primary = DirectKey(chatID)
			}
		}
		// target policy: direct chats follow the channel destination, matching the legacy modes that leave DMs
		// unrouted.

	case kind == channel.ChatKindGroup:
		switch groupPolicy {
		case channel.GroupPolicyHybrid:
			switch {
			case topic != "":
				primary = topic
			case topicID == "" && chatID != "":
				primary = GroupKey(chatID)
			default:
				primary = legacy
			}
		case channel.GroupPolicyTopic:
			if topic != "" {
				primary = topic
			} else {
				primary = legacy
			}
		case channel.GroupPolicyMessage, channel.GroupPolicyShared:
			if chatID != "" {
				primary = GroupKey(chatID)
			} else {
				primary = legacy
			}
		default: // GroupPolicyDefault
			primary = ""
		}

	case kind == channel.ChatKindTopic:
		// A structured topic message is handled by the group policy of its chat. A complete topic pair splits under
		// hybrid/topic; the sharing modes keep the group key; an incomplete pair falls back to the opaque thread.
		switch groupPolicy {
		case channel.GroupPolicyHybrid, channel.GroupPolicyTopic:
			if topic != "" {
				primary = topic
			} else {
				primary = legacy
			}
		case channel.GroupPolicyMessage, channel.GroupPolicyShared:
			if chatID != "" {
				primary = GroupKey(chatID)
			} else {
				primary = legacy
			}
		default:
			primary = legacy
		}

	default:
		// Unclassified or future chat kinds mirror the legacy split modes: a complete structured topic pair still
		// routes, the opaque thread is the fallback, and the explicit default policy leaves the message on the target.
		switch groupPolicy {
		case channel.GroupPolicyHybrid, channel.GroupPolicyTopic:
			if topic != "" {
				primary = topic
			} else {
				primary = legacy
			}
		case channel.GroupPolicyMessage, channel.GroupPolicyShared:
			primary = legacy
		default: // GroupPolicyDefault
			primary = ""
		}
	}

	keys := Keys{primary: primary}
	if groupPolicy == channel.GroupPolicyMessage && isGroupLike(kind) && topic != "" && primary == GroupKey(chatID) {
		// Message mode recognizes the structured topic: attach it as the alias so a topic binding folds into the
		// shared group conversation. The producer's opaque thread, when present and different, is the other alias;
		// the single alias slot follows the structured key because MatchingKeys guards the opaque one.
		keys.alias = topic
	} else if legacy != "" && topic != "" && legacy != topic && groupPolicy != channel.GroupPolicyShared {
		// Hybrid/topic modes keep the old dual-key pairing: the two candidate keys swap primary/alias. Shared mode
		// never exposes the structured topic, so only the opaque thread can be aliased.
		switch primary {
		case legacy:
			keys.alias = topic
		case topic:
			keys.alias = legacy
		}
	} else if legacy != "" && legacy != primary && groupPolicy == channel.GroupPolicyShared {
		keys.alias = legacy
	}
	if groupPolicy != channel.GroupPolicyShared && (keys.primary == topic || keys.alias == topic) {
		keys.topic = topic
	}
	return keys
}

func isGroupLike(kind channel.ChatKind) bool {
	return kind == channel.ChatKindGroup || kind == channel.ChatKindTopic
}

// TargetOverrideFor reports the precedence hint shown on channel details. The transport hint is the manager's own
// extension-level decision; when the saved policy is explicit it takes precedence over the legacy mode projection.
func TargetOverrideFor(v channel.View, mode channel.ThreadMode, private, group string, overrides []channel.GroupOverride, transport map[string]*channel.TargetOverride) *channel.TargetOverride {
	if v.ReadOnly || v.Source == channel.SourceMarket || v.Target == nil {
		return nil
	}
	plugin := v.Source == channel.SourcePlugin && v.Installed
	if PolicyActive(private, group, overrides) {
		// An explicit policy is authoritative, including "no precedence": it clears the manager's transport hint.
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
func PolicyOverrideHint(private, group string) string {
	switch group {
	case channel.GroupPolicyHybrid:
		if private == channel.PrivatePolicyPerChat {
			return channel.TargetOverrideChatsAndTopics
		}
		return channel.TargetOverrideGroupsAndTopics
	case channel.GroupPolicyTopic:
		return channel.TargetOverrideTopics
	case channel.GroupPolicyMessage, channel.GroupPolicyShared:
		// Shared group context still bypasses the channel target for group messages, so keep the group hint.
		return channel.TargetOverrideGroupsAndTopics
	default: // GroupPolicyDefault
		if private == channel.PrivatePolicyPerChat {
			return channel.TargetOverrideChatsAndTopics
		}
		return ""
	}
}
