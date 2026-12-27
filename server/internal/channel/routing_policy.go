package channel

import (
	"encoding/json"
	"strings"
)

// PrivatePolicy selects how direct chats are routed. Its zero value leaves the policy unset.
type PrivatePolicy struct{ value string }

// PrivatePolicyTarget keeps direct chats on the channel's default destination.
func PrivatePolicyTarget() PrivatePolicy { return PrivatePolicy{"target"} }

// PrivatePolicyPerChat gives every direct chat its own conversation. Topics inside a direct chat still split.
func PrivatePolicyPerChat() PrivatePolicy { return PrivatePolicy{"per_chat"} }

func (p PrivatePolicy) String() string { return p.value }
func (p PrivatePolicy) IsZero() bool   { return p.value == "" }

// Valid reports whether the wire value is a supported private policy or unset.
func (p PrivatePolicy) Valid() bool {
	return p.IsZero() || p == PrivatePolicyTarget() || p == PrivatePolicyPerChat()
}

func (p PrivatePolicy) MarshalText() ([]byte, error) { return []byte(p.value), nil }
func (p *PrivatePolicy) UnmarshalText(raw []byte) error {
	// Keep unfamiliar wire values distinct from an omitted policy so validation can reject them
	// on writes and a rolling upgrade can still read the saved settings.
	*p = PrivatePolicy{string(raw)}
	return nil
}

// GroupPolicy selects how ordinary group messages and topics are routed. Its zero value leaves the policy unset.
type GroupPolicy struct{ value string }

// GroupPolicyDefault sends every group message to the channel destination.
func GroupPolicyDefault() GroupPolicy { return GroupPolicy{"default"} }

// GroupPolicyHybrid splits topics and shares one conversation per group for flat messages.
func GroupPolicyHybrid() GroupPolicy { return GroupPolicy{"hybrid"} }

// GroupPolicyTopic splits topics.
func GroupPolicyTopic() GroupPolicy { return GroupPolicy{"topic"} }

// GroupPolicyMessage shares one conversation per group and keeps topic bindings as aliases.
func GroupPolicyMessage() GroupPolicy { return GroupPolicy{"message"} }

// GroupPolicyShared shares one conversation per group across topics.
func GroupPolicyShared() GroupPolicy { return GroupPolicy{"shared"} }

func (p GroupPolicy) String() string { return p.value }
func (p GroupPolicy) IsZero() bool   { return p.value == "" }

// Valid reports whether the wire value is a supported group policy or unset.
func (p GroupPolicy) Valid() bool {
	switch p {
	case GroupPolicy{}, GroupPolicyDefault(), GroupPolicyHybrid(), GroupPolicyTopic(), GroupPolicyMessage(), GroupPolicyShared():
		return true
	default:
		return false
	}
}

func (p GroupPolicy) MarshalText() ([]byte, error) { return []byte(p.value), nil }
func (p *GroupPolicy) UnmarshalText(raw []byte) error {
	*p = GroupPolicy{string(raw)}
	return nil
}

// GroupOverride is one chat-specific group policy that wins over the channel-wide group policy. Fields are private
// (the wire names stay chat_id/group_policy via JSON tags); callers construct it through NewGroupOverride and read it
// through the accessors.
type GroupOverride struct {
	chat   string
	policy GroupPolicy
}

// NewGroupOverride builds an override; callers validate the values through the channel routing rules.
func NewGroupOverride(chat string, groupPolicy GroupPolicy) GroupOverride {
	return GroupOverride{chat: strings.TrimSpace(chat), policy: GroupPolicy{strings.TrimSpace(groupPolicy.value)}}
}

// ChatID returns the overridden group chat id.
func (o GroupOverride) ChatID() string { return o.chat }

// GroupPolicy returns the policy effective for the overridden chat.
func (o GroupOverride) GroupPolicy() GroupPolicy { return o.policy }

// UnmarshalJSON decodes one {"chat_id","group_policy"} entry.
func (o *GroupOverride) UnmarshalJSON(data []byte) error {
	var raw struct {
		ChatID      string      `json:"chat_id"`
		GroupPolicy GroupPolicy `json:"group_policy"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return err
	}
	*o = NewGroupOverride(raw.ChatID, raw.GroupPolicy)
	return nil
}

// MarshalJSON emits the stable wire shape.
func (o GroupOverride) MarshalJSON() ([]byte, error) {
	return json.Marshal(struct {
		ChatID      string      `json:"chat_id"`
		GroupPolicy GroupPolicy `json:"group_policy"`
	}{o.chat, o.policy})
}
