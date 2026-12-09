package outboundvoice

import (
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const maxChatTitleRunes = 120

// ValidLarkReplyMessageID reports whether id is a valid Feishu/Lark om_ message identifier.
func ValidLarkReplyMessageID(id string) bool {
	if !strings.HasPrefix(id, "om_") || len(id) <= 3 || len(id) > 200 {
		return false
	}
	for i := 3; i < len(id); i++ {
		c := id[i]
		if !((c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

// HasVerifiedName reports whether opt carries a display name distinct from raw target IDs.
func HasVerifiedName(opt assistantwire.InboxOutboundOption, rawTarget string, sanitize func(string, int) string) bool {
	name := sanitize(opt.ResolvedName, maxChatTitleRunes)
	if name == "" {
		return false
	}
	rawTrim := strings.TrimSpace(rawTarget)
	dispTrim := strings.TrimSpace(opt.DispatchTarget)
	resTrim := strings.TrimSpace(opt.ResolvedTarget)
	if (rawTrim != "" && strings.EqualFold(name, rawTrim)) ||
		(dispTrim != "" && strings.EqualFold(name, dispTrim)) ||
		(resTrim != "" && strings.EqualFold(name, resTrim)) {
		return false
	}
	return true
}

// OptionSupportsNativeReply reports whether opt can natively reply to replyTo in rawTarget.
func OptionSupportsNativeReply(opt assistantwire.InboxOutboundOption, rawTarget, replyTo string) bool {
	if opt.Disabled || replyTo == "" {
		return false
	}
	if opt.DispatchTarget != "" && opt.DispatchTarget != rawTarget {
		return false
	}
	if opt.Connector == "larkcli" {
		return ValidLarkReplyMessageID(replyTo)
	}
	return true
}

// FirstDisabledReason returns the first sanitized unavailable reason, preferring preferredChannel.
func FirstDisabledReason(options []assistantwire.InboxOutboundOption, preferredChannel string, sanitize func(string, int) string) string {
	for _, opt := range options {
		if opt.Disabled && opt.Connector == preferredChannel {
			if reason := sanitize(opt.UnavailableReason, 240); reason != "" {
				return reason
			}
		}
	}
	for _, opt := range options {
		if opt.Disabled {
			if reason := sanitize(opt.UnavailableReason, 240); reason != "" {
				return reason
			}
		}
	}
	return ""
}

// ToProtoSenderOptions converts prepared inbox outbound options into card SenderOptions.
func ToProtoSenderOptions(options []assistantwire.InboxOutboundOption, sanitize func(string, int) string) []proto.SenderOption {
	if len(options) == 0 {
		return nil
	}
	out := make([]proto.SenderOption, len(options))
	for i, opt := range options {
		out[i] = proto.SenderOption{
			Key:               opt.Key,
			Label:             sanitize(opt.Label, 80),
			Detail:            sanitize(opt.Detail, 160),
			Connector:         opt.Connector,
			Identity:          proto.OutboundIdentity(opt.Identity),
			ChatScope:         proto.OutboundChatScope(opt.ChatScope),
			Disabled:          opt.Disabled,
			UnavailableReason: sanitize(opt.UnavailableReason, 200),
			Hint:              sanitize(opt.Hint, 200),
		}
	}
	return out
}

// PrimaryOption selects the primary display option matching defaultSender (preferring enabled options).
func PrimaryOption(options []assistantwire.InboxOutboundOption, defaultSender proto.SenderKey) *assistantwire.InboxOutboundOption {
	if len(options) == 0 {
		return nil
	}
	if defaultSender != "" {
		for i := range options {
			if options[i].Key == defaultSender && !options[i].Disabled {
				return &options[i]
			}
		}
	}
	for i := range options {
		if !options[i].Disabled {
			return &options[i]
		}
	}
	if defaultSender != "" {
		for i := range options {
			if options[i].Key == defaultSender {
				return &options[i]
			}
		}
	}
	return &options[0]
}

// ChatTitle returns the best sanitized resolved chat title from prepared outbound options.
func ChatTitle(options []assistantwire.InboxOutboundOption, defaultSender proto.SenderKey, sanitize func(string, int) string) string {
	if defaultSender != "" {
		for _, opt := range options {
			if opt.Key == defaultSender && !opt.Disabled {
				if title := sanitize(opt.ResolvedName, maxChatTitleRunes); title != "" {
					return title
				}
				break
			}
		}
	}
	for _, opt := range options {
		if !opt.Disabled {
			if title := sanitize(opt.ResolvedName, maxChatTitleRunes); title != "" {
				return title
			}
		}
	}
	if defaultSender != "" {
		for _, opt := range options {
			if opt.Key == defaultSender {
				if title := sanitize(opt.ResolvedName, maxChatTitleRunes); title != "" {
					return title
				}
				break
			}
		}
	}
	for _, opt := range options {
		if title := sanitize(opt.ResolvedName, maxChatTitleRunes); title != "" {
			return title
		}
	}
	return ""
}

// ScopeDisplay formats the localized chat-scope label for an outbound approval card.
func ScopeDisplay(l i18n.Lang, options []assistantwire.InboxOutboundOption, defaultSender proto.SenderKey, title string, sanitize func(string, int) string) string {
	primary := PrimaryOption(options, defaultSender)
	if primary == nil {
		return ""
	}
	if detail := sanitize(primary.Detail, 160); detail != "" {
		return detail
	}
	name := sanitize(primary.ResolvedName, maxChatTitleRunes)
	if name == "" {
		name = sanitize(title, maxChatTitleRunes)
	}
	switch primary.ChatScope {
	case connectorwire.OutboundChatScopeGroup:
		if name != "" {
			return i18n.T(l, "assistant-outbound.scope_group", i18n.Args{"name": name})
		}
		return i18n.T(l, "assistant-outbound.scope_group_unnamed")
	case connectorwire.OutboundChatScopeOwnerDM:
		if name != "" {
			return i18n.T(l, "assistant-outbound.scope_owner_dm", i18n.Args{"name": name})
		}
		return i18n.T(l, "assistant-outbound.scope_owner_dm_unnamed")
	case connectorwire.OutboundChatScopeBotDM:
		if name != "" {
			return i18n.T(l, "assistant-outbound.scope_bot_dm", i18n.Args{"name": name})
		}
		return i18n.T(l, "assistant-outbound.scope_bot_dm_unnamed")
	default:
		return ""
	}
}

// SenderDisplay formats the localized sender summary line for an outbound approval card.
func SenderDisplay(l i18n.Lang, options []assistantwire.InboxOutboundOption, defaultSender proto.SenderKey, fallbackIdentity string, sanitize func(string, int) string) string {
	if len(options) == 0 {
		return i18n.T(l, "assistant-outbound."+fallbackIdentity)
	}
	if defaultSender != "" {
		for _, opt := range options {
			if opt.Key == defaultSender && !opt.Disabled {
				if label := sanitize(opt.Label, 80); label != "" {
					return label
				}
				if opt.Identity.Valid() {
					return i18n.T(l, "assistant-outbound."+string(opt.Identity))
				}
			}
		}
	}
	hasEnabledUser := false
	hasEnabledBot := false
	for _, opt := range options {
		if opt.Disabled {
			continue
		}
		if opt.Identity == connectorwire.OutboundIdentityUser {
			hasEnabledUser = true
		} else if opt.Identity == connectorwire.OutboundIdentityBot {
			hasEnabledBot = true
		}
	}
	if hasEnabledUser && !hasEnabledBot {
		return i18n.T(l, "assistant-outbound.sender_choose_user")
	}
	return i18n.T(l, "assistant-outbound.sender_choose")
}
