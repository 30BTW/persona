package larkcli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	adapter "github.com/nwverse/persona/server/internal/modules/lark/larkcli"
	"github.com/nwverse/persona/server/internal/proto"
)

const sendAsUserScope = "im:message:send_as_user"

// validLarkReplyMessageID reports whether id is a safe Lark Open Platform
// message ID ("om_...") suitable for lark-cli im +messages-reply.
func validLarkReplyMessageID(id string) bool {
	return strings.HasPrefix(id, "om_") && len(id) > 3 && adapter.ValidMessageID(id)
}

var (
	_ connectorwire.OutboundSender    = (*Connector)(nil)
	_ connectorwire.MessageChatReader = (*Connector)(nil)
)

// PrepareOutbound returns read-only sender options for Lark chats through
// lark-cli. It never performs writes and honors private/excluded chat
// visibility controls without leaking excluded chat metadata.
func (c *Connector) PrepareOutbound(ctx context.Context, req connectorwire.OutboundPrepare) (connectorwire.OutboundPrepareResult, error) {
	if req.Channel != "lark" && req.Channel != "larkcli" {
		return connectorwire.OutboundPrepareResult{Supported: false}, nil
	}
	lang := c.lang(ctx)
	target := strings.TrimSpace(req.Target)
	if !validChatID(target) {
		return connectorwire.OutboundPrepareResult{
			Supported: true,
			Options: []connectorwire.OutboundOption{{
				OptionKey:         "bot",
				Label:             i18n.T(lang, "assistant-outbound.sender_bot_label"),
				Identity:          connectorwire.OutboundIdentityBot,
				ChatScope:         connectorwire.OutboundChatScopeUnknown,
				Disabled:          true,
				UnavailableReason: i18n.T(lang, "assistant-outbound.larkcli_unsupported_target"),
			}},
		}, nil
	}
	if c == nil || c.runner == nil {
		return connectorwire.OutboundPrepareResult{
			Supported: true,
			Options: []connectorwire.OutboundOption{{
				OptionKey:         "bot",
				Label:             i18n.T(lang, "assistant-outbound.sender_bot_label"),
				Identity:          connectorwire.OutboundIdentityBot,
				ChatScope:         connectorwire.OutboundChatScopeUnknown,
				Disabled:          true,
				UnavailableReason: i18n.T(lang, "assistant-outbound.larkcli_not_installed"),
			}},
		}, nil
	}

	c.inboxMu.Lock()
	visInvalid := c.managedInboxVisibilityInvalid
	_, visExcluded := c.inboxExcludeChats[target]
	_, visManagedExcluded := c.managedInboxExcludeChats[target]
	c.inboxMu.Unlock()
	explicitlyExcluded := visInvalid || visExcluded || visManagedExcluded
	if explicitlyExcluded {
		reason := i18n.T(lang, "assistant-outbound.larkcli_chat_excluded")
		opts := []connectorwire.OutboundOption{{
			OptionKey:         "bot",
			Label:             i18n.T(lang, "assistant-outbound.sender_bot_label"),
			Identity:          connectorwire.OutboundIdentityBot,
			ChatScope:         connectorwire.OutboundChatScopeUnknown,
			Disabled:          true,
			UnavailableReason: reason,
		}}
		if connectorwire.PreferredOutboundIdentity(ctx) == connectorwire.OutboundIdentityUser {
			opts = append(opts, connectorwire.OutboundOption{
				OptionKey:         "user",
				Label:             i18n.T(lang, "assistant-outbound.sender_user_label"),
				Identity:          connectorwire.OutboundIdentityUser,
				ChatScope:         connectorwire.OutboundChatScopeUnknown,
				Disabled:          true,
				UnavailableReason: reason,
			})
		}
		return connectorwire.OutboundPrepareResult{
			Supported: true,
			Options:   opts,
		}, nil
	}

	botChat, botErr := c.runner.GetChatAs(ctx, "bot", target)
	auth, authErr := c.runner.AuthStatus(ctx)

	var (
		chatType string
		chatMode string
		chatName string
		recKind  string
	)
	if botErr == nil {
		chatType = botChat.ChatType
		chatMode = botChat.ChatMode
		chatName = strings.TrimSpace(botChat.Name)
	}
	if authErr == nil && auth.LoggedIn && !auth.Expired &&
		((chatType == "" && chatMode == "") || chatName == "") {
		rec := c.conversationChat(ctx, target)
		recKind = rec.kind
		if chatType == "" && chatMode == "" {
			switch rec.kind {
			case "dm":
				chatType = "p2p"
			case "group":
				chatType = "group"
			}
		}
		if chatName == "" {
			chatName = strings.TrimSpace(rec.name)
		}
	}

	// Re-acquire inboxMu after external CLI calls to close any TOCTOU window if
	// visibility controls changed concurrently, matching threads.go ChatTitle.
	c.inboxMu.Lock()
	excluded := c.replyChatExcludedLocked(target, chatType, chatMode)
	if !excluded && chatName == "" && (recKind == "dm" || chatType == "p2p" || chatMode == "p2p") {
		chatName = c.inboxChatTitleLocked(target)
	}
	c.inboxMu.Unlock()
	if excluded {
		chatName = ""
	}

	botScope := connectorwire.OutboundChatScopeUnknown
	userScope := connectorwire.OutboundChatScopeUnknown
	if !excluded {
		if direct, known := directChatType(chatType, chatMode); known {
			if direct {
				userScope = connectorwire.OutboundChatScopeOwnerDM
				if botErr == nil {
					botScope = connectorwire.OutboundChatScopeBotDM
				} else {
					botScope = connectorwire.OutboundChatScopeOwnerDM
				}
			} else {
				botScope = connectorwire.OutboundChatScopeGroup
				userScope = connectorwire.OutboundChatScopeGroup
			}
		}
	}

	botOpt := connectorwire.OutboundOption{
		OptionKey:      "bot",
		Label:          i18n.T(lang, "assistant-outbound.sender_bot_label"),
		Detail:         outboundScopeDetail(lang, botScope, chatName),
		Identity:       connectorwire.OutboundIdentityBot,
		ChatScope:      botScope,
		ResolvedTarget: target,
		ResolvedName:   chatName,
	}
	if botErr != nil {
		botOpt.Disabled = true
		botOpt.UnavailableReason = outboundBotUnavailableReason(lang, botErr, botScope)
	}
	options := []connectorwire.OutboundOption{botOpt}

	hasSendAsUser := authErr == nil && auth.LoggedIn && !auth.Expired && slices.Contains(auth.GrantedScopes, sendAsUserScope)
	defaultIsUser := connectorwire.PreferredOutboundIdentity(ctx) == connectorwire.OutboundIdentityUser
	if hasSendAsUser || defaultIsUser {
		userLabel := i18n.T(lang, "assistant-outbound.sender_user_label")
		if authErr == nil {
			if name := strings.TrimSpace(auth.UserName); name != "" {
				userLabel = i18n.T(lang, "assistant-outbound.sender_user_label_named", i18n.Args{"name": name})
			}
		}
		userOpt := connectorwire.OutboundOption{
			OptionKey:      "user",
			Label:          userLabel,
			Detail:         outboundScopeDetail(lang, userScope, chatName),
			Identity:       connectorwire.OutboundIdentityUser,
			ChatScope:      userScope,
			ResolvedTarget: target,
			ResolvedName:   chatName,
		}
		switch {
		case authErr != nil:
			userOpt.Disabled = true
			userOpt.UnavailableReason = outboundUserUnavailableReason(lang, authErr)
		case !auth.LoggedIn || auth.Expired:
			userOpt.Disabled = true
			userOpt.UnavailableReason = i18n.T(lang, "assistant-outbound.larkcli_not_signed_in")
		case !slices.Contains(auth.GrantedScopes, sendAsUserScope):
			userOpt.Disabled = true
			userOpt.UnavailableReason = i18n.T(lang, "assistant-outbound.larkcli_missing_send_as_user")
		}
		options = append(options, userOpt)
	}

	if excluded {
		reason := i18n.T(lang, "assistant-outbound.larkcli_chat_excluded")
		for i := range options {
			options[i].Disabled = true
			options[i].UnavailableReason = reason
			options[i].Hint = ""
		}
		return connectorwire.OutboundPrepareResult{
			Supported: true,
			Options:   options,
		}, nil
	}

	replyTo := strings.TrimSpace(req.ReplyTo)
	replyPreview := ""
	if (replyTo != "" || req.ReplyInThread) && !validLarkReplyMessageID(replyTo) {
		if req.ReplyInThread {
			// Fail closed: never allow posting a top-level message when a
			// reply inside an unaddressable cross-channel thread was requested.
			reason := i18n.T(lang, "assistant-outbound.larkcli_cross_channel_thread_unsupported")
			for i := range options {
				if !options[i].Disabled {
					options[i].Disabled = true
					options[i].UnavailableReason = reason
				}
			}
		} else {
			// Plain quote-reply across channels: allow sending as a new chat
			// message with an explicit hint on selectable options.
			hint := i18n.T(lang, "assistant-outbound.larkcli_cross_channel_reply_as_new")
			for i := range options {
				if !options[i].Disabled {
					options[i].Hint = hint
				}
			}
		}
	} else if replyTo != "" {
		confirmedSameChat := false
		enabledRemaining := false
		for i := range options {
			if options[i].Disabled {
				continue
			}
			if confirmedSameChat {
				enabledRemaining = true
				continue
			}
			preview, confirmed, failRes := c.verifyAndPreviewReplyTarget(ctx, lang, options[i].OptionKey, target, replyTo)
			if failRes != nil {
				options[i].Disabled = true
				options[i].UnavailableReason = failRes.Reason
				options[i].Hint = ""
				continue
			}
			enabledRemaining = true
			if confirmed {
				confirmedSameChat = true
				if preview != "" {
					replyPreview = preview
				}
			}
		}
		if !enabledRemaining {
			replyPreview = ""
		}
	}

	if degraded := larkCLIDegradedMentionLabels(req.Mentions); len(degraded) > 0 {
		mentionHint := i18n.T(lang, "assistant-outbound.larkcli_mentions_plain_text", i18n.Args{
			"mentions": formatLarkCLIMentionHintList(degraded),
		})
		for i := range options {
			if !options[i].Disabled {
				options[i].Hint = appendLarkCLIHint(options[i].Hint, mentionHint)
			}
		}
	}

	return connectorwire.OutboundPrepareResult{
		Supported:    true,
		Options:      options,
		ReplyPreview: replyPreview,
	}, nil
}

