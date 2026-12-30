// Package standing owns long-lived authorization records and serialized operations.
//
//persona:layer application
package standing

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/approvaldurable"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/platform"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

// Policy is the outbound policy facts consulted inside send windows.
type Policy interface {
	OutboundSendBlocked(ctx context.Context, machine, session string) bool
	InboxConfigFresh(ctx context.Context) (assistantwire.InboxConfig, error)
}

// Transport performs the connector call and builds the audit request.
type Transport interface {
	ConnectorReply(ctx context.Context, source string, reply connector.InboxReply, sendID string) (bool, error)
	OutboundAudit(ctx context.Context, source, target, text, sendID string, a approvaldurable.OutboundApproval) (*approvaldurable.Component, approvaldurable.AuditedSendRequest)
}

// Suggestion confirms an already persisted inbox suggestion through the real root action.
type Suggestion interface {
	ConfirmAutomatic(ctx context.Context, id string, version int) error
}

// Composite consumes a one-shot composite grant.
type Composite interface {
	ConsumeComposite(machine, session, channel, identity, target, payloadHash string, send *approvaldurable.OutboundApproval) bool
}

// Sender binds one book to the narrow transport and policy capabilities used by outbound sends.
type Sender struct {
	base        platform.Base
	book        *Book
	tasks       CommunicationFacts
	policy      Policy
	transport   Transport
	refused     error
	unavailable error
}

// NewSender constructs a sender without reading the database or initializing durable approval components.
func NewSender(b *Book, p platform.Base, tasks CommunicationFacts, policy Policy, transport Transport, refused, unavailable error) Sender {
	return Sender{base: p, book: b, tasks: tasks, policy: policy, transport: transport, refused: refused, unavailable: unavailable}
}

func (s Sender) communicationGrant(ctx context.Context, machine, session, id, target string, now time.Time) (*StandingAuthorization, error) {
	return communicationGrant(ctx, s.base, s.tasks, machine, session, id, target, now)
}

// ListDelegated lists the delegated grants currently valid for an Agent session.
func (s Sender) ListDelegated(ctx context.Context, machine, session string) (string, error) {
	s.book.mu.Lock()
	defer s.book.mu.Unlock()
	list, err := Read(ctx, s.base)
	if err != nil {
		return "", err
	}
	grants := []StandingAuthorization{}
	for _, g := range list.Authorizations {
		if current, err := communicationGrant(ctx, s.base, s.tasks, machine, session, g.ID, "", time.Now()); err == nil {
			grants = append(grants, *current)
		}
	}
	b, err := jsonMarshal(grants)
	return string(b), err
}

// HasDelegated reports whether an Agent session currently holds a valid delegated communication grant.
func (s Sender) HasDelegated(ctx context.Context, machine, session string) bool {
	if machine == "" || session == "" {
		return false
	}
	s.book.mu.Lock()
	defer s.book.mu.Unlock()
	list, err := Read(ctx, s.base)
	if err != nil {
		return false
	}
	now := time.Now()
	for _, g := range list.Authorizations {
		if _, err := communicationGrant(ctx, s.base, s.tasks, machine, session, g.ID, "", now); err == nil {
			return true
		}
	}
	return false
}

// LookupDelegated validates one delegated grant for read/send preparation.
func (s Sender) LookupDelegated(ctx context.Context, machine, session, id, target string) (*StandingAuthorization, error) {
	s.book.mu.Lock()
	defer s.book.mu.Unlock()
	g, err := communicationGrant(ctx, s.base, s.tasks, machine, session, id, target, time.Now())
	if err != nil {
		return nil, err
	}
	copy := *g
	return &copy, nil
}

// ReadDelegated filters a fetched thread after rechecking grant, visibility and policy.
func (s Sender) ReadDelegated(ctx context.Context, machine, session, id, target, channel string, page connectorwire.ThreadPage) (string, error) {
	s.book.mu.Lock()
	defer s.book.mu.Unlock()
	current, err := communicationGrant(ctx, s.base, s.tasks, machine, session, id, target, time.Now())
	if err != nil {
		return "", err
	}
	page.Messages = deleteBefore(page.Messages, current.GrantedAt)
	for i := range page.Messages {
		page.Messages[i].ReplyTo = nil
	}
	page.Chat = connectorwire.ThreadChat{ID: page.Chat.ID, Kind: page.Chat.Kind}
	cfg, err := s.policy.InboxConfigFresh(ctx)
	if err != nil {
		return "", err
	}
	scope := connectorwire.OutboundChatScopeOwnerDM
	if page.Chat.Kind == "group" {
		scope = connectorwire.OutboundChatScopeGroup
	}
	if outboundvoice.TargetExcludedByVisibility(cfg.Visibility, channel, channel, target, target, page.Chat.ID, scope) {
		return "", errors.New("recipient excluded by visibility settings")
	}
	if s.policy.OutboundSendBlocked(ctx, machine, session) {
		return "", errors.New("this conversation cannot read communication grant messages")
	}
	if _, err := communicationGrant(ctx, s.base, s.tasks, machine, session, id, target, time.Now()); err != nil {
		return "", err
	}
	page.Before = ""
	b, err := jsonMarshal(page)
	return string(b), err
}

