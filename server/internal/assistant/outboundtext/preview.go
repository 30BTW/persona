package outboundtext

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// EffectivePreviewMentions uses the selected source's preparation. A shortened
// display hint is never evidence about which people will be mentioned.
func EffectivePreviewMentions(selected *assistantwire.InboxOutboundOption, bindings []Binding) (bound, plain []string) {
	if selected == nil {
		return PreviewLabels(bindings, true)
	} // original connector reply
	for _, b := range bindings {
		label := "@" + b.Token
		if slices.Contains(selected.PlainMentions, connectorwire.OutboundMention{Ref: b.UserID, Name: b.Token}) {
			plain = append(plain, label)
		} else {
			bound = append(bound, label)
		}
	}
	return bound, plain
}

// FormatTarget is the target a card shows: the chat's sanitized title with its id, or the id alone when the title
// is empty or only repeats it.
func FormatTarget(l i18n.Lang, target, title string) string {
	title = SanitizeDisplay(title, MaxChatTitleRunes)
	if title == "" || strings.EqualFold(title, strings.TrimSpace(target)) {
		return target
	}
	return i18n.T(l, "assistant-outbound.target_with_name", i18n.Args{"name": title, "target": target})
}