// SendOutbound delivers one approved message through lark-cli strictly as the
// chosen option's identity ("bot" or "user"). It never falls back to another
// identity on failure.
func (c *Connector) SendOutbound(ctx context.Context, req connectorwire.OutboundSend) (connectorwire.OutboundSendResult, error) {
	lang := c.lang(ctx)
	if req.Channel != "lark" && req.Channel != "larkcli" {
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_unavailable"),
		}, nil
	}
	identity := req.OptionKey
	if identity != "bot" && identity != "user" {
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  "unsupported lark-cli sender option",
		}, nil
	}
	target := strings.TrimSpace(req.Target)
	if !validChatID(target) {
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_unsupported_target"),
		}, nil
	}
	requestKey := strings.TrimSpace(req.RequestKey)
	if strings.TrimSpace(req.Text) == "" || requestKey == "" {
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  "outbound send requires non-empty text and request_key",
		}, nil
	}
	replyTo := strings.TrimSpace(req.ReplyTo)
	useReply := false
	if replyTo != "" || req.ReplyInThread {
		if validLarkReplyMessageID(replyTo) {
			useReply = true
		} else if req.ReplyInThread {
			return connectorwire.OutboundSendResult{
				Outcome: connectorwire.OutboundOutcomeRefused,
				Reason:  i18n.T(lang, "assistant-outbound.larkcli_cross_channel_thread_unsupported"),
			}, nil
		}
	}
	if c == nil || c.runner == nil {
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnavailable,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_not_installed"),
		}, nil
	}
	if c.outboundChatExcluded(ctx, identity, target) {
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_chat_excluded"),
		}, nil
	}
	if useReply {
		if failRes := c.verifyReplyTarget(ctx, lang, identity, target, replyTo); failRes != nil {
			return *failRes, nil
		}
	}

	var (
		raw json.RawMessage
		err error
	)
	if useReply {
		raw, err = c.runner.ReplyTextAs(ctx, identity, replyTo, req.Text, requestKey, req.ReplyInThread)
	} else {
		raw, err = c.runner.SendTextAs(ctx, identity, target, req.Text, requestKey)
	}
	if err != nil {
		return mapOutboundSendError(lang, err), nil
	}
	ref := proto.CleanMessageRef(adapter.SentMessageID(raw))
	if useReply && ref == replyTo {
		// Never record the parent message id as the newly created reply's ref.
		ref = ""
	}
	return connectorwire.OutboundSendResult{
		Outcome:      connectorwire.OutboundOutcomeSent,
		MessageRef:   ref,
		RecallAction: recallActionMessageSend,
		Target: map[string]string{
			"chat":     target,
			"identity": identity,
		},
	}, nil
}

