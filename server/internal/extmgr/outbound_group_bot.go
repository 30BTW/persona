package extmgr

import (
	"context"

	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/botport"
	"github.com/nwverse/persona/server/internal/capabilitywire"
	"github.com/nwverse/persona/server/internal/cliwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/extmgr/botguard"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

// The paired sender shares the original route. An enabled owner always
// takes precedence, including when it has no usable options.
func (h *Manager) offerGroupBot(p assistantwire.InboxOutboundPrepareParams, filter string) bool {
	return p.IncludeGroupBot && (filter == "" || filter == cliwire.ConnectorID) &&
		outboundvoice.GroupBotRequest(p.Channel, p.Target, p.SourceAccount, p.ReplyTo, p.ReplyInThread) &&
		(h.connectorOf(cliwire.ConnectorID) == nil || !h.connectors.Enabled(cliwire.ConnectorID))
}

// groupOwner verifies the registered implementation, including its active
// process. A connector cannot make itself the successor by declaring an id.
func (h *Manager) groupOwner(ctx context.Context, c connector.Connector) capabilitywire.Tenure {
	rule := h.successorRule()
	held, err := rule.Holder(ctx, h.store, "channel")
	if err != nil {
		return capabilitywire.Tenure{}
	}
	proxy := c != nil && c.Manifest().Proxy
	if held.Owner == capabilitywire.OwnerBuiltin && !proxy {
		return held
	}
	id, ok := rule.IDFor("channel")
	if !ok || h.extensions == nil || !rule.MayRegister("channel", id, string(held.Extension), held, h.extensions.reg) {
		return capabilitywire.Tenure{}
	}
	hp := h.extensions.runtimeAt(string(held.Extension))
	if hp == nil || hp.proc == nil || hp.botOwner.Generation(hp.proc.Run()) != held.Generation || proxy && h.extensions.ownerOf(c) != hp {
		return capabilitywire.Tenure{}
	}
	return held
}

func (h *Manager) groupBotSnapshot(chat string, held capabilitywire.Tenure) (botport.Client, string) {
	if held.Generation == 0 || h.connectors.Get(cliwire.ConnectorID) != nil && h.connectors.Enabled(cliwire.ConnectorID) || h.cfg == nil || !botport.Available(h.modules()) || h.drQuarantined() ||
		outboundvoice.TargetExcludedByVisibility(h.cfg.Inbox.Visibility, cliwire.ConnectorID, "lark", chat, chat, chat, connectorwire.OutboundChatScopeGroup) {
		return nil, ""
	}
	b := &h.bots
	b.mu.Lock()
	defer b.mu.Unlock()
	s := b.set
	if !b.loaded || b.owner != held || !s.Enabled || b.base == nil || b.base.Err() != nil || h.isMember() || s.Owner == nil || s.Owner.OpenID == "" || s.Owner.At.IsZero() ||
		s.Owner.ChatID == chat || !botChatAllowed(s, chat) || s.groupChatBlocked(chat) {
		return nil, ""
	}
	app, secret, domain, _, err := h.botCredentialsLocked()
	if err != nil || app == "" {
		return nil, ""
	}
	api := h.botClientLocked(app, secret, domain)
	return api, botguard.GroupBinding(api, s.Owner.OpenID, s.Owner.At, chat)
}

// Recheck authorization after the last platform read. A new tenure can
// retain the same app and pairing but cannot finish this attempt.
func (h *Manager) verifiedGroupBot(ctx context.Context, chat, reply, expected string) (botport.Client, string) {
	ctx, cancel := context.WithTimeout(ctx, outboundPrepareTimeout)
	defer cancel()
	held := h.groupOwner(ctx, nil)
	api, key := h.groupBotSnapshot(chat, held)
	if api == nil || expected != "" && expected != key || !botguard.GroupMember(ctx, api, chat, reply) {
		return nil, ""
	}
	_, binding := h.groupBotSnapshot(chat, held)
	if key != binding || h.groupOwner(ctx, nil) != held || ctx.Err() != nil {
		return nil, ""
	}
	if expected != "" && !outboundvoice.AllowsDispatch(ctx, cliwire.ConnectorID, key, func(before capabilitywire.Tenure) bool { return before == held }) {
		return nil, ""
	}
	return api, key
}

func (h *Manager) prepareGroupBot(ctx context.Context, p assistantwire.InboxOutboundPrepareParams) []assistantwire.InboxOutboundOption {
	_, key := h.verifiedGroupBot(ctx, p.Target, p.ReplyTo, "")
	if key == "" {
		return nil
	}
	return []assistantwire.InboxOutboundOption{{
		Key: proto.SenderKey(cliwire.ConnectorID + ":" + key), Connector: cliwire.ConnectorID, OptionKey: key,
		Label:    i18n.T(i18n.From(ctx), "assistant-outbound.bot"),
		Identity: connectorwire.OutboundIdentityBot, ChatScope: connectorwire.OutboundChatScopeGroup,
		DispatchTarget: p.Target, ResolvedTarget: p.Target, InlineTags: true,
	}}
}

func (h *Manager) sendGroupBot(ctx context.Context, p assistantwire.InboxOutboundSendParams) assistantwire.InboxOutboundSendResult {
	// Unavailable is reserved for a proven pre-transport refusal. Once Send
	// or Reply is invoked, an ambiguous receipt must never permit a fallback.
	unavailable := assistantwire.InboxOutboundSendResult{Outcome: connectorwire.OutboundOutcomeUnavailable}
	if p.Connector != cliwire.ConnectorID || !outboundvoice.GroupBotRequest(p.Channel, p.Target, "", p.ReplyTo, p.ReplyInThread) ||
		p.AccountScope != "default" || p.ChatScope != connectorwire.OutboundChatScopeGroup || p.ResolvedTarget != p.Target ||
		p.RequestKey == "" || callerKey(p.RequestKey, feishuMaxUUID) != p.RequestKey {
		return unavailable
	}
	ctx, cancel := context.WithTimeout(ctx, outboundSendTimeout)
	defer cancel()
	api, _ := h.verifiedGroupBot(ctx, p.Target, p.ReplyTo, p.OptionKey)
	if api == nil {
		return unavailable
	}
	return botguard.SendGroup(ctx, api, p)
}
