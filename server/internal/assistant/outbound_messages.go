package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	approvalops "github.com/nwverse/persona/server/internal/approval"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const outboundIdentityKey = "assistant.outbound_identity"

// outboundChatTitleTimeout bounds the best-effort read-only chat title lookup
// before showing a manual message_send approval card. It is a variable so tests
// can tighten it for deterministic timeout fallback verification.
var (
	outboundChatTitleTimeout = 1500 * time.Millisecond
	outboundReplyChatTimeout = 5 * time.Second
	outboundPrepareWait      = 5 * time.Second
)

var (
	errOutboundAuditUnrecorded  = errors.New("message not sent: cannot persist audit")
	errOutboundAlreadyAttempted = errors.New("this message was already attempted; inspect its audit and destination before a manual retry")
	errOutboundSendRefused      = errors.New("message not sent")
	errOutboundSendUnavailable  = errors.New("selected sender is unavailable")
)

// MessageAuthorization is deliberately separate from a computer/directory grant:
// a repository's "send" permission must never authorize an unrelated chat message.
type MessageAuthorization struct {
	Channel    string                   `json:"channel"`
	Target     string                   `json:"target"` // empty explicitly means every chat in this channel
	Scenario   string                   `json:"scenario"`
	Identity   string                   `json:"identity"`
	Delegation *agentCommunicationScope `json:"delegation,omitempty"`
}

func validMessageIdentity(identity string) bool { return identity == "bot" || identity == "user" }

func messageScopeText(l i18n.Lang, scope MessageAuthorization) string {
	if d := scope.Delegation; d != nil {
		return i18n.T(l, "assistant-agent_communication.scope", i18n.Args{"agent": d.MachineID + "/" + d.SessionID, "task": d.TodoID, "recipients": strings.Join(d.Recipients, ", "), "topic": d.Topic, "deadline": d.ExpiresAt.UTC().Format(time.RFC3339), "identity": scope.Identity, "groups": fmt.Sprint(d.AllowGroups), "everyone": fmt.Sprint(d.AllowEveryone)})
	}
	target := scope.Target
	if target == "" {
		target = i18n.T(l, "assistant-outbound.all_chats")
	}
	return i18n.T(l, "assistant-outbound.scope_confirm", i18n.Args{
		"channel": scope.Channel, "target": target,
		"scenario": i18n.T(l, "assistant-outbound."+scope.Scenario),
		"identity": i18n.T(l, "assistant-outbound."+scope.Identity),
	})
}

func checkMessageAuthorization(g StandingAuthorization) error {
	m := g.Messages
	if m.Delegation != nil {
		return checkAgentCommunicationAuthorization(g)
	}
	if m.Channel != "larkcli" || !validMessageIdentity(m.Identity) ||
		!slices.Contains([]string{"inbox_reply", "assistant_message"}, m.Scenario) ||
		(m.Target != "" && !validMessageChat(m.Target)) {
		return errors.New("message scope needs channel larkcli, an exact oc_ chat (or empty for all chats), scenario inbox_reply or assistant_message, and identity bot or user")
	}
	if g.MachineID != "" || g.Directory != "" || len(g.Actions) != 1 || g.Actions[0] != "send" ||
		len(g.Conditions) != 0 || !g.Reversible {
		return errors.New("message grants must be reversible, contain only send, and have no computer, directory or unverified conditions")
	}
	return nil
}

func validMessageChat(target string) bool {
	if !strings.HasPrefix(target, "oc_") || len(target) < 4 || len(target) > 200 {
		return false
	}
	for _, ch := range target[3:] {
		if !(ch >= 'a' && ch <= 'z' || ch >= 'A' && ch <= 'Z' || ch >= '0' && ch <= '9' || ch == '_') {
			return false
		}
	}
	return true
}

func validOutboundChannel(channel string) bool {
	if channel == "" || len(channel) > 64 || !utf8.ValidString(channel) || strings.TrimSpace(channel) != channel {
		return false
	}
	if strings.Contains(channel, "..") {
		return false
	}
	for i := 0; i < len(channel); i++ {
		c := channel[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if i == 0 && !isAlphaNum {
			return false
		}
		if !isAlphaNum && c != '.' && c != '_' && c != ':' && c != '-' {
			return false
		}
	}
	return true
}

func validOutboundToken(raw string, maxBytes int) bool {
	if raw == "" || len(raw) > maxBytes || !utf8.ValidString(raw) || strings.TrimSpace(raw) != raw {
		return false
	}
	if raw == "." || raw == ".." || strings.Contains(raw, "..") || strings.HasPrefix(raw, "-") {
		return false
	}
	for _, r := range raw {
		if r <= 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) ||
			unicode.IsSpace(r) || r == 0x2028 || r == 0x2029 || unicode.Is(unicode.Cf, r) {
			return false
		}
		switch r {
		case '/', '\\', '?', '#', '%', '*', '<', '>', '"', '\'', '`', '{', '}', '[', ']', '|', ';', '&', '$', '!':
			return false
		}
	}
	return true
}

func validOutboundTarget(target string) bool {
	if !validOutboundToken(target, 200) {
		return false
	}
	if strings.HasPrefix(target, "oc_") {
		return validMessageChat(target)
	}
	return true
}

