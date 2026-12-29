package inboxsend

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strings"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/cliwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/mailwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Mail service error codes that describe an oversized message or response.
const (
	CodeMailMessageTooLarge    = "mail_message_too_large"
	CodeMailAttachmentTooLarge = "mail_attachment_too_large"
	CodeMailResponseTooLarge   = "mail_response_too_large"
	CodeTooLarge               = "too_large"
)

// Mail is the mail service ReplyMail reads and sends through.
type Mail interface {
	GetMessage(ctx context.Context, accountID string, uid uint32, mailbox string) (*mailwire.MailMessage, error)
	ListMessages(ctx context.Context, opts mailwire.ListOptions) (*mailwire.ListResult, error)
	Send(ctx context.Context, req mailwire.SendRequest) error
}

// MailCode returns the wire code carried by err, or "" when it has none.
func MailCode(err error) string {
	var coded interface{ Code() string }
	if errors.As(err, &coded) {
		if code := coded.Code(); code != "" {
			return code
		}
	}
	var re *rpc.Error
	if errors.As(err, &re) {
		return re.Code
	}
	return ""
}

// MailStatusForCode maps a mail service error code to the HTTP status callers report.
func MailStatusForCode(code string) int {
	switch code {
	case "mail_account_unknown", "mail_account_missing", "mailbox_not_found", "message_not_found", "not_found":
		return http.StatusNotFound
	case CodeMailMessageTooLarge, CodeMailAttachmentTooLarge, CodeMailResponseTooLarge, CodeTooLarge:
		return http.StatusRequestEntityTooLarge
	case "mail_uid_validity_changed", "mail_account_exists", "conflict", "mail_move_partial", "mail_move_unknown":
		return http.StatusConflict
	case "invalid_params", "invalid":
		return http.StatusBadRequest
	case "approval_required", "permission_denied", "forbidden":
		return http.StatusForbidden
	case "unsupported":
		return http.StatusUnprocessableEntity
	case "rate_limited":
		return http.StatusTooManyRequests
	case "mail_move_timeout":
		return http.StatusGatewayTimeout
	default:
		return http.StatusBadGateway
	}
}

// MailStatus returns the HTTP status an error from the mail service should keep. Structured errors keep
// their own status; known mail codes map to theirs; anything else is a gateway error.
func MailStatus(err error) int {
	if err == nil {
		return http.StatusBadGateway
	}
	switch {
	case errors.Is(err, mailwire.ErrNoAccount):
		return http.StatusNotFound
	case errors.Is(err, mailwire.ErrAccountExists):
		return http.StatusConflict
	}
	var withStatus interface{ HTTPStatus() int }
	if errors.As(err, &withStatus) {
		if status := withStatus.HTTPStatus(); status >= 400 && status <= 599 {
			return status
		}
	}
	if errors.Is(err, rpc.ErrMessageTooLarge) {
		return http.StatusRequestEntityTooLarge
	}
	return MailStatusForCode(MailCode(err))
}

// MailTooLarge reports whether err says a mail message or response exceeded a size limit.
func MailTooLarge(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, rpc.ErrMessageTooLarge) {
		return true
	}
	if MailStatus(err) == http.StatusRequestEntityTooLarge {
		return true
	}
	switch MailCode(err) {
	case CodeMailMessageTooLarge, CodeMailAttachmentTooLarge, CodeMailResponseTooLarge, CodeTooLarge:
		return true
	}
	return false
}

// MailTooLargeCode returns the structured oversize code err carries, or the mail message code when it has none.
func MailTooLargeCode(err error) string {
	switch code := MailCode(err); code {
	case CodeMailMessageTooLarge, CodeMailAttachmentTooLarge, CodeMailResponseTooLarge, CodeTooLarge:
		return code
	default:
		return CodeMailMessageTooLarge
	}
}

// MailReply is a reply to orig: Re: subject, threading headers, the original quoted below.
func MailReply(lang i18n.Lang, accountID string, orig *mailwire.MailMessage, text string) mailwire.SendRequest {
	if orig == nil {
		return mailwire.SendRequest{AccountID: mailwire.MailAccountID(accountID), Text: text}
	}
	subject := orig.Subject
	if !strings.HasPrefix(strings.ToLower(subject), "re:") {
		subject = "Re: " + subject
	}
	refs := append(append([]string{}, orig.References...), orig.MessageID.String())
	var quoted []string
	for i, l := range strings.Split(orig.Text, "\n") {
		if i >= 40 {
			break
		}
		quoted = append(quoted, "> "+l)
	}
	from := orig.From.Name
	if from == "" {
		from = orig.From.Email
	}
	body := text + "\n\n" + i18n.T(lang, "hub-inbox.reply_attribution", i18n.Args{"date": orig.Date, "from": from}) + "\n" + strings.Join(quoted, "\n")
	return mailwire.SendRequest{AccountID: mailwire.MailAccountID(accountID), To: []mailwire.Address{orig.From}, Subject: subject, Text: body,
		InReplyTo: orig.MessageID.String(), References: mailwire.MessageIDs(strings.Join(refs, " "))}
}