func (c *Connector) outboundChatExcluded(ctx context.Context, identity, target string) bool {
	c.inboxMu.Lock()
	invalid := c.managedInboxVisibilityInvalid
	_, listed := c.inboxExcludeChats[target]
	_, managedListed := c.managedInboxExcludeChats[target]
	allDirect := c.inboxExcludeDirectChats || c.managedInboxExcludeDirectChats
	c.inboxMu.Unlock()
	if invalid || listed || managedListed {
		return true
	}
	if !allDirect {
		return false
	}
	if c.runner == nil {
		return true
	}
	chat, err := c.runner.GetChatAs(ctx, identity, target)
	if err != nil && identity != "user" {
		chat, err = c.runner.GetChat(ctx, target)
	}
	if err != nil {
		return true
	}
	// Re-acquire inboxMu after external CLI calls to close any TOCTOU window
	// if visibility controls changed concurrently.
	c.inboxMu.Lock()
	defer c.inboxMu.Unlock()
	return c.replyChatExcludedLocked(target, chat.ChatType, chat.ChatMode)
}

func (c *Connector) knownReplyMessageChat(replyTo string) (chatID string, excluded bool, ok bool) {
	c.inboxMu.Lock()
	defer c.inboxMu.Unlock()
	var (
		matchedChat string
		matched     bool
	)
	for thread, thing := range c.inboxThings {
		if strings.TrimSpace(thing.Last) != replyTo {
			continue
		}
		cid, valid := chatIDFromThread(thread)
		if !valid || cid == "" {
			return "", true, true
		}
		_, listed := c.inboxExcludeChats[cid]
		_, managedListed := c.managedInboxExcludeChats[cid]
		if c.managedInboxVisibilityInvalid || listed || managedListed || c.replyThingExcludedLocked(thing) {
			return "", true, true
		}
		if matched && matchedChat != cid {
			return "", true, true
		}
		matchedChat = cid
		matched = true
	}
	if !matched {
		return "", false, false
	}
	return matchedChat, false, true
}

