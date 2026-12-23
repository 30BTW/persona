package taskapp

import (
	"strings"

	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
)

// OwnerAuthoredDecisionText is the hub-side backstop against non-owner inputs settling a
// pending decision. The node's promptSource already whitelists genuine user input on the
// hook path (which carries no text), but an older node still reports a side conversation as
// "user", and the hub's own user_spoke path can carry text with provenance. Anything wrapped
// as a side conversation, carrying a message-source/relay/injection envelope, or otherwise
// attributed to an automated source is not the owner answering the ask. A user-pasted block
// protected by ProtectUserMessage has no inferred source and still counts as the owner's
// words: UserAuthoredContext is checked first, because its author=user wrapper leaves raw
// markers (including the side-conversation template) intact.
func OwnerAuthoredDecisionText(text string) bool {
	if text == "" {
		return true // hook events carry no prompt text; prompt_source is their gate
	}
	if words := strings.Fields(text); len(words) > 0 && strings.EqualFold(words[0], "/compact") {
		return false // context maintenance does not answer an owner decision
	}
	// A protected paste is the owner's words even when it quotes a machine template: the
	// other classifiers (ParseInjected, ItemSource, ProtectUserMessage itself) honor the same
	// exception, so the raw-text side-conversation regex must not override it.
	if prompts.UserAuthoredContext(text) {
		return true
	}
	if prompts.IsSideConversation(text) {
		return false
	}
	if src := prompts.ItemSource(proto.Item{Role: "user", Kind: proto.KindText, Text: text}); src != nil && src.Kind != "" {
		return false
	}
	// ItemSource only maps injected text that carries a MessageSource kind. Plain scheduled
	// follow-ups, inbox/lost-tasks/ask_later notices and the <persona-wake>/<persona-inbox>
	// forms have none, so reject every remaining Persona-written injection explicitly.
	if prompts.ParseInjected(text) != nil {
		return false
	}
	return prompts.ParseRelaySource(text) == nil
}
