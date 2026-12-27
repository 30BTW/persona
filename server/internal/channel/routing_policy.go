package channel

import (
	"encoding/json"
	"strings"
)

// Orthogonal routing policy values stored additively alongside the legacy ThreadMode. The empty string means the
// legacy thread_mode still drives routing. They are untyped string constants so no new named primitive is counted.
const (
	// PrivatePolicyTarget keeps direct chats on the channel's default destination.
	PrivatePolicyTarget = "target"
	// PrivatePolicyPerChat gives every direct chat its own conversation; topics inside a direct chat still split.
	PrivatePolicyPerChat = "per_chat"

	// GroupPolicyDefault sends every group message to the channel destination.
	GroupPolicyDefault = "default"
	// GroupPolicyHybrid: topics split, flat group messages share one conversation per group (per_group_and_topic).
	GroupPolicyHybrid = "hybrid"
	// GroupPolicyTopic: only complete topics split (per_topic).
	GroupPolicyTopic = "topic"
	// GroupPolicyMessage: every group message, including messages carrying a topic id, shares one conversation per group.
	GroupPolicyMessage = "message"
	// GroupPolicyShared: topic replies and flat messages all share one group conversation across topics.
	GroupPolicyShared = "shared"
)

// GroupOverride is one chat-specific group policy that wins over the channel-wide group policy. Fields are private
// (the wire names stay chat_id/group_policy via JSON tags); callers construct it through NewGroupOverride and read it
// through the accessors.
type GroupOverride struct {
	chat   string
	policy string
}

// NewGroupOverride builds an override; callers validate the values through the channel routing rules.
func NewGroupOverride(chat, groupPolicy string) GroupOverride {
	return GroupOverride{chat: strings.TrimSpace(chat), policy: strings.TrimSpace(groupPolicy)}
}

// ChatID returns the overridden group chat id.
func (o GroupOverride) ChatID() string { return o.chat }

// GroupPolicy returns the policy effective for the overridden chat.
func (o GroupOverride) GroupPolicy() string { return o.policy }

// UnmarshalJSON decodes one {"chat_id","group_policy"} entry.
func (o *GroupOverride) UnmarshalJSON(data []byte) error {
	var raw struct {
		ChatID      string `json:"chat_id"`
		GroupPolicy string `json:"group_policy"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	o.chat = strings.TrimSpace(raw.ChatID)
	o.policy = strings.TrimSpace(raw.GroupPolicy)
	return nil
}

// MarshalJSON emits the stable wire shape.
func (o GroupOverride) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		ChatID      string `json:"chat_id"`
		GroupPolicy string `json:"group_policy"`
	}{o.chat, o.policy})
}
