package assistant

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

func (s *Service) toolAgentCommunication(ctx context.Context, machine, session string, raw json.RawMessage) (string, error) {
	var in struct {
		Action          string                 `json:"action"`
		AuthorizationID string                 `json:"authorization_id"`
		Target          string                 `json:"target"`
		Text            string                 `json:"text"`
		Key             string                 `json:"idempotency_key"`
		Mentions        []outboundtext.Mention `json:"mentions,omitempty"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return "", err
	}
	if _, guest, err := s.guestOf(ctx, machine, session); err != nil || guest {
		return "", errors.New("communication grants are unavailable to guests")
	}
	if s.OutboundSendBlocked(ctx, machine, session) {
		return "", errors.New("this conversation cannot use communication grants")
	}
	sender := messageSendPortFor(s).Sender
	if in.Action == "list" {
		return sender.ListDelegated(ctx, machine, session)
	}
	if in.Action != "send" && in.Action != "read" {
		return "", errors.New("action must be list, send or read")
	}
	if !outboundvoice.ValidOutboundTarget(in.Target) {
		return "", errors.New("an exact recipient is required")
	}
	g, err := sender.LookupDelegated(ctx, machine, session, in.AuthorizationID, in.Target)
	if err != nil {
		return "", err
	}
	if in.Action == "read" {
		// Newest page only, no cursor/history or arbitrary connector action is exposed.
		var page connectorwire.ThreadPage
		err := s.AppCall(ctx, assistantwire.AppInbox, assistantwire.InboxThreadPage,
			assistantwire.InboxThreadPageParams{Source: g.Messages.Channel, Thread: in.Target}, &page)
		if err != nil {
			return "", err
		}
		if page.Chat.ID != in.Target || (page.Chat.Kind != "dm" && !(page.Chat.Kind == "group" && g.Messages.Delegation.AllowGroups)) {
			return "", errors.New("read destination is outside the communication grant")
		}
		return sender.ReadDelegated(ctx, machine, session, in.AuthorizationID, in.Target, g.Messages.Channel, page)
	}
	if strings.TrimSpace(in.Key) == "" || len(in.Key) > 200 {
		return "", errors.New("a stable idempotency_key is required")
	}
	prepared, err := outboundtext.Prepare(in.Text, in.Mentions)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(prepared.WireText) == "" || len(prepared.WireText) > outboundtext.MaxMessageBytes || utf8.RuneCountInString(prepared.WireText) > 4000 || strings.ContainsRune(prepared.WireText, 0) {
		return "", errors.New("delegated message text must contain 1–4000 characters and at most 16000 bytes")
	}
	for _, m := range prepared.Bindings {
		if m.IsAll && !g.Messages.Delegation.AllowEveryone {
			return "", errors.New("communication grant does not allow everyone mentions")
		}
	}
	if s.outboundPrivacyNeedsOwner(ctx, prepared.WireText) {
		return "", errors.New("message needs separate privacy approval; communication grant cannot bypass it")
	}
	prep, err := s.prepareOutboundRequest(ctx, assistantwire.InboxOutboundPrepareParams{Channel: g.Messages.Channel, Target: in.Target, Text: prepared.EditableText, Mentions: outboundtext.PreparedMentions(prepared.Bindings), DefaultIdentity: connectorwire.OutboundIdentity(g.Messages.Identity)})
	if err != nil {
		return "", err
	}
	cfg, err := s.inboxConfigFresh(ctx)
	if err != nil {
		return "", err
	}
	if outboundvoice.AnyAliasExcludedByChats(cfg.Visibility, g.Messages.Channel, in.Target, prep.CanonicalTargets, prep.Options) {
		return "", errors.New("recipient excluded by visibility settings")
	}
	var chosen *assistantwire.InboxOutboundOption
	for i := range prep.Options {
		opt := &prep.Options[i]
		if opt.Disabled || outboundvoice.IsBotInviteOption(*opt) || string(opt.Identity) != g.Messages.Identity {
			continue
		}
		// Never authorize a connector redirect or an unclassified destination.
		if opt.DispatchTarget != "" && opt.DispatchTarget != in.Target {
			continue
		}
		resolvedTarget := strings.TrimSpace(opt.ResolvedTarget)
		if resolvedTarget != "" && resolvedTarget != in.Target {
			// A recipient may be a person's user id rather than a conversation id.
			// Only accept the unique canonical target reported by this prepare call;
			// visibility and the final transport check still use both identifiers.
			if opt.ChatScope != connectorwire.OutboundChatScopeOwnerDM || len(prep.CanonicalTargets) != 1 || prep.CanonicalTargets[0] != resolvedTarget {
				continue
			}
		}
		switch opt.ChatScope {
		case connectorwire.OutboundChatScopeGroup:
			if !g.Messages.Delegation.AllowGroups {
				continue
			}
		case connectorwire.OutboundChatScopeOwnerDM, connectorwire.OutboundChatScopeBotDM:
		default:
			continue
		}
		if outboundvoice.TargetExcludedByVisibility(cfg.Visibility, g.Messages.Channel, opt.Connector, in.Target, opt.DispatchTarget, opt.ResolvedTarget, opt.ChatScope) {
			continue
		}
		if chosen != nil {
			return "", errors.New("communication sender is ambiguous")
		}
		chosen = opt
	}
	if chosen == nil {
		return "", errors.New("no verified sender within the communication grant (group permission or identity unavailable)")
	}
	a := approvaldurable.OutboundApproval{
		ID: g.ID, EventID: outboundvoice.NewOutboundEventID(), Kind: "agent_communication",
		Scenario: g.Messages.Delegation.Topic, Identity: g.Messages.Identity, Machine: machine, Session: session,
		Todo: g.Messages.Delegation.TodoID, SelectedSender: string(chosen.Key), Recipient: in.Target,
	}
	sendID := "agent-communication:" + namedClientID(machine+"\n"+session+"\n"+in.Key)
	already, err := sender.SendPreparedOutbound(ctx, chosen, g.Messages.Channel, in.Target, prepared.WireText, prepared.WireText, sendID, outboundtext.PreparedMentions(prepared.Bindings), "", false, a)
	if err != nil {
		return "", err
	}
	b, err := json.Marshal(map[string]bool{"sent": !already, "already_delivered": already})
	return string(b), err
}

func (s *Service) CommunicationTask(ctx context.Context, id string) (found, done, cancelled bool, err error) {
	t, found, err := s.todo(ctx, id)
	if err != nil || !found {
		return found, false, false, err
	}
	return true, t.DoneAt != nil, t.CancelledAt != nil, nil
}

func (s *Service) AttachedTask(machine, session string) (string, bool) {
	t, ok := s.todos.activeTodo([2]string{machine, session})
	if !ok {
		return "", false
	}
	return t.ID, true
}
