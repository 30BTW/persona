package inboxview

import (
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// entities preserves the canonical path's order, from the source object to its enclosing entity.
func entities(lang i18n.Lang, path []assistantwire.ExternalRef) []assistantwire.InboxExternalEntity {
	var out []assistantwire.InboxExternalEntity
	for _, ref := range path {
		node := ref.Item
		if node.ID == "" {
			node = ref.Container
		}
		if node.ID == "" {
			continue
		}
		option := assistantwire.InboxExternalEntity{Ref: ref, Kind: node.Kind, DeliveryRoute: assistantwire.InboxEntitySupervisorFirst}
		var key string
		switch ref.Provider {
		case assistantwire.ExternalProviderGitHub, "gitlab":
			switch node.Kind {
			case assistantwire.ExternalKindPull:
				key = "assistant-inbox.entity_pull_request"
				if ref.Provider == "gitlab" {
					key = "assistant-inbox.entity_merge_request"
				}
			case assistantwire.ExternalKindIssue:
				key = "assistant-inbox.entity_issue"
			}
			option.DefaultBind, option.DeliveryRoute = true, assistantwire.InboxEntityAgentIfLive
		case "lark":
			switch node.Kind {
			case "thread":
				key = "assistant-inbox.entity_chat_thread"
			case "chat":
				key = "assistant-inbox.entity_chat"
			}
		case "mail":
			if node.Kind == "thread" {
				key = "assistant-inbox.entity_email_thread"
			}
		}
		if key != "" {
			option.Label = i18n.T(lang, key, i18n.Args{"number": string(node.ID)})
			out = append(out, option)
		}
	}
	return out
}