// MessageChat resolves the owning chat_id of a Lark message ID ("om_...") under
// an explicit identity ("bot" or "user"). Unlike PrepareOutbound's manual-card
// fallback, it is strictly fail-closed: missing scopes without a readable
// fallback, missing messages, invalid IDs, visibility-excluded chats (including
// DirectChats exclusions), and lookup errors never succeed.
func (c *Connector) MessageChat(ctx context.Context, identity, messageID string) (string, bool, error) {
	if identity != "bot" && identity != "user" {
		return "", false, adapter.ErrInvalidIdentity
	}
	messageID = strings.TrimSpace(messageID)
	if !validLarkReplyMessageID(messageID) {
		return "", false, adapter.ErrInvalidMessageID
	}
	if c == nil || c.runner == nil {
		return "", false, &adapter.Error{Kind: adapter.KindNotInstalled}
	}
	if knownChat, excluded, ok := c.knownReplyMessageChat(messageID); ok {
		if excluded || !validChatID(knownChat) {
			return "", false, nil
		}
		return knownChat, true, nil
	}
	lookupIdentity := identity
	chatID, found, err := c.runner.MessageChatIDAs(ctx, identity, messageID)
	if err != nil {
		if identity == "bot" && errors.Is(err, adapter.ErrMessageReadScopeMissing) {
			lookupIdentity = "user"
			chatID, found, err = c.runner.MessageChatIDAs(ctx, "user", messageID)
		}
		if err != nil {
			return "", false, err
		}
	}
	chatID = strings.TrimSpace(chatID)
	if !found || !validChatID(chatID) {
		return "", false, nil
	}
	if c.outboundChatExcluded(ctx, lookupIdentity, chatID) {
		return "", false, nil
	}
	return chatID, true, nil
}

