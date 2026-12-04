package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/keptwatch"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

const (
	quietMessageBodyMax   = 32 << 10 // 32 KiB JSON body limit
	quietMessageTextMost  = 4000     // runes, matching extEventBodyMost
	quietMessageTitleMost = 100      // runes, matching extEventNameMost
)

var quietIdempotencyRe = lazyre.New(`^[A-Za-z0-9][A-Za-z0-9_.:/-]{0,127}$`)

type quietCaller struct {
	rateKey      string
	defaultFrom  string
	defaultTitle string
	scoped       bool
	isExtension  bool
}

type quietMessageError struct {
	status     int
	code       string
	message    string
	retryAfter int
}

func (e *quietMessageError) Error() string { return e.message }

func (s *Service) quietMessageRoutes() {
	s.handle(assistantwire.RouteConversationQuietMessages, s.serveQuietMessage)
}

func (s *Service) authorizeQuietMessageHTTP(r *http.Request) (quietCaller, *quietMessageError) {
	role := r.Header.Get(RoleHeader)
	extID := strings.TrimSpace(r.Header.Get(ExtensionHeader))
	devID := strings.TrimSpace(r.Header.Get(assistantwire.DeviceIDHeader))
	devName := strings.TrimSpace(r.Header.Get(assistantwire.DeviceNameHeader))

	switch {
	case (role == "" || role == roleFull) && extID == "":
		return quietCaller{
			rateKey:      "api:" + cmp.Or(devID, "master"),
			defaultFrom:  "external:api",
			defaultTitle: "External",
		}, nil
	case role == roleExtension && extID != "":
		return quietCaller{
			rateKey:      "ext:" + extID,
			defaultFrom:  "external:ext:" + extID,
			defaultTitle: cmp.Or(devName, extID),
			scoped:       true,
			isExtension:  true,
		}, nil
	case role == roleScoped && extID == "":
		return quietCaller{
			rateKey:      "scoped:" + cmp.Or(devID, devName, "device"),
			defaultFrom:  "external:api",
			defaultTitle: cmp.Or(devName, "External"),
			scoped:       true,
		}, nil
	case role == roleAnswer || role == "readonly":
		return quietCaller{}, &quietMessageError{
			status:  http.StatusForbidden,
			code:    "full_access_required",
			message: "full access or conversations.quiet_write scope is required to post quiet messages",
		}
	default:
		return quietCaller{}, &quietMessageError{
			status:  http.StatusForbidden,
			code:    "permission_denied",
			message: "this credential cannot post quiet messages",
		}
	}
}

func (s *Service) serveQuietMessage(w http.ResponseWriter, r *http.Request) {
	caller, authErr := s.authorizeQuietMessageHTTP(r)
	if authErr != nil {
		writeQuietMessageError(w, authErr)
		return
	}
	var in assistantwire.QuietMessageRequest
	if err := decodeBody(w, r, &in, quietMessageBodyMax); err != nil {
		writeQuietMessageError(w, &quietMessageError{
			status:  http.StatusBadRequest,
			code:    "invalid_params",
			message: err.Error(),
		})
		return
	}
	res, qerr := s.postQuietMessage(r.Context(), r.PathValue("id"), in, caller)
	if qerr != nil {
		writeQuietMessageError(w, qerr)
		return
	}
	status := http.StatusAccepted
	if res.Deduplicated {
		status = http.StatusOK
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(res)
}

func writeQuietMessageError(w http.ResponseWriter, qerr *quietMessageError) {
	if qerr.retryAfter > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(qerr.retryAfter))
	}
	body := apierr.CodeBody(w, qerr.status, qerr.code, errors.New(qerr.message))
	if qerr.retryAfter > 0 {
		body["retry_after"] = qerr.retryAfter
	}
	apierr.WriteBody(w, qerr.status, body)
}

