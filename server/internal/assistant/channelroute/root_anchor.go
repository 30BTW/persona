package channelroute

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// RootBinding returns the conversation that handled the root message of a structured topic split, for seeding a new
// topic entity's first binding. It only applies when the topic key and its opaque alias have no entity yet, the
// stable chat-level route still has an active binding under ttl, and the durable channel anchor identifies exactly
// one conversation. Missing anchors, other chats/channels, expired chat routes and visitor routes return nil; the
// caller then opens the topic's own conversation.
func RootBinding(topics *assistantwire.ChannelTopics, anchors Anchors, contribution string, keys Keys,
	now time.Time, ttl time.Duration) *assistantwire.ChannelThreadBinding {
	if topics == nil {
		return nil
	}
	chatID, topicID, chatKey, ok := keys.RootAnchor()
	if !ok || chatID == "" || topicID == "" || chatKey == "" {
		return nil
	}
	if keys.Primary() != TopicKey(chatID, topicID) {
		// A later key resolution rewrote the topic (legacy fallback or mismatch protection); do not inherit.
		return nil
	}
	chatTopicID := topics.Aliases[chatKey]
	if chatTopicID == "" {
		return nil
	}
	chatTopic, exists := topics.Entities[chatTopicID]
	if !exists || !BindingActive(chatTopic.Binding, now, ttl) {
		return nil
	}
	machine, session, found := anchors.ConversationForRoot(contribution, chatID, topicID)
	if !found {
		return nil
	}
	return &assistantwire.ChannelThreadBinding{
		MachineID: wireids.MachineID(machine),
		SessionID: wireids.SessionID(session),
		At:        now,
	}
}

// BindKeysWithRoot is BindKeys plus the optional first-binding inheritance from RootBinding. The inherited binding is
// applied to the newly created topic entity only; existing entities and alias joins are left as BindKeys found them.
func BindKeysWithRoot(current *assistantwire.ChannelTopics, keys Keys, id assistantwire.ChannelTopicID, now time.Time,
	ttl time.Duration, anchors Anchors, contribution string) *assistantwire.ChannelTopics {
	var primary, alias assistantwire.ChannelTopicID
	if current != nil {
		primary = current.Aliases[keys.Primary()]
		alias = current.Aliases[keys.Alias()]
	}
	var inherited *assistantwire.ChannelThreadBinding
	if primary == "" && alias == "" {
		inherited = RootBinding(current, anchors, contribution, keys, now, ttl)
	}
	topics := BindKeys(current, keys, id, now, ttl)
	if inherited != nil {
		topic := topics.Entities[id]
		topic.Binding = *inherited
		topics.Entities[id] = topic
	}
	return topics
}