// ConfirmSuggestion enters the real automatic suggestion confirmation under the standing lock.
func (s Sender) ConfirmSuggestion(ctx context.Context, p Suggestion, id string, version int, a approvaldurable.OutboundApproval) (bool, error) {
	s.book.mu.Lock()
	defer s.book.mu.Unlock()
	ctx = withOutboundApproval(ctx, a)
	err := p.ConfirmAutomatic(ctx, id, version)
	return true, err
}

// SendLegacy sends a plain bot-group message through the legacy connector path.
func (s Sender) SendLegacy(ctx context.Context, source string, reply connector.InboxReply, sendID string, a approvaldurable.OutboundApproval) (string, error) {
	s.book.mu.Lock()
	defer s.book.mu.Unlock()
	if s.policy.OutboundSendBlocked(ctx, a.Machine, a.Session) {
		return "", errors.New("this conversation cannot send outward messages")
	}
	a.Kind = "standing_authorization"
	ctx = withOutboundApproval(ctx, a)
	already, err := s.transport.ConnectorReply(ctx, source, reply, sendID)
	if err != nil {
		return "", err
	}
	if already {
		return "", outboundvoiceAlreadyDelivered()
	}
	return `{"sent":true}`, nil
}

// SendBot rechecks a bot-group grant and sends through the prepared outbound transport.
func (s Sender) SendBot(ctx context.Context, chosen *assistantwire.InboxOutboundOption, channel, target, text, sendID string, mentions []connectorwire.OutboundMention, replyTo string, replyInThread bool, a approvaldurable.OutboundApproval) (bool, error) {
	s.book.mu.Lock()
	defer s.book.mu.Unlock()
	if s.policy.OutboundSendBlocked(ctx, a.Machine, a.Session) {
		return false, errors.New("this conversation cannot send outward messages")
	}
	identity, err := Identity(ctx, s.base)
	if err != nil {
		return false, err
	}
	ctx = outboundvoice.WithApprovalKind(ctx, "standing_authorization", s.base.Store())
	grant, err := MatchMessage(ctx, s.base, channel, target, a.Scenario, identity)
	if err != nil {
		return false, err
	}
	if identity != "bot" || grant == nil || grant.ID != a.ID {
		return false, scopeChanged()
	}
	a.ID = grant.ID
	a.Kind = "standing_authorization"
	a.Identity = "bot"
	a.SelectedSender = string(chosen.Key)
	a.ReplyTo = replyTo
	a.ReplyInThread = replyInThread
	dispatchTarget := target
	if chosen.DispatchTarget != "" {
		dispatchTarget = chosen.DispatchTarget
	}
	return s.SendPreparedOutbound(ctx, chosen, channel, dispatchTarget, text, text, sendID, mentions, replyTo, replyInThread, a)
}

// ConsumeBot rechecks identity and atomically consumes a one-shot composite grant before releasing the lock.
func (s Sender) ConsumeBot(ctx context.Context, p Composite, machine, session, channel, target, payloadHash string, send *approvaldurable.OutboundApproval) (string, bool, error) {
	s.book.mu.Lock()
	defer s.book.mu.Unlock()
	if s.policy.OutboundSendBlocked(ctx, machine, session) {
		return "", false, errors.New("this conversation cannot send outward messages")
	}
	identity, err := Identity(ctx, s.base)
	if err != nil {
		return identity, false, err
	}
	if identity != "bot" {
		return identity, false, nil
	}
	consumed := p.ConsumeComposite(machine, session, channel, identity, target, payloadHash, send)
	return identity, consumed, nil
}

// SendApprovedReply sends a manually or previously autonomously approved legacy reply under the book lock.
func (s Sender) SendApprovedReply(ctx context.Context, source string, reply connector.InboxReply, sendID string, a approvaldurable.OutboundApproval) (bool, error) {
	s.book.mu.Lock()
	defer s.book.mu.Unlock()
	ctx = withOutboundApproval(ctx, a)
	return s.transport.ConnectorReply(ctx, source, reply, sendID)
}

// ApprovalIdentity reads the current identity in the narrow locked window used by durable approval execution.
func (s Sender) ApprovalIdentity(ctx context.Context) (string, error) {
	s.book.mu.Lock()
	defer s.book.mu.Unlock()
	return Identity(ctx, s.base)
}

