package channelroute

import (
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
)

// DirectMainFallbackKeys rewrites a legacy bare top-level direct message's unique per-message primary (chat:<message
// id>) to the stable DirectKey(chat) a full-session visitor pinned, but only when the message's own primary has no
// alias yet and the pin carries an active binding. It is read-only: the dynamic key stays unaliased, so every later
// top-level message resolves to the same pin without growing the alias budget. An absent, expired or reset pin leaves
// keys unchanged and the caller opens a fresh route.
func DirectMainFallbackKeys(b *assistantwire.ChannelTopics, keys Keys, now time.Time, ttl time.Duration) Keys {
	chatID := strings.TrimSpace(keys.directChat)
	if chatID == "" || b == nil {
		return keys
	}
	if strings.TrimSpace(keys.primary) != "" && b.Aliases[keys.primary] != "" {
		return keys
	}
	pin := DirectKey(chatID)
	id := b.Aliases[pin]
	if id == "" {
		return keys
	}
	topic, ok := b.Entities[id]
	if !ok || !BindingActive(topic.Binding, now, ttl) {
		return keys
	}
	keys.primary = pin
	return keys
}

// legacyDirectFallbackKeys continues a live route saved under just the opaque thread key before chat_id was available.
// The producer must still report that exact key. Other aliases or a structured topic marker make the old row ambiguous.
// This does not attach the stable chat key to a row whose original chat was never recorded.
func legacyDirectFallbackKeys(b *assistantwire.ChannelTopics, keys Keys, now time.Time, ttl time.Duration) Keys {
	legacy := keys.legacyDirect
	if legacy == "" || b == nil || b.Aliases[keys.primary] != "" {
		return keys
	}
	id := b.Aliases[legacy]
	if id == "" {
		return keys
	}
	topic := b.Entities[id]
	if topic.StructuredKey != "" || !BindingActive(topic.Binding, now, ttl) {
		return keys
	}
	for key, owner := range b.Aliases {
		if key != legacy && owner == id {
			return keys
		}
	}
	keys.primary = legacy
	return keys
}

// ResolveRouteKeys applies the read-only fallbacks and structured-key mismatch protection used at admission.
func ResolveRouteKeys(b *assistantwire.ChannelTopics, keys Keys, now time.Time, ttl time.Duration) Keys {
	keys = DirectMainFallbackKeys(b, keys, now, ttl)
	return MatchingKeys(b, legacyDirectFallbackKeys(b, keys, now, ttl))
}
