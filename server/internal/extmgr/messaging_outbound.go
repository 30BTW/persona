package extmgr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/outboundtext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/voicelint"
)

const (
	messagingOutboundIdentitySettingKey = "assistant.outbound_identity"

	maxMessagingOutboundBodyBytes = 64 << 10
	maxMessagingOutboundClientLen = 128
	maxMessagingSenderKeyBytes    = 200
)

type messagingOutboundRequest struct {
	SelectedSender proto.SenderKey                 `json:"selected_sender"`
	Text           string                          `json:"text"`
	ClientKey      string                          `json:"client_id"`
	Account        string                          `json:"account,omitempty"`
	ReplyTo        string                          `json:"reply_to,omitempty"`
	Thread         bool                            `json:"thread,omitempty"`
	Mentions       []connectorwire.OutboundMention `json:"mentions,omitempty"`
}

type messagingOutboundResponse struct {
	MessageRef      string                        `json:"message_ref,omitempty"`
	MessageRefAlias string                        `json:"message_id,omitempty"`
	Already         bool                          `json:"already,omitempty"`
	Outcome         connectorwire.OutboundOutcome `json:"outcome"`
	Connector       string                        `json:"connector,omitempty"`
	LedgerRow       int64                         `json:"ledger_row,omitempty"`
}

type messagingOutboundAuditStore interface {
	sendStore
	RecordSentAsUser(ctx context.Context, s db.SentAsUser) (int64, error)
}

type messagingSendStateReader interface {
	SendState(ctx context.Context, id string) (string, error)
}

type messagingOutboundSettlementStore interface {
	SetSentAsUserSettlement(ctx context.Context, id int64, outcome, messageRef, action string, targetMerge map[string]string) error
}

type messagingOutboundOutcomeStore interface {
	SetSentAsUserOutcome(ctx context.Context, id int64, outcome string) error
}

var (
	_ messagingOutboundAuditStore      = (*db.DB)(nil)
	_ messagingSendStateReader         = (*db.DB)(nil)
	_ messagingOutboundSettlementStore = (*db.DB)(nil)
	_ messagingOutboundOutcomeStore    = (*db.DB)(nil)
)

func (h *Manager) messagingOwnerOutboundIdentity(ctx context.Context) string {
	identity := "bot"
	if h.store != nil {
		var stored string
		if found, err := h.store.Setting(ctx, messagingOutboundIdentitySettingKey, &stored); err != nil {
			return ""
		} else if found {
			identity = stored
		}
	}
	if identity != "bot" && identity != "user" {
		return ""
	}
	return identity
}

func validateMessagingOutboundPath(r *http.Request) (source, convID string, ok bool) {
	if dotSegment(r.URL.EscapedPath()) {
		return "", "", false
	}
	rawSource := r.PathValue("source")
	rawID := r.PathValue("id")
	source = sanitizeOutboundCanonicalTarget(rawSource)
	convID = sanitizeOutboundCanonicalTarget(rawID)
	if source == "" || source != rawSource || len(source) > maxOutboundChannelBytes {
		return "", "", false
	}
	if convID == "" || convID != rawID {
		return "", "", false
	}
	return source, convID, true
}

func parseMessagingThreadParam(raw string) (bool, bool) {
	switch raw {
	case "", "0", "false":
		return false, true
	case "1", "true":
		return true, true
	default:
		return false, false
	}
}