// ReplyMail answers a mail from the account that received it. A message over the mail service's size limit is
// answered from its bounded summary instead, keeping the recipient and thread; without a usable summary its
// oversize error is returned unchanged.
func ReplyMail(ctx context.Context, mail Mail, lang i18n.Lang, accountID string, uid uint32, mailbox, text string) error {
	orig, err := mail.GetMessage(ctx, accountID, uid, mailbox)
	if err == nil {
		return mail.Send(ctx, MailReply(lang, accountID, orig, text))
	}
	if !MailTooLarge(err) || uid == 0 || uid == ^uint32(0) {
		return err
	}
	res, listErr := mail.ListMessages(ctx, mailwire.ListOptions{
		AccountID: mailwire.MailAccountID(accountID), Mailbox: mailbox, Limit: 1, BeforeUID: uid + 1,
	})
	if listErr != nil || res == nil {
		return err
	}
	var summary mailwire.MailSummary
	found := false
	for _, m := range res.Messages {
		if m.UID == uid && m.From.Email != "" && strings.TrimSpace(m.MessageID.String()) != "" {
			summary, found = m, true
			break
		}
	}
	if !found {
		return err
	}
	return mail.Send(ctx, MailReply(lang, accountID, &mailwire.MailMessage{MailSummary: summary, Text: summary.Snippet}, text))
}

// sendKeys are the refusals' sentences (inbox-errors.json); the manager words them in the user's language by code.
var sendKeys = map[string]string{
	assistantwire.CodeInboxCannotReply:       "inbox-errors.send_cannot_reply",
	assistantwire.CodeInboxSourceUnavailable: "inbox-errors.send_source_unavailable",
	assistantwire.CodeInboxSourceSignedOut:   "inbox-errors.send_signed_out",
	assistantwire.CodeInboxSendDenied:        "inbox-errors.send_denied",
	assistantwire.CodeInboxBotNotInChat:      "inbox-errors.bot_not_in_chat",
	assistantwire.CodeInboxSendRateLimited:   "inbox-errors.send_rate_limited",
	assistantwire.CodeInboxSendFailed:        "inbox-errors.send_failed",
	assistantwire.CodeInboxSendUnrecorded:    "inbox-errors.send_unrecorded",
	CodeMailMessageTooLarge:                  "inbox-errors.send_too_large",
	CodeMailAttachmentTooLarge:               "inbox-errors.send_too_large",
	CodeMailResponseTooLarge:                 "inbox-errors.send_too_large",
	CodeTooLarge:                             "inbox-errors.send_too_large",
}

func isSendCode(code string) bool { _, ok := sendKeys[code]; return ok }

// Refusal is err, a reply's failure that is known not to have gone out, as the apps may be told it.
func Refusal(err, cannotReply error) *rpc.Error {
	code := assistantwire.CodeInboxSendFailed
	var retryAfter float64
	var re *rpc.Error
	var cli *cliwire.Error
	switch {
	case errors.As(err, &re) && isSendCode(re.Code): // already said: kept, in this code's words
		code, retryAfter = re.Code, retryAfterOf(re)
	case MailTooLarge(err):
		code = MailTooLargeCode(err)
	case cannotReply != nil && errors.Is(err, cannotReply):
		code = assistantwire.CodeInboxSourceUnavailable // its connector is not here (switched off), or mail is not set up
	case errors.Is(err, connector.ErrCannotReply):
		code = assistantwire.CodeInboxCannotReply
	case errors.As(err, &cli) && cli != nil:
		switch cli.Kind {
		case cliwire.KindNotInstalled, cliwire.KindUnsupportedVersion:
			code = assistantwire.CodeInboxSourceUnavailable
		case cliwire.KindNotLoggedIn, cliwire.KindExpired:
			code = assistantwire.CodeInboxSourceSignedOut
		case cliwire.KindMissingPermission:
			code = assistantwire.CodeInboxSendDenied
		case cliwire.KindBotNotInChat:
			code = assistantwire.CodeInboxBotNotInChat
		case cliwire.KindRateLimited:
			code, retryAfter = assistantwire.CodeInboxSendRateLimited, cli.RetryAfter.Seconds()
		}
	case errors.As(err, &re) && re.Code == proto.ToolErrorRateLimited: // an extension's connector (connector.Registry's convention)
		code, retryAfter = assistantwire.CodeInboxSendRateLimited, retryAfterOf(re)
	}
	return SendError(code, retryAfter)
}

// SendError is the refusal code, with how long a rate limit lasts when it is known (seconds, rounded up).
func SendError(code string, retryAfter float64) *rpc.Error {
	key, ok := sendKeys[code]
	if !ok {
		key = sendKeys[assistantwire.CodeInboxSendFailed]
	}
	e := &rpc.Error{Code: code, Message: i18n.T(i18n.En, key)}
	if retryAfter > 0 {
		e.Data, _ = json.Marshal(map[string]int{"retry_after": int(math.Ceil(retryAfter))})
	}
	return e
}

// retryAfterOf is an error's data.retry_after in seconds (0: it did not say).
func retryAfterOf(re *rpc.Error) float64 {
	var data struct {
		RetryAfter float64 `json:"retry_after"`
	}
	_ = json.Unmarshal(re.Data, &data)
	return data.RetryAfter
}