// SendPreparedOutbound audits and sends a prepared outbound message. Delegated sends take the book lock here;
// standing bot sends already hold it from SendBot.
func (s Sender) SendPreparedOutbound(ctx context.Context, chosen *assistantwire.InboxOutboundOption, channel, dispatchTarget, sendText, auditText, sendID string, mentions []connectorwire.OutboundMention, replyTo string, replyInThread bool, sendApproval approvaldurable.OutboundApproval) (bool, error) {
	locked := sendApproval.Kind == "agent_communication"
	if locked {
		s.book.mu.Lock()
		defer s.book.mu.Unlock()
		if _, err := communicationGrant(ctx, s.base, s.tasks, sendApproval.Machine, sendApproval.Session, sendApproval.ID, dispatchTarget, time.Now()); err != nil {
			return false, err
		}
		if s.policy.OutboundSendBlocked(ctx, sendApproval.Machine, sendApproval.Session) {
			return false, errors.New("this conversation cannot send outward messages")
		}
		sendApproval.EventID = outboundvoice.NewOutboundEventID()
	}
	if chosen != nil && outboundvoice.IsBotInviteOption(*chosen) && !outboundvoice.AllowsBotInviteDispatch(sendApproval.Kind) {
		return false, errInvalidSenderSelection()
	}
	requireHash := ((sendApproval.Kind == "card" || sendApproval.Kind == "autonomous") && !sendApproval.LegacyNoPayloadHash) || sendApproval.ApprovedPayloadHash != ""
	if requireHash {
		sentHash := outboundvoice.ComputeMessageSendOptionPayloadHash(channel, chosen.Connector, chosen.OptionKey, dispatchTarget, chosen.ResolvedTarget, replyTo, replyInThread, string(chosen.Key), string(chosen.Identity), sendApproval.AccountScope, sendText, mentions, sendApproval.RendererVersion)
		if err := outboundvoice.VerifyApprovedPayloadHash(sendApproval.ApprovedPayloadHash, sentHash); err != nil {
			return false, err
		}
		sendApproval.SentPayloadHash = sentHash
	}
	auditTarget := dispatchTarget
	if sendApproval.Recipient != "" && chosen.ResolvedTarget != "" {
		auditTarget = chosen.ResolvedTarget
	}
	sendApproval.AccountScope = approvaldurable.ResolveOptionAccountScope(sendApproval.AccountScope, chosen.OptionKey)
	if kind, ok := connectorwire.TargetKindFromChatScope(chosen.ChatScope); ok {
		sendApproval.TargetKind = kind
	}
	sendApproval.ResolvedTarget = chosen.ResolvedTarget
	if sendApproval.ReplyTo == "" {
		sendApproval.ReplyTo = replyTo
	}
	sendApproval.ReplyInThread = sendApproval.ReplyInThread || replyInThread

	component, req := s.transport.OutboundAudit(ctx, chosen.Connector, auditTarget, auditText, sendID, sendApproval)
	return component.ExecuteAuditedSend(ctx, req, func(_ string) (approvaldurable.AuditedSendSettlement, error) {
		if sendApproval.Kind == "agent_communication" {
			if _, err := s.communicationGrant(ctx, sendApproval.Machine, sendApproval.Session, sendApproval.ID, dispatchTarget, time.Now()); err != nil {
				return approvaldurable.AuditedSendSettlement{}, err
			}
			if s.policy.OutboundSendBlocked(ctx, sendApproval.Machine, sendApproval.Session) {
				return approvaldurable.AuditedSendSettlement{}, errors.New("this conversation cannot send outward messages")
			}
		}
		var out assistantwire.InboxOutboundSendResult
		params := outboundvoice.PreparedSendParams(*chosen, sendID, channel, dispatchTarget, sendText, mentions, replyTo, replyInThread, sendApproval.AccountScope)
		if callErr := s.base.AppCall(ctx, assistantwire.AppInbox, assistantwire.InboxOutboundSend, params, &out); callErr != nil {
			return approvaldurable.AuditedSendSettlement{}, callErr
		}
		if out.Outcome == connectorwire.OutboundOutcomeUnavailable && outboundvoice.IsGroupBotKey(chosen.Key) {
			return approvaldurable.NewAuditedSendSettlement(false, "", "", nil, string(connectorwire.SendFactOutcomeUnavailable), sendApproval.Kind == "standing_authorization"), s.unavailable
		}
		already, ref, recall, targetMeta, outErr := outboundvoice.MapOutboundSendOutcome(out, s.refused, s.unavailable)
		return approvaldurable.NewAuditedSendSettlement(already, ref, recall, targetMeta, "", false), outErr
	})
}