func (c *Connector) knownReplyMessage(replyTo string) (chatID, preview string, ok bool) {
	c.inboxMu.Lock()
	defer c.inboxMu.Unlock()
	for thread, thing := range c.inboxThings {
		if strings.TrimSpace(thing.Last) != replyTo {
			continue
		}
		if cid, valid := chatIDFromThread(thread); valid && cid != "" {
			if c.replyThingExcludedLocked(thing) {
				return cid, "", true
			}
			return cid, formatLarkReplyPreviewText(thing.Sender, thing.Preview), true
		}
	}
	return "", "", false
}

func formatLarkReplyPreviewText(sender, body string) string {
	body = strings.Join(strings.Fields(strings.TrimSpace(body)), " ")
	if body == "" {
		return ""
	}
	sender = strings.Join(strings.Fields(strings.TrimSpace(sender)), " ")
	out := body
	if sender != "" {
		out = sender + ": " + body
	}
	runes := []rune(out)
	if len(runes) > 160 {
		return string(runes[:160]) + "…"
	}
	return out
}

func formatLarkMessagePreview(msg adapter.Message) string {
	if msg.Deleted || len(msg.Content) == 0 {
		return ""
	}
	text := strings.TrimSpace(conversationText(msg.Content))
	if text == "" {
		return ""
	}
	// Do not surface raw opaque JSON payloads from non-text message types.
	if strings.HasPrefix(text, "{") && strings.HasSuffix(text, "}") && msg.MsgType != "" && msg.MsgType != "text" {
		return ""
	}
	return formatLarkReplyPreviewText(msg.Sender.Name, text)
}

// verifyReplyTarget verifies that replyTo belongs to target via in-memory
// inboxThings or read-only `im +messages-mget` before invoking ReplyTextAs.
func (c *Connector) verifyReplyTarget(ctx context.Context, lang i18n.Lang, identity, target, replyTo string) *connectorwire.OutboundSendResult {
	_, _, failRes := c.verifyAndPreviewReplyTarget(ctx, lang, identity, target, replyTo)
	return failRes
}

// verifyAndPreviewReplyTarget verifies that replyTo belongs to target via
// in-memory inboxThings or read-only `im +messages-mget`, returning a concise
// preview when verified.
//
// Fail-closed rules:
//   - Cross-chat mismatches, missing messages, pure forbidden/permission_denied
//     responses, and unclassified errors always fail closed (zero writes).
//   - For identity == "user", auth/login/expired/missing-scope errors always
//     fail closed (never fail open).
//   - Only for identity == "bot", when bot lookup specifically fails with
//     adapter.ErrMessageReadScopeMissing AND the fallback user lookup also lacks
//     user read capability (KindNotLoggedIn, KindExpired, KindUnsupportedVersion,
//     or ErrMessageReadScopeMissing), may a bot-only setup proceed once target
//     itself has passed chat-ID and visibility checks (confirmedSameChat=false).
func (c *Connector) verifyAndPreviewReplyTarget(ctx context.Context, lang i18n.Lang, identity, target, replyTo string) (preview string, confirmedSameChat bool, failRes *connectorwire.OutboundSendResult) {
	refuse := func(reason string) (string, bool, *connectorwire.OutboundSendResult) {
		return "", false, &connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  reason,
		}
	}
	unavailable := func(reason string) (string, bool, *connectorwire.OutboundSendResult) {
		return "", false, &connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnavailable,
			Reason:  reason,
		}
	}

	if knownChat, knownPreview, ok := c.knownReplyMessage(replyTo); ok {
		if knownChat != target {
			return refuse(i18n.T(lang, "assistant-outbound.larkcli_reply_target_mismatch"))
		}
		return knownPreview, true, nil
	}

	msg, found, err := c.runner.MessageAs(ctx, identity, replyTo)
	if err != nil {
		if identity == "bot" && errors.Is(err, adapter.ErrMessageReadScopeMissing) {
			userMsg, userFound, userErr := c.runner.MessageAs(ctx, "user", replyTo)
			if userErr == nil {
				if !userFound || userMsg.ChatID != target {
					return refuse(i18n.T(lang, "assistant-outbound.larkcli_reply_target_mismatch"))
				}
				return formatLarkMessagePreview(userMsg), true, nil
			}
			if errors.Is(userErr, adapter.ErrMessageReadScopeMissing) ||
				adapter.KindOf(userErr) == adapter.KindNotLoggedIn ||
				adapter.KindOf(userErr) == adapter.KindExpired ||
				adapter.KindOf(userErr) == adapter.KindUnsupportedVersion {
				return "", false, nil
			}
			err = userErr
		}
		switch adapter.KindOf(err) {
		case adapter.KindNotInstalled, adapter.KindUnsupportedVersion:
			return unavailable(i18n.T(lang, "assistant-outbound.larkcli_not_installed"))
		case adapter.KindNotLoggedIn, adapter.KindExpired:
			return unavailable(i18n.T(lang, "assistant-outbound.larkcli_not_signed_in"))
		case adapter.KindRateLimited:
			return unavailable(i18n.T(lang, "assistant-outbound.larkcli_unavailable"))
		case adapter.KindBotNotInChat:
			return refuse(i18n.T(lang, "assistant-outbound.bot_not_in_chat"))
		case adapter.KindMissingPermission:
			return refuse(i18n.T(lang, "assistant-outbound.larkcli_missing_permission"))
		default:
			return refuse(i18n.T(lang, "assistant-outbound.larkcli_reply_target_mismatch"))
		}
	}
	if !found || msg.ChatID != target {
		return refuse(i18n.T(lang, "assistant-outbound.larkcli_reply_target_mismatch"))
	}
	return formatLarkMessagePreview(msg), true, nil
}