// serveMessagingSenders handles
// GET /api/v1/messaging/{source}/conversations/{id}/senders.
func (h *Manager) serveMessagingSenders(w http.ResponseWriter, r *http.Request) {
	if !byUsersOwnHand(r.Context()) {
		writeErrCode(w, http.StatusForbidden, codeMessagingWriteNeedsDevice, errMessagingWriteNeedsDevice)
		return
	}
	source, convID, ok := validateMessagingOutboundPath(r)
	if !ok {
		writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("invalid messaging source or conversation id"))
		return
	}
	q := r.URL.Query()
	rawAccount := q.Get("account")
	account := ""
	if rawAccount != "" {
		account = sanitizeOutboundSourceAccount(rawAccount)
		if account == "" || account != rawAccount {
			writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("invalid account parameter"))
			return
		}
	}
	rawReplyTo := q.Get("reply_to")
	replyTo := ""
	if rawReplyTo != "" {
		replyTo = sanitizeOutboundReplyTo(rawReplyTo)
		if replyTo == "" || replyTo != rawReplyTo {
			writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("invalid reply_to parameter"))
			return
		}
	}
	replyInThread, threadOK := parseMessagingThreadParam(q.Get("thread"))
	if !threadOK {
		writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("thread must be 0 or 1"))
		return
	}
	if replyInThread && replyTo == "" {
		writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("reply_to is required when thread is true"))
		return
	}
	ownerIdentity := h.messagingOwnerOutboundIdentity(r.Context())
	lang := i18n.OfWriter(w)
	res, err := h.outboundPrepare(i18n.With(r.Context(), lang), assistantwire.InboxOutboundPrepareParams{
		Channel:         source,
		Target:          convID,
		DefaultIdentity: connectorwire.OutboundIdentity(ownerIdentity),
		ReplyTo:         replyTo,
		ReplyInThread:   replyInThread,
		SourceAccount:   account,
	})
	if err != nil {
		writeErrCode(w, http.StatusBadRequest, "bad_request", err)
		return
	}
	outboundvoice.EnforceCrossChannelThreadGuard(res.Options, source, replyInThread, lang)
	opts := outboundvoice.ToProtoSenderOptions(res.Options, sanitizeOutboundDisplay)
	if opts == nil {
		opts = []proto.SenderOption{}
	}
	writeJSON(w, assistantwire.InboxSendersResponse{
		Options:       opts,
		DefaultSender: outboundvoice.ChooseInboxDefaultSender(res.Options, source, account, ownerIdentity),
	})
}

func messagingOutboundRequestKey(source, convID, clientID string) string {
	sum := sha256.Sum256([]byte("messaging-outbound\x00" + source + "\x00" + convID + "\x00" + clientID))
	return "msgout:" + hex.EncodeToString(sum[:16])
}