func validLarkReplyMessageID(id string) bool {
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

func (s *Service) outboundIdentity(ctx context.Context) (string, error) {
	identity := "bot" // the existing lark-cli sender; other connectors keep their own defaults
	if st := s.store(); st != nil {
		if _, err := st.Setting(ctx, outboundIdentityKey, &identity); err != nil {
			return "", err
		}
	}
	if !validMessageIdentity(identity) {
		return "", errors.New("invalid stored outward-message identity")
	}
	return identity, nil
}

func (s *Service) setOutboundIdentity(ctx context.Context, raw json.RawMessage) (*ownChange, error) {
	var identity string
	if json.Unmarshal(raw, &identity) != nil || !validMessageIdentity(identity) {
		return nil, errors.New("identity must be bot or user")
	}
	before, err := s.outboundIdentity(ctx)
	if err != nil {
		return nil, err
	}
	if before == identity {
		return &ownChange{summary: "Outward-message identity is unchanged."}, nil
	}
	return &ownChange{cardText: func(l i18n.Lang) string {
		return i18n.T(l, "assistant-outbound.identity_change", i18n.Args{"identity": i18n.T(l, "assistant-outbound."+identity)})
	}, apply: func(ctx context.Context) (string, error) {
		s.standingMu.Lock()
		defer s.standingMu.Unlock()
		if s.store() == nil {
			return "", errors.New("outward messages need persistent settings")
		}
		if err := s.store().PutSetting(ctx, outboundIdentityKey, identity); err != nil {
			return "", err
		}
		return identity, nil
	}}, nil
}

func (s *Service) messageGrant(ctx context.Context, channel, target, scenario, identity string) (*StandingAuthorization, error) {
	if channel != "larkcli" || identity != "bot" || !validMessageChat(target) {
		return nil, nil
	}
	list, err := s.standingAuthorizations(ctx)
	if err != nil {
		return nil, err
	}
	for _, g := range list.Authorizations {
		m := g.Messages
		if m != nil && m.Delegation == nil && g.ID != "" && !g.GrantedAt.IsZero() && checkStandingGrant(g) == nil && m.Channel == channel && m.Scenario == scenario &&
			m.Identity == "bot" && m.Identity == identity && (m.Target == "" || m.Target == target) {
			return &g, nil
		}
	}
	return nil, nil
}

type outboundApproval struct {
	ID, Kind, Surface, Scenario, Identity, Machine, Session, Thread, EditedFrom, SelectedSender, Decision, Todo, ReplyTo, Recipient string
	ReplyInThread                                                                                                                   bool
}
type outboundApprovalKey struct{}

type outboundAuditStore interface {
	RecordSentAsUser(context.Context, db.SentAsUser) (int64, error)
	SetSentAsUserOutcome(context.Context, int64, string) error
	ClaimSend(context.Context, string, string, string) (string, error)
	SettleSend(context.Context, string, string) error
}

type outboundAuditResultStore interface {
	SetSentAsUserResult(context.Context, int64, string, string) error
}

type outboundAuditSettlementStore interface {
	SetSentAsUserSettlement(context.Context, int64, string, string, string, map[string]string) error
}

type outboundSendStateStore interface {
	SendState(context.Context, string) (string, error)
}

func (s *Service) userDirectSendState(ctx context.Context, sendID string) (string, error) {
	if sendID == "" {
		return "", nil
	}
	st, ok := s.store().(outboundSendStateStore)
	if !ok {
		return "", nil
	}
	return st.SendState(ctx, "inbox:"+sendID)
}

type outboundSendSettlement struct {
	already          bool
	messageRef       string
	recallAction     string
	target           map[string]string
	auditOutcome     string
	releaseSendClaim bool
}

func outboundAuditText(s string) string {
	if s == "" {
		return ""
	}
	clean := strings.ToValidUTF8(strings.ReplaceAll(s, "\x00", ""), "")
	raw, _ := json.Marshal(map[string]string{"text": clean})
	return proto.WrittenText(raw, connector.SentTextMost)
}

// Persist the complete attempt before contacting the transport. An unavailable
// audit store stops an automatic send, rather than silently losing its evidence.
func (s *Service) auditedMessage(ctx context.Context, source, target, text, sendID string, a outboundApproval, send func() (bool, string, error)) (bool, error) {
	return s.auditedOutboundMessage(ctx, source, target, text, sendID, a, func() (outboundSendSettlement, error) {
		already, ref, err := send()
		return outboundSendSettlement{already: already, messageRef: ref}, err
	})
}

func (s *Service) auditedOutboundMessage(ctx context.Context, source, target, text, sendID string, a outboundApproval, send func() (outboundSendSettlement, error)) (bool, error) {
	st, ok := s.store().(outboundAuditStore)
	if !ok {
		return false, errOutboundAuditUnrecorded
	}
	attempt := "outbound-audit:" + sendID
	if a.Kind == "user_direct" {
		// Share the exact sent_messages claim namespace with extmgr.sendInboxOnce
		// so direct /reply retries switching between selected_sender=="" and
		// selected_sender!="" cannot double-send after an uncertain outcome.
		attempt = "inbox:" + sendID
	}
	state, err := st.ClaimSend(ctx, attempt, a.Machine, a.Session)
	if err != nil {
		return false, fmt.Errorf("%w: claim attempt: %w", errOutboundAuditUnrecorded, err)
	}
	if state != "" {
		if a.Kind == "user_direct" {
			if state == db.SendStateDelivered {
				return true, nil
			}
			return false, unknownSuggestionReply()
		}
		return false, errOutboundAlreadyAttempted
	}
	marshal := func(v any) json.RawMessage { raw, _ := json.Marshal(v); return raw }
	var through map[string]string
	if a.Kind == "user_direct" {
		through = map[string]string{
			"kind":            "user_direct",
			"surface":         a.Surface,
			"selected_sender": a.SelectedSender,
			"outcome":         "pending",
		}
	} else {
		through = map[string]string{"kind": a.Kind, "authorization_id": a.ID, "scenario": a.Scenario, "outcome": "pending"}
		if a.Kind == "card" {
			through["interaction_id"] = a.ID
			if a.SelectedSender != "" {
				through["selected_sender"] = a.SelectedSender
			}
			if editedFrom := outboundAuditText(a.EditedFrom); editedFrom != "" {
				through["edited_from"] = editedFrom
			}
		} else if a.Kind == outboundApprovalCompositeOneShot {
			if a.Decision != "" {
				through["decision_id"] = a.Decision
			}
			if a.Todo != "" {
				through["todo_id"] = a.Todo
			}
			if a.SelectedSender != "" {
				through["selected_sender"] = a.SelectedSender
			}
		}
	}
	targetMeta := map[string]string{"chat": target, "identity": a.Identity}
	if a.Recipient != "" && a.Recipient != target {
		targetMeta["recipient"] = a.Recipient
	}
	if a.Thread != "" {
		targetMeta["thread"] = a.Thread
	}
	if a.SelectedSender != "" {
		targetMeta["connector"] = source
	}
	if a.ReplyTo != "" {
		targetMeta["reply_to"] = a.ReplyTo
	}
	if a.ReplyInThread {
		targetMeta["reply_in_thread"] = "true"
	}
	id, err := st.RecordSentAsUser(ctx, db.SentAsUser{Connector: source, Action: "message_send",
		Text:       outboundAuditText(text),
		Summary:    clipRunesTo(oneLine(text), 300),
		Target:     marshal(targetMeta),
		Origin:     marshal(map[string]string{"machine_id": a.Machine, "session_id": a.Session}),
		LetThrough: marshal(through)})
	if err != nil {
		relCtx, relCancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		_ = st.SettleSend(relCtx, attempt, "") // no transport call happened
		relCancel()
		return false, fmt.Errorf("%w: %w", errOutboundAuditUnrecorded, err)
	}
	settled, err := send()
	outcome := "sent"
	ref := ""
	recallAction := ""
	var targetMerge map[string]string
	if err != nil {
		outcome = "failed_or_unknown"
		if settled.auditOutcome != "" {
			outcome = settled.auditOutcome
		}
	} else {
		if settled.already {
			outcome = "already_delivered"
		}
		ref = proto.CleanMessageRef(settled.messageRef)
		recallAction = settled.recallAction
		targetMerge = settled.target
	}
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	var saveErr error
	if ss, ok := st.(outboundAuditSettlementStore); ok {
		saveErr = ss.SetSentAsUserSettlement(saveCtx, id, outcome, ref, recallAction, targetMerge)
	} else if rs, ok := st.(outboundAuditResultStore); ok {
		saveErr = rs.SetSentAsUserResult(saveCtx, id, outcome, ref)
	} else {
		saveErr = st.SetSentAsUserOutcome(saveCtx, id, outcome)
	}
	if saveErr != nil {
		_ = st.SettleSend(saveCtx, attempt, db.SendStateUnknown)
		if a.Kind == "user_direct" {
			s.logf("outbound audit %d settlement failed: %v", id, saveErr)
			return false, unknownSuggestionReply()
		}
		return false, fmt.Errorf("delivery may have occurred; audit %d is pending; inspect before retrying: %w", id, saveErr)
	}
	state = db.SendStateDelivered
	if err != nil {
		if a.Kind == "user_direct" && settled.releaseSendClaim {
			state = ""
		} else {
			state = db.SendStateUnknown // even a known failure needs a deliberate, manual retry
		}
	}
	if settleErr := st.SettleSend(saveCtx, attempt, state); settleErr != nil {
		if a.Kind == "user_direct" {
			s.logf("outbound send %s settle failed (audit %d): %v", attempt, id, settleErr)
			return false, unknownSuggestionReply()
		}
		return false, fmt.Errorf("delivery may have occurred; inspect audit %d before retrying: %w", id, settleErr)
	}
	return settled.already, err
}

func messageTarget(thread string) string {
	if !strings.HasPrefix(thread, "larkcli:chat:") {
		return ""
	}
	target, _, _ := strings.Cut(strings.TrimPrefix(thread, "larkcli:chat:"), ":")
	if !validMessageChat(target) {
		return ""
	}
	return target
}

func connectorMessage(target, text string) connector.InboxReply {
	return connector.InboxReply{Thread: "larkcli:chat:" + target, Text: text}
}

// Called only after the suggestion has been persisted. Its normal version and
// send-once guards still decide whether this exact draft can be consumed.
func (s *Service) autoSendSuggestion(ctx context.Context, id string, version int) (bool, error) {
	b := &s.inbox
	b.mu.Lock()
	it := b.items[id]
	var target, machine, session, text string
	if it != nil && it.open() && it.Source == "larkcli" && it.Connector != nil && it.Connector.CanReply {
		g := currentSuggestion(it)
		if g != nil && g.Version == version && g.Kind == SuggestReply && g.Conversation == nil && !g.Handback && len(g.Changes) == 0 {
			target = messageTarget(it.Connector.Thread)
			text = g.Text
			if it.Agent != nil {
				machine, session = it.Agent.MachineID, it.Agent.SessionID
			}
		}
	}
	b.mu.Unlock()
	if target == "" {
		return false, nil
	}
	// Re-read the grant before transport if screening waited for the model.
	identity, err := s.outboundIdentity(ctx)
	if err != nil {
		return false, err
	}
	grant, err := s.messageGrant(ctx, "larkcli", target, "inbox_reply", identity)
	if err != nil || grant == nil {
		return false, err
	}
	if s.outboundPrivacyNeedsOwner(ctx, text) {
		return false, nil // leave the existing draft and its owner approval in the Inbox
	}
	s.standingMu.Lock()
	defer s.standingMu.Unlock()
	ctx = context.WithValue(ctx, outboundApprovalKey{}, outboundApproval{ID: grant.ID, Kind: "standing_authorization",
		Scenario: "inbox_reply", Identity: identity, Machine: machine, Session: session})
	_, err = s.actOnSuggestion(ctx, id, suggestionReq{Version: version, Action: suggestConfirm}, true)
	return true, err
}

func (s *Service) lookupOutboundChatTitle(ctx context.Context, channel, target string) string {
	if channel == "" || target == "" {
		return ""
	}
	lookupCtx, cancel := context.WithTimeout(ctx, outboundChatTitleTimeout)
	defer cancel()
	var res assistantwire.InboxChatTitleResult
	if err := s.appCall(lookupCtx, AppInbox, assistantwire.InboxChatTitle,
		assistantwire.InboxChatTitleParams{Source: channel, Target: target}, &res); err != nil {
		return ""
	}
	return sanitizeOutboundDisplay(res.Title, maxOutboundChatTitleRunes)
}

// verifyOutboundReplyTarget checks via the connector's read-only message-chat
// lookup that replyTo genuinely belongs to target. It is strictly fail-closed:
// unsupported connectors, RPC errors, timeouts, unfound messages, empty or
// invalid chat IDs, and cross-chat mismatches all return false so standing-grant
// sends fall back to manual owner approval.
func (s *Service) verifyOutboundReplyTarget(ctx context.Context, channel, identity, target, replyTo string) bool {
	if channel != "larkcli" || identity != "bot" || !validMessageChat(target) || !validLarkReplyMessageID(replyTo) {
		return false
	}
	lookupCtx, cancel := context.WithTimeout(ctx, outboundReplyChatTimeout)
	defer cancel()
	var res assistantwire.InboxMessageChatResult
	if err := s.appCall(lookupCtx, AppInbox, assistantwire.InboxMessageChat,
		assistantwire.InboxMessageChatParams{
			Source:   channel,
			Identity: connectorwire.OutboundIdentity(identity),
			ReplyTo:  replyTo,
		}, &res); err != nil {
		return false
	}
	return res.Found && validMessageChat(res.Target) && res.Target == target
}

func formatOutboundTarget(l i18n.Lang, target, title string) string {
	title = sanitizeOutboundDisplay(title, maxOutboundChatTitleRunes)
	if title == "" || strings.EqualFold(title, strings.TrimSpace(target)) {
		return target
	}
	return i18n.T(l, "assistant-outbound.target_with_name", i18n.Args{"name": title, "target": target})
}

type outboundSendCardContext struct {
	channel           string
	targetDisplay     string
	scopeDisplay      string
	senderDisplay     string
	replyTo           string
	replyInThread     bool
	replyPreview      string
	boundMentions     []string
	plainTextMentions []string
}

func larkCLIOptionPreviewMentions(opt assistantwire.InboxOutboundOption, bindings []outboundMentionBinding) (boundLabels, plainLabels []string) {
	list, hasHint, truncated := parseLarkCLIDegradedHint(opt.Hint)
	if !hasHint {
		return outboundMentionPreviewLabels(bindings, false)
	}
	isDM := opt.ChatScope == connectorwire.OutboundChatScopeOwnerDM || opt.ChatScope == connectorwire.OutboundChatScopeBotDM
	for _, b := range bindings {
		label := "@" + b.token
		sanitized := "@" + strings.TrimPrefix(sanitizeOutboundDisplay(b.token, maxOutboundMentionNameRunes), "@")
		if mentionListContainsLabel(list, label) || mentionListContainsLabel(list, sanitized) ||
			(truncated && (!b.supportsLarkAt || (isDM && b.isAll))) {
			plainLabels = append(plainLabels, label)
		} else {
			boundLabels = append(boundLabels, label)
		}
	}
	return boundLabels, plainLabels
}

func effectiveOutboundPreviewMentions(channel string, options []assistantwire.InboxOutboundOption, defaultSender proto.SenderKey, bindings []outboundMentionBinding) (boundLabels, plainLabels []string) {
	if len(bindings) == 0 {
		return nil, nil
	}
	if len(options) == 0 {
		return outboundMentionPreviewLabels(bindings, channel == "larkcli")
	}
	if defaultSender != "" {
		for _, opt := range options {
			if opt.Key == defaultSender && !opt.Disabled {
				if opt.Connector == "larkcli" {
					return larkCLIOptionPreviewMentions(opt, bindings)
				}
				return outboundMentionPreviewLabels(bindings, false)
			}
		}
	}
	var firstLarkCLI *assistantwire.InboxOutboundOption
	for i := range options {
		if options[i].Disabled {
			continue
		}
		if options[i].Connector != "larkcli" {
			return outboundMentionPreviewLabels(bindings, false)
		}
		if firstLarkCLI == nil {
			firstLarkCLI = &options[i]
		}
	}
	if firstLarkCLI != nil {
		return larkCLIOptionPreviewMentions(*firstLarkCLI, bindings)
	}
	return outboundMentionPreviewLabels(bindings, false)
}

func formatOutboundSendSummary(l i18n.Lang, cardCtx outboundSendCardContext, msg parsedOutboundMessage) string {
	var b strings.Builder
	b.WriteString(i18n.T(l, "assistant-outbound.send_confirm", i18n.Args{
		"channel":  cardCtx.channel,
		"target":   cardCtx.targetDisplay,
		"identity": cardCtx.senderDisplay,
	}))
	if cardCtx.scopeDisplay != "" {
		b.WriteByte('\n')
		b.WriteString(i18n.T(l, "assistant-outbound.send_scope", i18n.Args{
			"scope": cardCtx.scopeDisplay,
		}))
	}
	if cardCtx.replyTo != "" {
		preview := sanitizeOutboundDisplay(cardCtx.replyPreview, maxOutboundReplyPreviewRunes)
		b.WriteByte('\n')
		switch {
		case cardCtx.replyInThread && preview != "":
			b.WriteString(i18n.T(l, "assistant-outbound.send_reply_thread_preview", i18n.Args{
				"id": cardCtx.replyTo, "preview": preview,
			}))
		case cardCtx.replyInThread:
			b.WriteString(i18n.T(l, "assistant-outbound.send_reply_thread", i18n.Args{
				"id": cardCtx.replyTo,
			}))
		case preview != "":
			b.WriteString(i18n.T(l, "assistant-outbound.send_reply_preview", i18n.Args{
				"id": cardCtx.replyTo, "preview": preview,
			}))
		default:
			b.WriteString(i18n.T(l, "assistant-outbound.send_reply", i18n.Args{
				"id": cardCtx.replyTo,
			}))
		}
	}
	boundMentions := cardCtx.boundMentions
	plainMentions := cardCtx.plainTextMentions
	if boundMentions == nil && plainMentions == nil && len(msg.bindings) > 0 {
		boundMentions, plainMentions = outboundMentionPreviewLabels(msg.bindings, cardCtx.channel == "larkcli")
	} else if boundMentions == nil && plainMentions == nil && len(msg.mentionLabels) > 0 {
		boundMentions = msg.mentionLabels
	}
	if len(boundMentions) > 0 {
		b.WriteByte('\n')
		b.WriteString(i18n.T(l, "assistant-outbound.send_mentions", i18n.Args{
			"mentions": strings.Join(boundMentions, ", "),
		}))
	}
	if len(plainMentions) > 0 {
		b.WriteByte('\n')
		b.WriteString(i18n.T(l, "assistant-outbound.send_mentions_plain_text", i18n.Args{
			"mentions": strings.Join(plainMentions, ", "),
		}))
	}
	b.WriteString("\n\n")
	b.WriteString(i18n.T(l, "assistant-outbound.send_body", i18n.Args{
		"text": msg.editableText,
	}))
	return b.String()
}

func (s *Service) outboundSendBlocked(ctx context.Context, machine, session string) bool {
	if s.selfPolicy(ctx, session).ConfirmOutbound || s.justMeNow(machine, session) {
		return true
	}
	if t, open := s.openTodoOfAgent(machine, session); open && s.todoPolicyBlocked(ctx, machine, t) {
		return true
	}
	return false
}

func outboundVisibilityApplies(cfg *assistantwire.InboxVisibilityConfig, channel, connectorID string) bool {
	if cfg == nil || (!cfg.DirectChats && len(cfg.Chats) == 0) {
		return false
	}
	return (channel != "" && cfg.AppliesTo(channel)) || (connectorID != "" && cfg.AppliesTo(connectorID))
}

func outboundAnyAliasExcludedByChats(cfg *assistantwire.InboxVisibilityConfig, channel, rawTarget string, canonicalTargets []string, options []assistantwire.InboxOutboundOption) bool {
	if cfg == nil || len(cfg.Chats) == 0 {
		return false
	}
	matchesChat := func(id string) bool {
		if id == "" {
			return false
		}
		for _, excluded := range cfg.Chats {
			if strings.TrimSpace(excluded) == id {
				return true
			}
		}
		return false
	}
	channelApplies := outboundVisibilityApplies(cfg, channel, "")
	if channelApplies && matchesChat(rawTarget) {
		return true
	}
	anyOptionApplies := false
	for _, opt := range options {
		if !outboundVisibilityApplies(cfg, channel, opt.Connector) {
			continue
		}
		anyOptionApplies = true
		if matchesChat(rawTarget) || matchesChat(opt.DispatchTarget) || matchesChat(opt.ResolvedTarget) {
			return true
		}
	}
	for _, ct := range canonicalTargets {
		if ct == "" {
			continue
		}
		applies := channelApplies || anyOptionApplies || (outboundChannelFamily(channel) == "lark" && outboundVisibilityApplies(cfg, "larkcli", "lark"))
		if applies && matchesChat(ct) {
			return true
		}
	}
	return false
}

func outboundAnyOptionReportsDM(cfg *assistantwire.InboxVisibilityConfig, channel string, options []assistantwire.InboxOutboundOption) bool {
	if cfg == nil || !cfg.DirectChats {
		return false
	}
	for _, opt := range options {
		if !outboundVisibilityApplies(cfg, channel, opt.Connector) {
			continue
		}
		if opt.ChatScope == connectorwire.OutboundChatScopeOwnerDM || opt.ChatScope == connectorwire.OutboundChatScopeBotDM {
			return true
		}
	}
	return false
}

func outboundTargetExcludedByVisibility(cfg *assistantwire.InboxVisibilityConfig, channel, connectorID, rawTarget, dispatchTarget, resolvedTarget string, scope connectorwire.OutboundChatScope) bool {
	if !outboundVisibilityApplies(cfg, channel, connectorID) {
		return false
	}
	for _, excluded := range cfg.Chats {
		ex := strings.TrimSpace(excluded)
		if ex == "" {
			continue
		}
		if (rawTarget != "" && ex == rawTarget) ||
			(dispatchTarget != "" && ex == dispatchTarget) ||
			(resolvedTarget != "" && ex == resolvedTarget) {
			return true
		}
	}
	return cfg.DirectChats && scope != connectorwire.OutboundChatScopeGroup
}

func hasVerifiedOutboundName(opt assistantwire.InboxOutboundOption, rawTarget string) bool {
	name := sanitizeOutboundDisplay(opt.ResolvedName, maxOutboundChatTitleRunes)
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

func optionSupportsNativeReply(opt assistantwire.InboxOutboundOption, rawTarget, replyTo string) bool {
	if opt.Disabled || replyTo == "" {
		return false
	}
	if opt.DispatchTarget != "" && opt.DispatchTarget != rawTarget {
		return false
	}
	if opt.Connector == "larkcli" {
		return validLarkReplyMessageID(replyTo)
	}
	return true
}

func hasEnabledOutboundOption(options []assistantwire.InboxOutboundOption) bool {
	for _, opt := range options {
		if !opt.Disabled {
			return true
		}
	}
	return false
}

func firstDisabledOutboundReason(options []assistantwire.InboxOutboundOption, preferredChannel string) string {
	for _, opt := range options {
		if opt.Disabled && opt.Connector == preferredChannel {
			if reason := sanitizeOutboundDisplay(opt.UnavailableReason, 240); reason != "" {
				return reason
			}
		}
	}
	for _, opt := range options {
		if opt.Disabled {
			if reason := sanitizeOutboundDisplay(opt.UnavailableReason, 240); reason != "" {
				return reason
			}
		}
	}
	return ""
}

func isOutboundScopeChanged(err error) bool {
	var msg *i18n.Message
	return errors.As(err, &msg) && msg.Key == "assistant-outbound.scope_changed"
}

func isOutboundPreTransportError(err error) bool {
	if errors.Is(err, errOutboundAlreadyAttempted) || errors.Is(err, errOutboundUpgradeTransport) ||
		errors.Is(err, errOutboundAuditUnrecorded) || errors.Is(err, errOutboundSendRefused) ||
		errors.Is(err, errOutboundSendUnavailable) {
		return true
	}
	var rpcErr *rpc.Error
	return errors.As(err, &rpcErr) && rpcErr.Code == assistantwire.CodeInboxSendUnrecorded
}

func (s *Service) prepareOutboundRequest(ctx context.Context, params assistantwire.InboxOutboundPrepareParams) (assistantwire.InboxOutboundPrepareResult, error) {
	prepCtx, cancel := context.WithTimeout(i18n.With(ctx, s.lang(ctx)), outboundPrepareWait)
	defer cancel()
	var res assistantwire.InboxOutboundPrepareResult
	err := s.appCall(prepCtx, AppInbox, assistantwire.InboxOutboundPrepare, params, &res)
	if err != nil {
		return assistantwire.InboxOutboundPrepareResult{}, err
	}
	return res, nil
}

func (s *Service) prepareOutboundOptions(ctx context.Context, channel, target string, prepared parsedOutboundMessage, defaultIdentity string) []assistantwire.InboxOutboundOption {
	res, err := s.prepareOutboundRequest(ctx, assistantwire.InboxOutboundPrepareParams{
		Channel:         channel,
		Target:          target,
		Text:            prepared.editableText,
		Mentions:        preparedOutboundMentions(prepared.bindings),
		DefaultIdentity: connectorwire.OutboundIdentity(defaultIdentity),
	})
	if err != nil || len(res.Options) == 0 {
		return nil
	}
	return res.Options
}

// chooseDefaultSender selects the initial DefaultSender for an approval card
// with SenderOptions. It NEVER auto-promotes DefaultSender to a personal
// ("user") identity when the preferred sender is disabled or absent, so older
// clients that omit selected_sender safely receive HTTP 400 rather than
// silently sending as the owner.
func chooseDefaultSender(options []assistantwire.InboxOutboundOption, preferredChannel, preferredIdentity string) proto.SenderKey {
	if len(options) == 0 {
		return ""
	}
	for _, opt := range options {
		if opt.Connector == preferredChannel && opt.OptionKey == preferredIdentity && string(opt.Identity) == preferredIdentity {
			return opt.Key
		}
	}
	if preferredIdentity == "bot" {
		for _, opt := range options {
			if opt.Identity == connectorwire.OutboundIdentityBot {
				return opt.Key
			}
		}
	}
	return ""
}

// chooseMessageSendDefaultSender selects the initial DefaultSender for a
// message_send approval card. It NEVER auto-promotes to a personal ("user")
// identity, NEVER picks a phase-2 cross-target option, NEVER selects an option
// that would silently drop reply_to, and returns "" for explicit source_account,
// non-larkcli non-oc_ targets, or disabled bot options on non-oc_ / cross-channel
// targets so the owner explicitly chooses a sender on the card.
func chooseMessageSendDefaultSender(options []assistantwire.InboxOutboundOption, channel, target, replyTo, sourceAccount, preferredIdentity string) proto.SenderKey {
	if len(options) == 0 || sourceAccount != "" {
		return ""
	}
	if channel != "larkcli" && !validMessageChat(target) {
		return ""
	}
	eligible := func(opt assistantwire.InboxOutboundOption) bool {
		if opt.DispatchTarget != "" && opt.DispatchTarget != target {
			return false
		}
		if replyTo != "" && !optionSupportsNativeReply(opt, target, replyTo) {
			return false
		}
		if opt.Disabled && (!validMessageChat(target) || opt.Connector != channel) {
			return false
		}
		return true
	}
	for _, opt := range options {
		if eligible(opt) && opt.Connector == channel && opt.OptionKey == preferredIdentity && string(opt.Identity) == preferredIdentity {
			return opt.Key
		}
	}
	if preferredIdentity == "bot" {
		for _, opt := range options {
			if eligible(opt) && opt.Identity == connectorwire.OutboundIdentityBot {
				return opt.Key
			}
		}
	}
	return ""
}

func toProtoSenderOptions(options []assistantwire.InboxOutboundOption) []proto.SenderOption {
	if len(options) == 0 {
		return nil
	}
	out := make([]proto.SenderOption, len(options))
	for i, opt := range options {
		out[i] = proto.SenderOption{
			Key:               opt.Key,
			Label:             sanitizeOutboundDisplay(opt.Label, 80),
			Detail:            sanitizeOutboundDisplay(opt.Detail, 160),
			Connector:         opt.Connector,
			Identity:          proto.OutboundIdentity(opt.Identity),
			ChatScope:         proto.OutboundChatScope(opt.ChatScope),
			Disabled:          opt.Disabled,
			UnavailableReason: sanitizeOutboundDisplay(opt.UnavailableReason, 200),
			Hint:              sanitizeOutboundDisplay(opt.Hint, 200),
		}
	}
	return out
}

func primaryOutboundOption(options []assistantwire.InboxOutboundOption, defaultSender proto.SenderKey) *assistantwire.InboxOutboundOption {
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

func preparedOutboundChatTitle(options []assistantwire.InboxOutboundOption, defaultSender proto.SenderKey) string {
	if defaultSender != "" {
		for _, opt := range options {
			if opt.Key == defaultSender && !opt.Disabled {
				if title := sanitizeOutboundDisplay(opt.ResolvedName, maxOutboundChatTitleRunes); title != "" {
					return title
				}
				break
			}
		}
	}
	for _, opt := range options {
		if !opt.Disabled {
			if title := sanitizeOutboundDisplay(opt.ResolvedName, maxOutboundChatTitleRunes); title != "" {
				return title
			}
		}
	}
	if defaultSender != "" {
		for _, opt := range options {
			if opt.Key == defaultSender {
				if title := sanitizeOutboundDisplay(opt.ResolvedName, maxOutboundChatTitleRunes); title != "" {
					return title
				}
				break
			}
		}
	}
	for _, opt := range options {
		if title := sanitizeOutboundDisplay(opt.ResolvedName, maxOutboundChatTitleRunes); title != "" {
			return title
		}
	}
	return ""
}

func preparedOutboundScopeDisplay(l i18n.Lang, options []assistantwire.InboxOutboundOption, defaultSender proto.SenderKey, title string) string {
	primary := primaryOutboundOption(options, defaultSender)
	if primary == nil {
		return ""
	}
	if detail := sanitizeOutboundDisplay(primary.Detail, 160); detail != "" {
		return detail
	}
	name := sanitizeOutboundDisplay(primary.ResolvedName, maxOutboundChatTitleRunes)
	if name == "" {
		name = sanitizeOutboundDisplay(title, maxOutboundChatTitleRunes)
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

func preparedOutboundSenderDisplay(l i18n.Lang, options []assistantwire.InboxOutboundOption, defaultSender proto.SenderKey, fallbackIdentity string) string {
	if len(options) == 0 {
		return i18n.T(l, "assistant-outbound."+fallbackIdentity)
	}
	if defaultSender != "" {
		for _, opt := range options {
			if opt.Key == defaultSender && !opt.Disabled {
				if label := sanitizeOutboundDisplay(opt.Label, 80); label != "" {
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

func (s *Service) sendPreparedOutbound(ctx context.Context, chosen *assistantwire.InboxOutboundOption, channel, dispatchTarget, sendText, auditText, sendID string, mentions []connectorwire.OutboundMention, replyTo string, replyInThread bool, sendApproval outboundApproval) (bool, error) {
	auditTarget := dispatchTarget
	if sendApproval.Recipient != "" && chosen.ResolvedTarget != "" {
		auditTarget = chosen.ResolvedTarget
	}
	return s.auditedOutboundMessage(ctx, chosen.Connector, auditTarget, auditText, sendID, sendApproval, func() (outboundSendSettlement, error) {
		if sendApproval.Kind == "agent_communication" {
			// The caller holds standingMu. Audit persistence can outlast the
			// grant, so check again at the actual transport boundary.
			if _, err := s.agentCommunicationGrant(ctx, sendApproval.Machine, sendApproval.Session, sendApproval.ID, dispatchTarget, time.Now()); err != nil {
				return outboundSendSettlement{}, err
			}
			if s.outboundSendBlocked(ctx, sendApproval.Machine, sendApproval.Session) {
				return outboundSendSettlement{}, errors.New("this conversation cannot send outward messages")
			}
		}
		var out assistantwire.InboxOutboundSendResult
		if callErr := s.appCall(ctx, AppInbox, assistantwire.InboxOutboundSend, assistantwire.InboxOutboundSendParams{
			Connector:      chosen.Connector,
			OptionKey:      chosen.OptionKey,
			RequestKey:     sendID,
			Channel:        channel,
			Target:         dispatchTarget,
			ResolvedTarget: chosen.ResolvedTarget,
			Text:           sendText,
			Mentions:       mentions,
			ReplyTo:        replyTo,
			ReplyInThread:  replyInThread,
		}, &out); callErr != nil {
			return outboundSendSettlement{}, callErr
		}
		switch out.Outcome {
		case connectorwire.OutboundOutcomeSent:
			return outboundSendSettlement{
				messageRef:   out.MessageRef,
				recallAction: out.RecallAction,
				target:       out.Target,
			}, nil
		case connectorwire.OutboundOutcomeAlreadyDelivered:
			return outboundSendSettlement{
				already:      true,
				messageRef:   out.MessageRef,
				recallAction: out.RecallAction,
				target:       out.Target,
			}, nil
		case connectorwire.OutboundOutcomeRefused:
			reason := sanitizeOutboundDisplay(out.Reason, 240)
			if reason == "" {
				return outboundSendSettlement{}, errOutboundSendRefused
			}
			return outboundSendSettlement{}, fmt.Errorf("%w: %s", errOutboundSendRefused, reason)
		case connectorwire.OutboundOutcomeUnavailable:
			reason := sanitizeOutboundDisplay(out.Reason, 240)
			if reason == "" {
				return outboundSendSettlement{}, errOutboundSendUnavailable
			}
			return outboundSendSettlement{}, fmt.Errorf("%w: %s", errOutboundSendUnavailable, reason)
		default:
			reason := sanitizeOutboundDisplay(out.Reason, 240)
			if reason == "" {
				return outboundSendSettlement{}, errors.New("outbound delivery outcome is unknown")
			}
			return outboundSendSettlement{}, errors.New(reason)
		}
	})
}

func (s *Service) toolMessageSend(ctx context.Context, machine, session string, raw json.RawMessage) (string, error) {
	var in messageSendInput
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&in); err != nil {
		return "", err
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return "", errors.New("message_send arguments must contain a single JSON object")
	}
	if !validOutboundChannel(in.Channel) || !validOutboundTarget(in.Target) ||
		!utf8.ValidString(in.Text) || strings.TrimSpace(in.Text) == "" ||
		len(in.Text) > maxOutboundMessageBytes || strings.TrimSpace(in.Key) == "" || len(in.Key) > 200 {
		return "", errors.New("a valid channel, target, text (1–16000 bytes), and stable idempotency_key are required")
	}
	if in.ReplyInThread && in.ReplyTo == "" {
		return "", errors.New("reply_in_thread requires reply_to")
	}
	if in.ReplyTo != "" && !validOutboundToken(in.ReplyTo, 200) {
		return "", errors.New("reply_to must be a valid message ID without spaces or control characters")
	}
	if in.SourceAccount != "" && !validOutboundToken(in.SourceAccount, 128) {
		return "", errors.New("source_account must be a valid account identifier without spaces or control characters")
	}
	prepared, err := prepareOutboundMessage(in.Text, in.Mentions)
	if err != nil {
		return "", err
	}
	if strings.TrimSpace(prepared.wireText) == "" || len(prepared.wireText) > maxOutboundMessageBytes {
		return "", errors.New("a valid channel, target, text (1–16000 bytes), and stable idempotency_key are required")
	}
	if s.outboundSendBlocked(ctx, machine, session) {
		return "", errors.New("this conversation cannot send outward messages")
	}
	plainBotGroupRequest := in.Channel == "larkcli" && validMessageChat(in.Target) &&
		in.ReplyTo == "" && !in.ReplyInThread && in.SourceAccount == ""
	standingBotGroupReply := in.Channel == "larkcli" && validMessageChat(in.Target) &&
		in.ReplyTo != "" && validLarkReplyMessageID(in.ReplyTo) && in.SourceAccount == ""
	standingBotGroupRequest := plainBotGroupRequest || standingBotGroupReply

	sendID := "outbound:" + namedClientID(machine+"\n"+session+"\n"+in.Key)
	// Read the default under the same lock as identity changes and the grant.
	s.standingMu.Lock()
	identity, err := s.outboundIdentity(ctx)
	if err != nil {
		s.standingMu.Unlock()
		return "", err
	}
	a := outboundApproval{Scenario: "assistant_message", Identity: identity, Machine: machine, Session: session}
	// Serialize revocation and identity changes with the final grant check and send.
	// Never hold this lock while waiting for a manual approval.
	var grant *StandingAuthorization
	if standingBotGroupRequest && identity == "bot" {
		grant, err = s.messageGrant(ctx, in.Channel, in.Target, a.Scenario, identity)
		if err != nil {
			s.standingMu.Unlock()
			return "", err
		}
	}
	s.standingMu.Unlock()

	var (
		inboxCfg     assistantwire.InboxConfig
		cfgErr       error
		cfgLoaded    bool
		loadFreshCfg = func(c context.Context) (*assistantwire.InboxVisibilityConfig, error) {
			if !cfgLoaded {
				inboxCfg, cfgErr = s.inboxConfigFresh(c)
				cfgLoaded = true
			}
			return inboxCfg.Visibility, cfgErr
		}
	)

	needsPrivacyReview := (grant != nil || s.autonomousOrchestration(ctx)) && s.outboundPrivacyNeedsOwner(ctx, prepared.wireText)
	if grant != nil && !needsPrivacyReview {
		visCfg, vErr := loadFreshCfg(ctx)
		if vErr != nil {
			return "", i18n.Err("assistant-outbound.prepare_failed")
		}
		if outboundTargetExcludedByVisibility(visCfg, in.Channel, "larkcli", in.Target, in.Target, "", connectorwire.OutboundChatScopeGroup) {
			return "", i18n.Err("assistant-outbound.larkcli_chat_excluded")
		}
		// Probe only larkcli (never external plugins) so CapOutboundSend-capable
		// larkcli verifies ChatScope == group before any automatic standing send.
		// Any prepare error, empty options on a CapOutboundSend connector, or
		// non-group scope fails closed into the manual approval card.
		botPrep, botPrepErr := s.prepareOutboundRequest(ctx, assistantwire.InboxOutboundPrepareParams{
			Connector:       "larkcli",
			Channel:         in.Channel,
			Target:          in.Target,
			Text:            prepared.editableText,
			Mentions:        preparedOutboundMentions(prepared.bindings),
			DefaultIdentity: connectorwire.OutboundIdentityBot,
			ReplyTo:         in.ReplyTo,
			ReplyInThread:   in.ReplyInThread,
		})
		switch {
		case botPrepErr != nil:
			// Fail closed out of automatic standing send into manual approval.
		case !botPrep.HasCapOutboundSend && len(botPrep.Options) == 0:
			if in.ReplyTo != "" || in.ReplyInThread {
				// Legacy connectorReply cannot carry native reply_to/reply_in_thread
				// or verify reply_to ownership; fail closed out of standing send.
				break
			}
			if visCfg != nil && visCfg.DirectChats && visCfg.AppliesTo("larkcli") {
				return "", i18n.Err("assistant-outbound.larkcli_chat_excluded")
			}
			s.standingMu.Lock()
			defer s.standingMu.Unlock()
			if s.outboundSendBlocked(ctx, machine, session) {
				return "", errors.New("this conversation cannot send outward messages")
			}
			a.ID, a.Kind = grant.ID, "standing_authorization"
			ctx = context.WithValue(ctx, outboundApprovalKey{}, a)
			already, err := s.connectorReply(ctx, in.Channel, connectorMessage(in.Target, prepared.wireText), sendID)
			if err != nil {
				return "", err
			}
			if already {
				return "", i18n.Err("assistant-outbound.already_delivered")
			}
			return `{"sent":true}`, nil
		case len(botPrep.Options) > 0:
			if chosenBot, scopeOK := compositeBotOption(botPrep.Options, in.Target); chosenBot != nil && scopeOK {
				if outboundAnyAliasExcludedByChats(visCfg, in.Channel, in.Target, botPrep.CanonicalTargets, botPrep.Options) ||
					outboundAnyOptionReportsDM(visCfg, in.Channel, botPrep.Options) ||
					outboundTargetExcludedByVisibility(visCfg, in.Channel, chosenBot.Connector, in.Target, chosenBot.DispatchTarget, chosenBot.ResolvedTarget, chosenBot.ChatScope) {
					return "", i18n.Err("assistant-outbound.larkcli_chat_excluded")
				}
				if in.ReplyTo != "" {
					// Lark's reply API delivers to the chat owning reply_to rather than
					// in.Target. Positively verify outside standingMu that reply_to
					// belongs to in.Target; any mismatch or lookup failure fails closed
					// into manual approval (never auto-send, never drop reply_to).
					if !optionSupportsNativeReply(*chosenBot, in.Target, in.ReplyTo) ||
						!s.verifyOutboundReplyTarget(ctx, in.Channel, "bot", in.Target, in.ReplyTo) {
						break
					}
				}
				s.standingMu.Lock()
				if s.outboundSendBlocked(ctx, machine, session) {
					s.standingMu.Unlock()
					return "", errors.New("this conversation cannot send outward messages")
				}
				curIdentity, idErr := s.outboundIdentity(ctx)
				if idErr != nil {
					s.standingMu.Unlock()
					return "", idErr
				}
				curGrant, gErr := s.messageGrant(ctx, in.Channel, in.Target, a.Scenario, curIdentity)
				if gErr != nil {
					s.standingMu.Unlock()
					return "", gErr
				}
				if curIdentity == "bot" && curGrant != nil && curGrant.ID == grant.ID {
					sendApproval := a
					sendApproval.ID = curGrant.ID
					sendApproval.Kind = "standing_authorization"
					sendApproval.Identity = "bot"
					sendApproval.SelectedSender = string(chosenBot.Key)
					sendApproval.ReplyTo = in.ReplyTo
					sendApproval.ReplyInThread = in.ReplyInThread
					dispatchTarget := chosenBot.DispatchTarget
					if dispatchTarget == "" {
						dispatchTarget = in.Target
					}
					already, sendErr := s.sendPreparedOutbound(ctx, chosenBot, in.Channel, dispatchTarget, prepared.wireText, prepared.wireText, sendID, preparedOutboundMentions(prepared.bindings), in.ReplyTo, in.ReplyInThread, sendApproval)
					s.standingMu.Unlock()
					if sendErr != nil {
						return "", sendErr
					}
					if already {
						return "", i18n.Err("assistant-outbound.already_delivered")
					}
					return `{"sent":true}`, nil
				}
				s.standingMu.Unlock()
				return "", i18n.Err("assistant-outbound.scope_changed")
			}
			// Non-group ChatScope (e.g., oc_ DM) or disabled bot fails closed
			// out of automatic standing send into the manual approval card.
		}
	}

	var (
		prepOptions          []assistantwire.InboxOutboundOption
		prepCanonicalTargets []string
		prepHasCapOutbound   bool
		prepErr              error
		prepLoaded           bool
		replyPreview         string
	)
	prepParams := func(defaultID string) assistantwire.InboxOutboundPrepareParams {
		return assistantwire.InboxOutboundPrepareParams{
			Channel:         in.Channel,
			Target:          in.Target,
			Text:            prepared.editableText,
			Mentions:        preparedOutboundMentions(prepared.bindings),
			DefaultIdentity: connectorwire.OutboundIdentity(defaultID),
			ReplyTo:         in.ReplyTo,
			ReplyInThread:   in.ReplyInThread,
			SourceAccount:   in.SourceAccount,
		}
	}

	if plainBotGroupRequest && grant == nil && identity == "bot" {
		if _, matched := s.hasCompositeOneShot(machine, session, in.Channel, identity, in.Target, prepared.wireText); matched {
			prepRes, err := s.prepareOutboundRequest(ctx, prepParams(identity))
			prepOptions, prepErr, prepLoaded = prepRes.Options, err, true
			prepCanonicalTargets = prepRes.CanonicalTargets
			prepHasCapOutbound = prepRes.HasCapOutboundSend
			replyPreview = prepRes.ReplyPreview
			chosenBot, scopeOK := compositeBotOption(prepOptions, in.Target)
			if err == nil && len(prepOptions) > 0 && chosenBot != nil && scopeOK {
				visCfg, vErr := loadFreshCfg(ctx)
				if vErr != nil {
					return "", i18n.Err("assistant-outbound.prepare_failed")
				}
				if outboundAnyAliasExcludedByChats(visCfg, in.Channel, in.Target, prepCanonicalTargets, prepOptions) ||
					outboundAnyOptionReportsDM(visCfg, in.Channel, prepOptions) ||
					outboundTargetExcludedByVisibility(visCfg, in.Channel, chosenBot.Connector, in.Target, chosenBot.DispatchTarget, chosenBot.ResolvedTarget, chosenBot.ChatScope) {
					return "", i18n.Err("assistant-outbound.larkcli_chat_excluded")
				}
				needsPrivacyReview = s.outboundPrivacyNeedsOwner(ctx, prepared.wireText)
				if !needsPrivacyReview {
					var (
						consumed    compositeOneShotGrant
						hasConsumed bool
					)
					s.standingMu.Lock()
					if s.outboundSendBlocked(ctx, machine, session) {
						s.standingMu.Unlock()
						return "", errors.New("this conversation cannot send outward messages")
					}
					curIdentity, idErr := s.outboundIdentity(ctx)
					if idErr != nil {
						s.standingMu.Unlock()
						return "", idErr
					}
					if curIdentity == "bot" {
						consumed, hasConsumed = s.consumeCompositeOneShot(machine, session, in.Channel, curIdentity, in.Target, prepared.wireText)
					} else {
						identity = curIdentity
						a.Identity = curIdentity
						prepLoaded = false
					}
					s.standingMu.Unlock()
					if hasConsumed {
						sendApproval := a
						sendApproval.ID = consumed.ID
						sendApproval.Kind = outboundApprovalCompositeOneShot
						sendApproval.Decision = consumed.DecisionID
						sendApproval.Todo = consumed.TodoID
						sendApproval.Identity = "bot"
						sendApproval.SelectedSender = string(chosenBot.Key)
						dispatchTarget := chosenBot.DispatchTarget
						if dispatchTarget == "" {
							dispatchTarget = in.Target
						}
						already, sendErr := s.sendPreparedOutbound(ctx, chosenBot, in.Channel, dispatchTarget, prepared.wireText, prepared.wireText, sendID, preparedOutboundMentions(prepared.bindings), "", false, sendApproval)
						if sendErr != nil {
							return "", sendErr
						}
						if already {
							return "", i18n.Err("assistant-outbound.already_delivered")
						}
						return `{"sent":true}`, nil
					}
				}
			}
		}
	}

	if !prepLoaded {
		prepRes, err := s.prepareOutboundRequest(ctx, prepParams(identity))
		prepOptions, prepErr = prepRes.Options, err
		prepCanonicalTargets = prepRes.CanonicalTargets
		prepHasCapOutbound = prepRes.HasCapOutboundSend
		replyPreview = prepRes.ReplyPreview
	}
	if !plainBotGroupRequest && prepErr != nil {
		return "", i18n.Err("assistant-outbound.prepare_failed")
	}

	visCfg, vErr := loadFreshCfg(ctx)
	if vErr != nil {
		return "", i18n.Err("assistant-outbound.prepare_failed")
	}
	lang := s.lang(ctx)
	suppressReplyPreview := false
	if outboundAnyAliasExcludedByChats(visCfg, in.Channel, in.Target, prepCanonicalTargets, prepOptions) {
		return "", i18n.Err("assistant-outbound.larkcli_chat_excluded")
	}
	if len(prepOptions) == 0 {
		if outboundTargetExcludedByVisibility(visCfg, in.Channel, in.Channel, in.Target, in.Target, "", connectorwire.OutboundChatScopeUnknown) {
			return "", i18n.Err("assistant-outbound.larkcli_chat_excluded")
		}
	} else {
		if outboundAnyOptionReportsDM(visCfg, in.Channel, prepOptions) {
			return "", i18n.Err("assistant-outbound.larkcli_chat_excluded")
		}
		hasVerifiedGroup := false
		for _, opt := range prepOptions {
			if !opt.Disabled && opt.ChatScope == connectorwire.OutboundChatScopeGroup {
				hasVerifiedGroup = true
				break
			}
		}
		excludedReason := i18n.T(lang, "assistant-outbound.larkcli_chat_excluded")
		excludedCount := 0
		for i := range prepOptions {
			if !outboundVisibilityApplies(visCfg, in.Channel, prepOptions[i].Connector) {
				continue
			}
			// Preserve an already-disabled unknown-scope option's honest reason
			// (e.g. larkcli requiring an oc_ chat ID for a numeric feedId) when
			// another enabled option has positively verified the chat as a group.
			if visCfg != nil && visCfg.DirectChats &&
				prepOptions[i].Disabled &&
				prepOptions[i].ChatScope == connectorwire.OutboundChatScopeUnknown &&
				hasVerifiedGroup {
				continue
			}
			if outboundTargetExcludedByVisibility(visCfg, in.Channel, prepOptions[i].Connector, in.Target, prepOptions[i].DispatchTarget, prepOptions[i].ResolvedTarget, prepOptions[i].ChatScope) {
				prepOptions[i].Disabled = true
				prepOptions[i].UnavailableReason = excludedReason
				prepOptions[i].ResolvedName = ""
				prepOptions[i].Detail = ""
				prepOptions[i].Hint = ""
				excludedCount++
			}
		}
		if excludedCount > 0 {
			replyPreview = ""
			suppressReplyPreview = true
		}
		if excludedCount == len(prepOptions) {
			return "", i18n.Err("assistant-outbound.larkcli_chat_excluded")
		}
	}

	if !validMessageChat(in.Target) {
		unresolvedReason := i18n.T(lang, "assistant-outbound.target_unresolved")
		for i := range prepOptions {
			if !prepOptions[i].Disabled && !hasVerifiedOutboundName(prepOptions[i], in.Target) {
				prepOptions[i].Disabled = true
				prepOptions[i].UnavailableReason = unresolvedReason
				prepOptions[i].Hint = ""
			}
		}
	}

	if in.ReplyTo != "" {
		if in.ReplyInThread {
			threadReason := i18n.T(lang, "assistant-outbound.larkcli_cross_channel_thread_unsupported")
			for i := range prepOptions {
				if !prepOptions[i].Disabled && !optionSupportsNativeReply(prepOptions[i], in.Target, in.ReplyTo) {
					prepOptions[i].Disabled = true
					prepOptions[i].UnavailableReason = threadReason
					prepOptions[i].Hint = ""
				}
			}
		}
		hasNativeReply := false
		for _, opt := range prepOptions {
			if optionSupportsNativeReply(opt, in.Target, in.ReplyTo) {
				hasNativeReply = true
				break
			}
		}
		if !hasNativeReply {
			if reason := firstDisabledOutboundReason(prepOptions, in.Channel); reason != "" {
				return "", errors.New(reason)
			}
			return "", i18n.Err("assistant-outbound.reply_target_unverified")
		}
	}

	if !plainBotGroupRequest && len(prepOptions) == 0 {
		return "", i18n.Err("assistant-outbound.no_sender_available")
	}
	if len(prepOptions) > 0 && !hasEnabledOutboundOption(prepOptions) {
		if reason := firstDisabledOutboundReason(prepOptions, in.Channel); reason != "" {
			return "", errors.New(reason)
		}
		return "", i18n.Err("assistant-outbound.no_sender_available")
	}

	defaultSender := chooseMessageSendDefaultSender(prepOptions, in.Channel, in.Target, in.ReplyTo, in.SourceAccount, identity)
	chatTitle := preparedOutboundChatTitle(prepOptions, defaultSender)
	if chatTitle == "" && validMessageChat(in.Target) {
		chatTitle = s.lookupOutboundChatTitle(ctx, in.Channel, in.Target)
	}
	if in.ReplyTo != "" && replyPreview == "" && !suppressReplyPreview {
		replyPreview = s.lookupInboxReplyPreview(in.Channel, in.Target, in.ReplyTo, visCfg)
	}
	targetDisplay := formatOutboundTarget(lang, in.Target, chatTitle)
	scopeDisplay := preparedOutboundScopeDisplay(lang, prepOptions, defaultSender, chatTitle)
	senderDisplay := preparedOutboundSenderDisplay(lang, prepOptions, defaultSender, identity)
	boundMentions, plainMentions := effectiveOutboundPreviewMentions(in.Channel, prepOptions, defaultSender, prepared.bindings)
	summary := formatOutboundSendSummary(lang, outboundSendCardContext{
		channel:           in.Channel,
		targetDisplay:     targetDisplay,
		scopeDisplay:      scopeDisplay,
		senderDisplay:     senderDisplay,
		replyTo:           in.ReplyTo,
		replyInThread:     in.ReplyInThread,
		replyPreview:      replyPreview,
		boundMentions:     boundMentions,
		plainTextMentions: plainMentions,
	}, prepared)
	if needsPrivacyReview {
		summary = i18n.T(lang, "assistant-outbound.privacy_review") + "\n\n" + summary
	}
	now := time.Now().UTC()
	a.ID, a.Kind = "ix_"+randomHex(6), "card"

	var (
		applyMu      sync.Mutex
		appliedOK    bool
		applyFailure error
		declineOnce  sync.Once
	)
	recordFailure := func(err error) {
		applyMu.Lock()
		applyFailure = err
		applyMu.Unlock()
	}
	durableMeta := messageSendDurableMeta{
		SendID:               sendID,
		Identity:             identity,
		Scenario:             a.Scenario,
		PlainBotGroupRequest: plainBotGroupRequest,
		NeedsPrivacyReview:   needsPrivacyReview,
		PrepHasCapOutbound:   prepHasCapOutbound,
		PrepErr:              prepErr != nil,
		DefaultSender:        defaultSender,
		PrepOptions:          prepOptions,
		PrepCanonicalTargets: prepCanonicalTargets,
	}
	recordDecline := func(declineCtx context.Context) {
		declineOnce.Do(func() {
			s.recordMessageSendDecline(declineCtx, machine, session, a.ID, in, durableMeta)
		})
	}

	var suggestion *proto.RuleSuggestion
	if plainBotGroupRequest && prepErr == nil && grant == nil && !needsPrivacyReview && ruleMessageSendEligible(in.Channel, in.Target, a.Scenario, identity) {
		botGroupDefault := !prepHasCapOutbound && len(prepOptions) == 0
		for _, opt := range prepOptions {
			if opt.Key == defaultSender && !opt.Disabled &&
				opt.Connector == "larkcli" &&
				opt.Identity == connectorwire.OutboundIdentityBot &&
				opt.ChatScope == connectorwire.OutboundChatScopeGroup &&
				(opt.DispatchTarget == "" || opt.DispatchTarget == in.Target) {
				botGroupDefault = true
				break
			}
		}
		if botGroupDefault {
			suggestion = s.messageSendRuleSuggestion(ctx, in.Channel, in.Target, a.Scenario, identity, lang)
		}
	}

	ix := proto.Interaction{
		ID:            a.ID,
		MachineID:     machine,
		SessionID:     session,
		Kind:          proto.IxPermission,
		ToolName:      "message_send",
		SessionTitle:  "Persona",
		OutwardWrite:  true,
		Private:       needsPrivacyReview,
		DecisionClass: proto.DecisionOutward,
		Summary:       summary,
		EditableText:  prepared.editableText,
		SenderOptions: toProtoSenderOptions(prepOptions),
		DefaultSender: defaultSender,
		Suggestion:    suggestion,
		CreatedAt:     now,
		ExpiresAt:     now.Add(settingCardWait),
	}
	replacement := messageSendReplacementScope(machine, session, in)
	deniedText := "the owner did not approve: nothing was sent."
	unansweredText := "the approval was closed or unanswered before the owner decided: nothing was sent. Do not assume the owner declined and do not retry automatically."
	op := approvalops.Operation{
		Replacement: replacement,
		Denied:      deniedText,
		Unanswered:  unansweredText,
		Durable:     buildMessageSendDurable(machine, session, in, durableMeta, ix, replacement, deniedText, unansweredText),
		Discard: func(discardCtx context.Context, status string) {
			if status == "denied" {
				recordDecline(discardCtx)
			}
		},
		Apply: func(applyCtx context.Context, res proto.Resolution) (string, error) {
			out, applyErr := s.applyPreparedMessageSend(applyCtx, machine, session, ix.ID, in, durableMeta, prepared, res, recordFailure)
			if applyErr != nil {
				return "", applyErr
			}
			applyMu.Lock()
			appliedOK = true
			applyMu.Unlock()
			return out, nil
		},
	}

	outcome, err := s.waitPreparedCard(ctx, ix, op)
	if outcome.Clarifying {
		return outcome.Text, nil
	}
	if err != nil {
		return "", err
	}
	applyMu.Lock()
	ok := appliedOK
	failure := applyFailure
	applyMu.Unlock()
	if ok {
		return outcome.Text, nil
	}
	if failure != nil {
		return "", failure
	}
	if strings.HasPrefix(outcome.Text, op.Denied) {
		recordDecline(ctx)
	}
	return "", errors.New(outcome.Text)
}