func (c *Connector) inboxChatTitleLocked(chatID string) string {
	prefix := "larkcli:chat:" + chatID
	if thing, ok := c.inboxThings[prefix]; ok && !c.replyThingExcludedLocked(thing) {
		if title := strings.TrimSpace(thing.Title); title != "" && title != chatID {
			return title
		}
	}
	var (
		bestTitle  string
		bestAt     time.Time
		bestThread string
	)
	for thread, thing := range c.inboxThings {
		if !strings.HasPrefix(thread, prefix+":thread:") || c.replyThingExcludedLocked(thing) {
			continue
		}
		title := strings.TrimSpace(thing.Title)
		if title == "" || title == chatID {
			continue
		}
		if bestTitle == "" || thing.At.After(bestAt) || (thing.At.Equal(bestAt) && thread < bestThread) {
			bestTitle, bestAt, bestThread = title, thing.At, thread
		}
	}
	return bestTitle
}

func outboundScopeDetail(lang i18n.Lang, scope connectorwire.OutboundChatScope, name string) string {
	switch scope {
	case connectorwire.OutboundChatScopeGroup:
		if name != "" {
			return i18n.T(lang, "assistant-outbound.scope_group", i18n.Args{"name": name})
		}
		return i18n.T(lang, "assistant-outbound.scope_group_unnamed")
	case connectorwire.OutboundChatScopeOwnerDM:
		if name != "" {
			return i18n.T(lang, "assistant-outbound.scope_owner_dm", i18n.Args{"name": name})
		}
		return i18n.T(lang, "assistant-outbound.scope_owner_dm_unnamed")
	case connectorwire.OutboundChatScopeBotDM:
		if name != "" {
			return i18n.T(lang, "assistant-outbound.scope_bot_dm", i18n.Args{"name": name})
		}
		return i18n.T(lang, "assistant-outbound.scope_bot_dm_unnamed")
	default:
		return ""
	}
}

func outboundBotUnavailableReason(lang i18n.Lang, err error, scope connectorwire.OutboundChatScope) string {
	switch adapter.KindOf(err) {
	case adapter.KindBotNotInChat:
		if scope == connectorwire.OutboundChatScopeOwnerDM {
			return i18n.T(lang, "assistant-outbound.bot_not_in_dm")
		}
		return i18n.T(lang, "assistant-outbound.bot_not_in_chat")
	case adapter.KindNotInstalled, adapter.KindUnsupportedVersion:
		return i18n.T(lang, "assistant-outbound.larkcli_not_installed")
	case adapter.KindMissingPermission:
		return i18n.T(lang, "assistant-outbound.larkcli_missing_permission")
	case adapter.KindNotLoggedIn, adapter.KindExpired:
		return i18n.T(lang, "assistant-outbound.larkcli_not_signed_in")
	default:
		return i18n.T(lang, "assistant-outbound.larkcli_unavailable")
	}
}