func (s *Service) postQuietMessage(ctx context.Context, rawTargetID string, in assistantwire.QuietMessageRequest, caller quietCaller) (assistantwire.QuietMessageReceipt, *quietMessageError) {
	text := keptwatch.Text(in.Text)
	if text == "" {
		return assistantwire.QuietMessageReceipt{}, &quietMessageError{
			status:  http.StatusBadRequest,
			code:    "invalid_params",
			message: "text is required",
		}
	}
	if utf8.RuneCountInString(text) > quietMessageTextMost {
		return assistantwire.QuietMessageReceipt{}, &quietMessageError{
			status:  http.StatusBadRequest,
			code:    "invalid_params",
			message: "text exceeds 4000 characters",
		}
	}
	fromTitle := keptwatch.Title(in.FromTitle)
	if utf8.RuneCountInString(fromTitle) > quietMessageTitleMost {
		return assistantwire.QuietMessageReceipt{}, &quietMessageError{
			status:  http.StatusBadRequest,
			code:    "invalid_params",
			message: "from_title exceeds 100 characters",
		}
	}
	idempotencyKey := strings.TrimSpace(in.IdempotencyKey)
	if idempotencyKey != "" && !quietIdempotencyRe.MatchString(idempotencyKey) {
		return assistantwire.QuietMessageReceipt{}, &quietMessageError{
			status:  http.StatusBadRequest,
			code:    "invalid_params",
			message: "idempotency_key must be 1..128 characters of [A-Za-z0-9_.:/-] starting with an alphanumeric character",
		}
	}
	fromMachine, fromSession := "", ""
	if in.FromSession != nil {
		fm := strings.TrimSpace(in.FromSession.MachineID.String())
		fs := strings.TrimSpace(in.FromSession.SessionID.String())
		if (fm == "") != (fs == "") {
			return assistantwire.QuietMessageReceipt{}, &quietMessageError{
				status:  http.StatusBadRequest,
				code:    "invalid_params",
				message: "from_session.machine_id and from_session.session_id must be supplied together",
			}
		}
		if fm != "" {
			if !validSessionID(fm) || !validSessionID(fs) {
				return assistantwire.QuietMessageReceipt{}, &quietMessageError{
					status:  http.StatusBadRequest,
					code:    "invalid_params",
					message: "from_session.machine_id or from_session.session_id is invalid",
				}
			}
			fromMachine = s.canonical(fm)
			fromSession = fs
		}
	}

	targetID := strings.TrimSpace(rawTargetID)
	if targetID == "" {
		return assistantwire.QuietMessageReceipt{}, &quietMessageError{
			status:  http.StatusBadRequest,
			code:    "invalid_params",
			message: "conversation id is required",
		}
	}
	cfg := s.settings(ctx)
	if targetID == "main" {
		if cfg.Main == "" {
			return assistantwire.QuietMessageReceipt{}, &quietMessageError{
				status:  http.StatusNotFound,
				code:    "conversation_not_found",
				message: "main conversation not found",
			}
		}
		targetID = cfg.Main
	}
	if d, known, ok := s.directionSnapshot(ctx, targetID); ok && known && d.Outside != nil {
		return assistantwire.QuietMessageReceipt{}, &quietMessageError{
			status:  http.StatusConflict,
			code:    "direction_no_conversation",
			message: "outside direction has no Persona conversation to receive quiet messages",
		}
	}

	machine, c, ok := s.findQuietTargetSession(ctx, targetID, cfg.mainRouteMachine())
	if !ok || machine == "" || !c.Assistant || c.PaneID != "" || c.IsDeleted() || c.Archived || s.isArchived(targetID) {
		return assistantwire.QuietMessageReceipt{}, &quietMessageError{
			status:  http.StatusNotFound,
			code:    "conversation_not_found",
			message: "conversation not found",
		}
	}
	if _, guest, gerr := s.guestOf(ctx, machine, targetID); gerr != nil || guest {
		return assistantwire.QuietMessageReceipt{}, &quietMessageError{
			status:  http.StatusNotFound,
			code:    "conversation_not_found",
			message: "conversation not found",
		}
	}
	if caller.scoped {
		space, spaceKnown := s.conversationRowSpace(ctx, c)
		if !spaceKnown || space != "" {
			return assistantwire.QuietMessageReceipt{}, &quietMessageError{
				status:  http.StatusNotFound,
				code:    "conversation_not_found",
				message: "conversation not found",
			}
		}
	}
	if caller.isExtension && s.extensionHidesConversation(ctx, c) {
		return assistantwire.QuietMessageReceipt{}, &quietMessageError{
			status:  http.StatusNotFound,
			code:    "conversation_not_found",
			message: "conversation not found",
		}
	}
	if s.isAside(ctx, targetID) {
		return assistantwire.QuietMessageReceipt{}, &quietMessageError{
			status:  http.StatusConflict,
			code:    "side_chat_readonly",
			message: "read-only side chats only take messages from the owner",
		}
	}
	if s.isRoom(targetID) || s.isBackgroundSession(ctx, targetID) {
		return assistantwire.QuietMessageReceipt{}, &quietMessageError{
			status:  http.StatusConflict,
			code:    "conversation_unavailable",
			message: "conversation cannot receive quiet messages",
		}
	}
	if c.LogicalPlaceholder && !s.isZeroTurnPlaceholderConversation(ctx, machine, targetID) {
		return assistantwire.QuietMessageReceipt{}, &quietMessageError{
			status:  http.StatusConflict,
			code:    "conversation_unavailable",
			message: "conversation has no active segment to receive quiet messages",
		}
	}

	fromID := caller.defaultFrom
	if fromMachine != "" && fromSession != "" {
		fromID = fromMachine + "/" + fromSession
	}
	if fromTitle == "" {
		if fromMachine != "" && fromSession != "" {
			if row, found := s.session(ctx, fromMachine, fromSession); found && !row.IsDeleted() {
				canReadTitle := true
				if caller.scoped {
					sp, known := s.conversationRowSpace(ctx, row)
					canReadTitle = known && sp == ""
				}
				if canReadTitle && caller.isExtension {
					canReadTitle = !s.extensionHidesConversation(ctx, row)
				}
				if canReadTitle {
					if t := keptwatch.Title(row.Title); t != "" {
						fromTitle = cutRunes(t, quietMessageTitleMost)
					}
				}
			}
		}
		if fromTitle == "" && caller.defaultTitle != "" {
			fromTitle = cutRunes(keptwatch.Title(caller.defaultTitle), quietMessageTitleMost)
		}
		if fromTitle == "" {
			fromTitle = "External"
		}
	}

	now := s.quietMessages.Clock()
	if idempotencyKey != "" {
		qCount, expAt, dup, stateOK := s.isExternalQuietDuplicate(targetID, idempotencyKey, now)
		if !stateOK {
			return assistantwire.QuietMessageReceipt{}, &quietMessageError{
				status:  http.StatusServiceUnavailable,
				code:    "relay_unavailable",
				message: "quiet-message state could not be read; try again shortly",
			}
		}
		if dup {
			return assistantwire.QuietMessageReceipt{
				Kept:           true,
				Deduplicated:   true,
				ConversationID: wireids.ConversationID(targetID),
				QueuedCount:    qCount,
				ExpiresAt:      keptwatch.Expiry(expAt),
			}, nil
		}
	}

	rateTok, retryAfter, limited := s.quietMessages.Reserve(caller.rateKey, targetID, now)
	if limited {
		return assistantwire.QuietMessageReceipt{}, &quietMessageError{
			status:     http.StatusTooManyRequests,
			code:       "rate_limited",
			message:    "too many quiet messages posted recently; try again later",
			retryAfter: retryAfter,
		}
	}

	state := ""
	if caller.isExtension {
		state = "extension"
	}
	msg := relayMsg{
		OnceID:    idempotencyKey,
		From:      fromID,
		FromTitle: fromTitle,
		Tool:      externalQuietTool,
		State:     state,
		Text:      text,
		At:        now,
	}
	qCount, expAt, dup, err := s.keepRelayLaterWithStatus(targetID, msg, now)
	if err != nil {
		s.quietMessages.Refund(rateTok)
		if errors.Is(err, errRelayLaterQueueFull) {
			return assistantwire.QuietMessageReceipt{}, &quietMessageError{
				status:     http.StatusTooManyRequests,
				code:       "rate_limited",
				message:    "conversation's quiet-message queue is full with internal relays; try again after its next turn",
				retryAfter: 60,
			}
		}
		return assistantwire.QuietMessageReceipt{}, &quietMessageError{
			status:  http.StatusServiceUnavailable,
			code:    "relay_unavailable",
			message: "quiet-message state could not be saved; try again shortly",
		}
	}
	if dup {
		s.quietMessages.Refund(rateTok)
		return assistantwire.QuietMessageReceipt{
			Kept:           true,
			Deduplicated:   true,
			ConversationID: wireids.ConversationID(targetID),
			QueuedCount:    qCount,
			ExpiresAt:      keptwatch.Expiry(expAt),
		}, nil
	}
	if s.hub != nil {
		s.publish(ctx)
	}
	return assistantwire.QuietMessageReceipt{
		Kept:           true,
		Deduplicated:   false,
		ConversationID: wireids.ConversationID(targetID),
		QueuedCount:    qCount,
		ExpiresAt:      keptwatch.Expiry(expAt),
	}, nil
}