// serveMessagingOutbound handles
// POST /api/v1/messaging/{source}/conversations/{id}/outbound.
// Strictly gated by refuseMessagingWrite (user's own signed-in device only),
// pre-prepare persistent receipt check, live server-side prepare whitelist
// validation, single-channel dispatch with zero fallback, and atomic
// SentAsUser + sent_messages settlement for recall parity.
func (h *Manager) serveMessagingOutbound(w http.ResponseWriter, r *http.Request) {
	if h.drQuarantined() {
		writeErrCode(w, http.StatusServiceUnavailable, assistantwire.CodeDRQuarantined, errors.New("manager is in disaster-recovery quarantine safe mode"))
		return
	}
	if refuseMessagingWrite(w, r) {
		return
	}
	source, convID, ok := validateMessagingOutboundPath(r)
	if !ok {
		writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("invalid messaging source or conversation id"))
		return
	}
	var in messagingOutboundRequest
	if err := decodeJSONBody(w, r, &in, maxMessagingOutboundBodyBytes); err != nil {
		writeBodyErr(w, err, errors.New("invalid outbound message body"))
		return
	}
	lang := i18n.OfWriter(w)
	selectedRaw := string(in.SelectedSender)
	if cleanSel := sanitizeOutboundNoSpaceToken(selectedRaw, maxMessagingSenderKeyBytes); cleanSel == "" || cleanSel != selectedRaw {
		writeErrorBody(w, http.StatusBadRequest, map[string]any{
			"code":      "invalid_sender_selection",
			"error":     i18n.T(lang, "assistant-outbound.invalid_sender_selection"),
			"delivered": "none",
			"retryable": false,
		})
		return
	}
	rawClientID := in.ClientKey
	clientID := sanitizeOutboundNoSpaceToken(rawClientID, maxMessagingOutboundClientLen)
	if clientID == "" || clientID != rawClientID {
		writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("client_id is required"))
		return
	}
	account := ""
	if in.Account != "" {
		account = sanitizeOutboundSourceAccount(in.Account)
		if account == "" || account != in.Account {
			writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("invalid account"))
			return
		}
	}
	replyTo := ""
	if in.ReplyTo != "" {
		replyTo = sanitizeOutboundReplyTo(in.ReplyTo)
		if replyTo == "" || replyTo != in.ReplyTo {
			writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("invalid reply_to"))
			return
		}
	}
	if in.Thread && replyTo == "" {
		writeErrCode(w, http.StatusBadRequest, "bad_request", errors.New("reply_to is required when thread is true"))
		return
	}
	mentions := make([]connectorwire.InboxMention, len(in.Mentions))
	for i, m := range in.Mentions {
		mentions[i] = connectorwire.InboxMention{ID: connectorwire.MentionUserID(m.Ref), Name: m.Name}
	}
	msg, survivingMentions, err := outboundtext.PrepareInboxOutboundPayload(in.Text, mentions)
	if err != nil {
		writeErrCode(w, http.StatusBadRequest, "bad_request", err)
		return
	}

	st, ok := h.store.(messagingOutboundAuditStore)
	if !ok {
		writeErrorBody(w, http.StatusServiceUnavailable, map[string]any{
			"code":      assistantwire.CodeInboxSendUnrecorded,
			"error":     i18n.T(lang, "inbox-errors.send_unrecorded"),
			"delivered": "none",
			"retryable": true,
		})
		return
	}

	requestKey := messagingOutboundRequestKey(source, convID, clientID)
	claimKey := "messaging-outbound:" + requestKey
	// Check existing persistent send receipt BEFORE running outboundPrepare so a
	// previously delivered or uncertain intent is never misreported as
	// delivered: "none" when a sender later becomes unavailable or changes.
	if sr, ok := h.store.(messagingSendStateReader); ok {
		prevState, stateErr := sr.SendState(r.Context(), claimKey)
		if stateErr != nil {
			writeErrorBody(w, http.StatusServiceUnavailable, map[string]any{
				"code":      assistantwire.CodeInboxSendUnrecorded,
				"error":     i18n.T(lang, "inbox-errors.send_unrecorded"),
				"delivered": "none",
				"retryable": true,
			})
			return
		}
		if prevState == db.SendStateDelivered {
			writeJSON(w, messagingOutboundResponse{
				Already: true,
				Outcome: connectorwire.OutboundOutcomeAlreadyDelivered,
			})
			return
		}
		if prevState != "" {
			writeErrorBody(w, http.StatusBadGateway, map[string]any{
				"code":      assistantwire.CodeAssistantInDoubt,
				"error":     i18n.T(lang, "rpc-errors.in_doubt"),
				"delivered": "unknown",
				"retryable": false,
			})
			return
		}
	}

	// Live server-side whitelist verification before claiming send or calling transport.
	ownerIdentity := h.messagingOwnerOutboundIdentity(r.Context())
	prep, err := h.outboundPrepare(r.Context(), assistantwire.InboxOutboundPrepareParams{
		Channel:         source,
		Target:          convID,
		Text:            in.Text,
		Mentions:        survivingMentions,
		DefaultIdentity: connectorwire.OutboundIdentity(ownerIdentity),
		ReplyTo:         replyTo,
		ReplyInThread:   in.Thread,
		SourceAccount:   account,
	})
	if err != nil {
		writeErrorBody(w, http.StatusBadRequest, map[string]any{
			"code":      "invalid_sender_selection",
			"error":     i18n.T(lang, "assistant-outbound.invalid_sender_selection"),
			"delivered": "none",
			"retryable": false,
		})
		return
	}
	outboundvoice.EnforceCrossChannelThreadGuard(prep.Options, source, in.Thread, lang)
	var chosen *assistantwire.InboxOutboundOption
	for i := range prep.Options {
		if prep.Options[i].Key == in.SelectedSender {
			chosen = &prep.Options[i]
			break
		}
	}
	if chosen == nil || chosen.Disabled {
		writeErrorBody(w, http.StatusBadRequest, map[string]any{
			"code":      "invalid_sender_selection",
			"error":     i18n.T(lang, "assistant-outbound.invalid_sender_selection"),
			"delivered": "none",
			"retryable": false,
		})
		return
	}

	sendText, err := outboundtext.InboxSendText(msg, *chosen)
	if err != nil {
		writeErrCode(w, http.StatusBadRequest, "bad_request", err)
		return
	}
	state, err := st.ClaimSend(r.Context(), claimKey, "messaging", source+"/"+convID)
	if err != nil {
		writeErrorBody(w, http.StatusServiceUnavailable, map[string]any{
			"code":      assistantwire.CodeInboxSendUnrecorded,
			"error":     i18n.T(lang, "inbox-errors.send_unrecorded"),
			"delivered": "none",
			"retryable": true,
		})
		return
	}
	if state == db.SendStateDelivered {
		writeJSON(w, messagingOutboundResponse{
			Already: true,
			Outcome: connectorwire.OutboundOutcomeAlreadyDelivered,
		})
		return
	}
	if state != "" {
		writeErrorBody(w, http.StatusBadGateway, map[string]any{
			"code":      assistantwire.CodeAssistantInDoubt,
			"error":     i18n.T(lang, "rpc-errors.in_doubt"),
			"delivered": "unknown",
			"retryable": false,
		})
		return
	}

	dispatchTarget := chosen.DispatchTarget
	if dispatchTarget == "" {
		dispatchTarget = convID
	}
	sendReplyTo := replyTo
	if chosen.Connector != source {
		// Never forward a connector-private reply_to reference across
		// connectors. Plain quote-replies send as a new chat message;
		// reply_in_thread=true fails closed in outboundSend if ever reached.
		sendReplyTo = ""
	}
	accountScope := strings.TrimSpace(account)
	if accountScope == "" {
		accountScope = outboundvoice.ExtractOptionAccount(chosen.OptionKey)
	}
	if accountScope == "" {
		accountScope = "default"
	}
	p := principalOf(r.Context())
	marshal := func(v any) json.RawMessage { raw, _ := json.Marshal(v); return raw }
	targetMeta := map[string]string{
		"chat":          dispatchTarget,
		"identity":      string(chosen.Identity),
		"connector":     chosen.Connector,
		"account_scope": accountScope,
	}
	if kind, ok := connectorwire.TargetKindFromChatScope(chosen.ChatScope); ok {
		targetMeta["target_kind"] = string(kind)
	}
	if chosen.ResolvedTarget != "" {
		targetMeta["resolved_target"] = chosen.ResolvedTarget
	}
	if sendReplyTo != "" {
		targetMeta["reply_to"] = sendReplyTo
	}
	if in.Thread {
		targetMeta["reply_in_thread"] = "true"
		if sendReplyTo != "" {
			targetMeta["thread_id"] = sendReplyTo
		}
	}
	eventID := newSentEventID()
	through := map[string]string{
		"kind":              "user_direct",
		"surface":           "composer",
		"selected_sender":   string(chosen.Key),
		"outcome":           string(connectorwire.SendFactOutcomePending),
		"outbound_event_id": eventID,
		"boot_epoch":        outboundvoice.ProcessBootEpoch(),
		"claim_key":         claimKey,
	}
	origin := map[string]string{
		"device_id": p.ID,
	}
	auditText := cutRunes(cleanText(sendText), connector.SentTextMost)
	sentRow := db.SentAsUser{
		At:              sentLedgerNow(),
		Connector:       chosen.Connector,
		Action:          "message_send",
		Text:            auditText,
		Summary:         cutRunes(oneLine(cleanText(sendText)), sentSummaryMost),
		Target:          marshal(targetMeta),
		Origin:          marshal(origin),
		LetThrough:      marshal(through),
		OriginKind:      connectorwire.SentOriginDesktop,
		Authored:        proto.SentAuthoredOwner, // typed in the composer by the owner (#28305)
		OutboundEventID: connectorwire.OutboundEventID(eventID),
	}
	if strings.TrimSpace(auditText) != "" {
		sentRow.Lang = voicelint.DetectLanguage(auditText)
	}
	if chosen.Identity == connectorwire.OutboundIdentityUser &&
		chosen.ChatScope != connectorwire.OutboundChatScopeBotDM &&
		!outboundvoice.IsBotInviteOption(*chosen) &&
		!strings.EqualFold(chosen.OptionKey, string(connectorwire.OutboundIdentityBot)) &&
		!strings.HasPrefix(strings.ToLower(chosen.OptionKey), "bot:") {
		sentRow.PipelineVersion = connectorwire.SentVoicePipelineVersion
	}
	var (
		ledgerID int64
		existing bool
	)
	if is, ok := h.store.(sentIntentStore); ok {
		ledgerID, existing, err = is.RecordSentAsUserIntent(r.Context(), sentRow)
	} else {
		ledgerID, err = st.RecordSentAsUser(r.Context(), sentRow)
	}
	if err != nil {
		relCtx, relCancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
		_ = st.SettleSend(relCtx, claimKey, "")
		relCancel()
		writeErrorBody(w, http.StatusServiceUnavailable, map[string]any{
			"code":      assistantwire.CodeInboxSendUnrecorded,
			"error":     i18n.T(lang, "inbox-errors.send_unrecorded"),
			"delivered": "none",
			"retryable": true,
		})
		return
	}
	if existing {
		relCtx, relCancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
		_ = st.SettleSend(relCtx, claimKey, db.SendStateUnknown)
		relCancel()
		writeErrorBody(w, http.StatusBadGateway, map[string]any{
			"code":      assistantwire.CodeAssistantInDoubt,
			"error":     i18n.T(lang, "rpc-errors.in_doubt"),
			"delivered": "unknown",
			"retryable": false,
		})
		return
	}
	sentRow.ID = ledgerID
	releaseInFlight := outboundvoice.TrackInFlightSend(ledgerID)
	defer releaseInFlight()

	// Once transport begins, run to completion even if the caller disconnects
	// so audit and idempotency state stay consistent with external delivery.
	sendRes, sendErr := h.outboundSend(context.WithoutCancel(r.Context()), assistantwire.InboxOutboundSendParams{
		Connector:      chosen.Connector,
		OptionKey:      chosen.OptionKey,
		RequestKey:     requestKey,
		Channel:        source,
		Target:         dispatchTarget,
		ResolvedTarget: chosen.ResolvedTarget,
		Text:           sendText,
		Mentions:       survivingMentions,
		ReplyTo:        sendReplyTo,
		ReplyInThread:  in.Thread,
		AccountScope:   accountScope,
		ChatScope:      chosen.ChatScope,
	})

	auditOutcome := string(connectorwire.SendFactOutcomeOutcomeUnknown)
	sendState := db.SendStateUnknown
	ref := ""
	recallAction := ""
	var targetMerge map[string]string
	if sendErr == nil {
		switch sendRes.Outcome {
		case connectorwire.OutboundOutcomeSent:
			auditOutcome = string(connectorwire.SendFactOutcomeSent)
			sendState = db.SendStateDelivered
			ref = proto.CleanMessageRef(sendRes.MessageRef)
			recallAction = sendRes.RecallAction
			targetMerge = sendRes.Target
		case connectorwire.OutboundOutcomeAlreadyDelivered:
			auditOutcome = string(connectorwire.SendFactOutcomeAlreadyDelivered)
			sendState = db.SendStateDelivered
			ref = proto.CleanMessageRef(sendRes.MessageRef)
			recallAction = sendRes.RecallAction
			targetMerge = sendRes.Target
		case connectorwire.OutboundOutcomeRefused:
			auditOutcome = string(connectorwire.SendFactOutcomeRefused)
			sendState = ""
		case connectorwire.OutboundOutcomeUnavailable:
			auditOutcome = string(connectorwire.SendFactOutcomeUnavailable)
			sendState = ""
		default:
			auditOutcome = string(connectorwire.SendFactOutcomeOutcomeUnknown)
			sendState = db.SendStateUnknown
		}
	}

	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 10*time.Second)
	defer cancel()
	var (
		saveErr      error
		settledSeq   int64
		transitioned = true
	)
	if ss, ok := h.store.(sentSettlementSeqStore); ok {
		settledSeq, transitioned, saveErr = ss.SetSentAsUserSettlementSeq(saveCtx, ledgerID, auditOutcome, ref, recallAction, targetMerge)
	} else if ss, ok := h.store.(messagingOutboundSettlementStore); ok {
		saveErr = ss.SetSentAsUserSettlement(saveCtx, ledgerID, auditOutcome, ref, recallAction, targetMerge)
		settledSeq = ledgerID
	} else if os, ok := h.store.(messagingOutboundOutcomeStore); ok {
		saveErr = os.SetSentAsUserOutcome(saveCtx, ledgerID, auditOutcome)
		settledSeq = ledgerID
	}
	if saveErr != nil {
		h.logf("messaging outbound: settle audit row %d: %v", ledgerID, saveErr)
		_ = st.SettleSend(saveCtx, claimKey, db.SendStateUnknown)
		writeErrorBody(w, http.StatusBadGateway, map[string]any{
			"code":      assistantwire.CodeAssistantInDoubt,
			"error":     i18n.T(lang, "rpc-errors.in_doubt"),
			"delivered": "unknown",
			"retryable": false,
		})
		return
	}
	if settleErr := st.SettleSend(saveCtx, claimKey, sendState); settleErr != nil {
		h.logf("messaging outbound: settle send claim %s: %v", claimKey, settleErr)
		writeErrorBody(w, http.StatusBadGateway, map[string]any{
			"code":      assistantwire.CodeAssistantInDoubt,
			"error":     i18n.T(lang, "rpc-errors.in_doubt"),
			"delivered": "unknown",
			"retryable": false,
		})
		return
	}
	releaseInFlight()
	if transitioned {
		if len(targetMerge) > 0 {
			sentRow.Target = db.MergeSentAsUserTargetAddOnly(sentRow.Target, targetMerge)
		}
		sentRow.MessageRef = ref
		sentRow.SettledSeq = settledSeq
		through["outcome"] = auditOutcome
		sentRow.LetThrough = marshal(through)
		h.notifySendFact(sentRow, settledSeq)
	}

	if sendErr != nil {
		writeErrorBody(w, http.StatusBadGateway, map[string]any{
			"code":      assistantwire.CodeAssistantInDoubt,
			"error":     i18n.T(lang, "rpc-errors.in_doubt"),
			"delivered": "unknown",
			"retryable": false,
		})
		return
	}
	switch sendRes.Outcome {
	case connectorwire.OutboundOutcomeSent, connectorwire.OutboundOutcomeAlreadyDelivered:
		writeJSON(w, messagingOutboundResponse{
			MessageRef:      ref,
			MessageRefAlias: ref,
			Already:         sendRes.Outcome == connectorwire.OutboundOutcomeAlreadyDelivered,
			Outcome:         sendRes.Outcome,
			Connector:       chosen.Connector,
			LedgerRow:       ledgerID,
		})
	case connectorwire.OutboundOutcomeRefused:
		msg := sanitizeOutboundDisplay(sendRes.Reason, maxOutboundReasonRunes)
		if msg == "" {
			msg = i18n.T(lang, "assistant-outbound.outbound_send_refused")
		}
		writeErrorBody(w, http.StatusBadGateway, map[string]any{
			"code":      "outbound_send_refused",
			"error":     msg,
			"delivered": "none",
			"retryable": true,
		})
	case connectorwire.OutboundOutcomeUnavailable:
		msg := sanitizeOutboundDisplay(sendRes.Reason, maxOutboundReasonRunes)
		if msg == "" {
			msg = i18n.T(lang, "assistant-outbound.outbound_send_unavailable")
		}
		writeErrorBody(w, http.StatusServiceUnavailable, map[string]any{
			"code":      "outbound_send_unavailable",
			"error":     msg,
			"delivered": "none",
			"retryable": true,
		})
	default:
		writeErrorBody(w, http.StatusBadGateway, map[string]any{
			"code":      assistantwire.CodeAssistantInDoubt,
			"error":     i18n.T(lang, "rpc-errors.in_doubt"),
			"delivered": "unknown",
			"retryable": false,
		})
	}
}