func outboundUserUnavailableReason(lang i18n.Lang, err error) string {
	switch adapter.KindOf(err) {
	case adapter.KindNotInstalled, adapter.KindUnsupportedVersion:
		return i18n.T(lang, "assistant-outbound.larkcli_not_installed")
	case adapter.KindNotLoggedIn, adapter.KindExpired:
		return i18n.T(lang, "assistant-outbound.larkcli_not_signed_in")
	case adapter.KindMissingPermission:
		return i18n.T(lang, "assistant-outbound.larkcli_missing_permission")
	default:
		return i18n.T(lang, "assistant-outbound.larkcli_unavailable")
	}
}

func mapOutboundSendError(lang i18n.Lang, err error) connectorwire.OutboundSendResult {
	switch adapter.KindOf(err) {
	case adapter.KindNotInstalled, adapter.KindUnsupportedVersion:
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnavailable,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_not_installed"),
		}
	case adapter.KindNotLoggedIn, adapter.KindExpired:
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnavailable,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_not_signed_in"),
		}
	case adapter.KindRateLimited:
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnavailable,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_unavailable"),
		}
	case adapter.KindBotNotInChat:
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  i18n.T(lang, "assistant-outbound.bot_not_in_chat"),
		}
	case adapter.KindMissingPermission:
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeRefused,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_missing_permission"),
		}
	case adapter.KindTimeout:
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnknown,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_unavailable"),
		}
	default:
		return connectorwire.OutboundSendResult{
			Outcome: connectorwire.OutboundOutcomeUnknown,
			Reason:  i18n.T(lang, "assistant-outbound.larkcli_unavailable"),
		}
	}
}

// isLarkCLIAtTagRef reports whether ref can be rendered natively as a lark-cli
// <at user_id="..."> XML tag ("all" or an Open Platform "ou_..." open_id).
// Pure numeric user IDs, whitespace-padded refs, and other non-open_id refs
// cannot be emitted as <at> tags and degrade to plain text on lark-cli.
func isLarkCLIAtTagRef(ref string) bool {
	if ref == "" || strings.TrimSpace(ref) != ref || len(ref) > 128 {
		return false
	}
	if strings.EqualFold(ref, "all") {
		return true
	}
	if !strings.HasPrefix(ref, "ou_") || len(ref) < 4 {
		return false
	}
	for _, ch := range ref[3:] {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_' || ch == '-') {
			return false
		}
	}
	return true
}

func sanitizeLarkCLIMentionLabel(raw string) string {
	var b strings.Builder
	for _, r := range raw {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || r == 0x2028 || r == 0x2029 || unicode.Is(unicode.Cf, r) {
			b.WriteByte(' ')
			continue
		}
		b.WriteRune(r)
	}
	clean := strings.Join(strings.Fields(b.String()), " ")
	runes := []rune(clean)
	if len(runes) > 80 {
		return string(runes[:80]) + "…"
	}
	return clean
}

func larkCLIDegradedMentionLabels(mentions []connectorwire.OutboundMention) []string {
	if len(mentions) == 0 {
		return nil
	}
	seen := make(map[string]struct{}, len(mentions))
	var out []string
	for _, m := range mentions {
		if isLarkCLIAtTagRef(m.Ref) {
			continue
		}
		name := sanitizeLarkCLIMentionLabel(m.Name)
		if name == "" {
			name = sanitizeLarkCLIMentionLabel(m.Ref)
		}
		if name == "" {
			continue
		}
		label := "@" + strings.TrimPrefix(name, "@")
		if _, dup := seen[label]; dup {
			continue
		}
		seen[label] = struct{}{}
		out = append(out, label)
	}
	return out
}

func formatLarkCLIMentionHintList(labels []string) string {
	const maxListed = 4
	if len(labels) <= maxListed {
		return strings.Join(labels, ", ")
	}
	return strings.Join(labels[:3], ", ") + fmt.Sprintf(" +%d", len(labels)-3)
}

func appendLarkCLIHint(existing, addition string) string {
	existing = strings.TrimSpace(existing)
	addition = strings.TrimSpace(addition)
	if addition == "" {
		return existing
	}
	if existing == "" {
		return addition
	}
	if strings.Contains(existing, addition) {
		return existing
	}
	return existing + " " + addition
}