func (s *Service) findQuietTargetSession(ctx context.Context, targetID, preferred string) (string, proto.Session, bool) {
	var machines []string
	seen := map[string]bool{}
	add := func(m string) {
		if m == "" {
			return
		}
		canon := s.canonical(m)
		if seen[canon] {
			return
		}
		seen[canon] = true
		machines = append(machines, m)
	}
	add(preferred)
	for _, d := range s.devices(ctx) {
		add(d.ID)
	}
	for _, m := range machines {
		if list, err := s.sessions(ctx, m); err == nil {
			for _, c := range list {
				if c.SessionID == targetID {
					return cmp.Or(c.MachineID, m), c, true
				}
			}
		}
	}
	return s.findSession(ctx, targetID, preferred)
}

// quietMessageNode handles the local node.sock RPC conversation.quiet_send.
func (s *Service) quietMessageNode(ctx context.Context, machine string, in assistantwire.QuietSendRequest) assistantwire.QuietSendReply {
	req := assistantwire.QuietMessageRequest{
		Text:           in.Text,
		FromTitle:      in.FromTitle,
		IdempotencyKey: in.IdempotencyKey,
	}
	if in.FromMachineID != "" || in.FromSessionID != "" {
		req.FromSession = &assistantwire.QuietMessageFromSession{
			MachineID: in.FromMachineID,
			SessionID: in.FromSessionID,
		}
	}
	caller := quietCaller{
		rateKey:      "cli:" + cmp.Or(s.canonical(machine), "local"),
		defaultFrom:  "external:cli",
		defaultTitle: "External",
	}
	res, qerr := s.postQuietMessage(ctx, in.ConversationID.String(), req, caller)
	return quietSendNodeReply(res, qerr)
}

func quietSendNodeInvalidReply(message string) assistantwire.QuietSendReply {
	return quietSendNodeReply(assistantwire.QuietMessageReceipt{}, &quietMessageError{
		status:  http.StatusBadRequest,
		code:    "invalid_params",
		message: message,
	})
}

func quietSendNodeReply(res assistantwire.QuietMessageReceipt, qerr *quietMessageError) assistantwire.QuietSendReply {
	if qerr == nil {
		return assistantwire.QuietSendReply{
			Status:         assistantwire.QuietSendOK,
			Kept:           res.Kept,
			Deduplicated:   res.Deduplicated,
			ConversationID: res.ConversationID,
			QueuedCount:    res.QueuedCount,
			ExpiresAt:      res.ExpiresAt,
		}
	}
	status := assistantwire.QuietSendUnavailable
	switch qerr.status {
	case http.StatusBadRequest:
		status = assistantwire.QuietSendInvalid
	case http.StatusForbidden, http.StatusNotFound, http.StatusConflict, http.StatusTooManyRequests:
		status = assistantwire.QuietSendFailed
	}
	return assistantwire.QuietSendReply{
		Status:     status,
		Code:       qerr.code,
		Reason:     qerr.message,
		RetryAfter: qerr.retryAfter,
	}
}
