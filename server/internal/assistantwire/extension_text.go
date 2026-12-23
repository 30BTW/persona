package assistantwire

import (
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/wireids"
)

// MethodExtensionText is ExtensionText → ExtensionTextTold: whether the extensions are told words the hub's event about a
// session has of the assistant, which may name a to-do they are not shown (docs/extensions/extensions.md, "Never shown to
// extensions"). An error, an older assistant's too, says that nobody can tell: the event then goes without the words.
const MethodExtensionText = "assistant.extension_text"

var ExtensionTextMethod = buswire.Method[ExtensionText, ExtensionTextTold]{Name: MethodExtensionText}

// ExtensionText is assistant.extension_text's params: the words, and the card they are the summary of, if they are one's.
type ExtensionText struct {
	Text          string                `json:"text"`
	InteractionID wireids.InteractionID `json:"interaction_id,omitempty"`
}

// ExtensionTextTold is its answer.
type ExtensionTextTold struct {
	Told bool `json:"told"`
}
