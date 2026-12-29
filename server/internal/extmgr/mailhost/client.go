package mailhost

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"io"
	"net/http"

	sdk "github.com/nwverse/persona/sdk/go/mailwire"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/assistant/inboxsend"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/mailwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Client forwards authenticated calls to the installation selected by the manager.
type Client struct {
	invoke func(context.Context, string, any, any) error
}

func NewClient(invoke func(context.Context, string, any, any) error) *Client {
	return &Client{invoke: invoke}
}

var _ mailwire.Service = (*Client)(nil)
var ErrUnavailable = errors.New("mail is not available")

type codedError struct{ remote *rpc.Error }

func (e codedError) Error() string { return e.remote.Message }

func (e codedError) Code() string { return e.remote.Code }

func (e codedError) HTTPStatus() int {
	return inboxsend.MailStatusForCode(e.Code())
}

func (c *Client) Invoke(ctx context.Context, method string, in, out any) error {
	err := c.invoke(ctx, "connector."+method, in, out)
	var remote *rpc.Error
	if errors.As(err, &remote) {
		if known := sdk.ServiceError(remote.Code); known != nil {
			return known
		}
		if remote.Code != "" {
			return codedError{remote}
		}
	}
	// Losing the worker after submitting an SMTP request is ambiguous.
	// The Inbox ledger must never release the claim for an automatic retry.
	if err != nil && method == "mail.reply" && remote == nil && !errors.Is(err, ErrUnavailable) &&
		!inboxsend.MailTooLarge(err) && !errors.Is(err, rpc.ErrNotSent) && !errors.Is(err, rpc.ErrNotWritten) {
		return errors.Join(mailwire.ErrMaybeSent, err)
	}
	return err
}

// publicErrorText is the fixed safe sentence an HTTP error body carries for code and status. It never
// repeats an error's own words, which can hold upstream addresses, credentials, or mail body text.
func publicErrorText(code string, status int) string {
	switch code {
	case inboxsend.CodeMailMessageTooLarge, inboxsend.CodeMailAttachmentTooLarge, inboxsend.CodeMailResponseTooLarge, inboxsend.CodeTooLarge:
		return "The mail message is too large."
	case "mail_account_unknown", "mail_account_missing":
		return "The mail account is not available."
	case "mail_account_exists":
		return "The mail account already exists."
	}
	if text := http.StatusText(status); text != "" {
		return text
	}
	return "mail service error"
}

func (c *Client) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 1<<20))
		if err != nil {
			http.Error(w, http.StatusText(http.StatusBadRequest), http.StatusBadRequest)
			return
		}
		headers := make(http.Header)
		for _, key := range []string{"Accept-Language", "Range", "If-Range", "If-Match", "If-None-Match", "If-Modified-Since", "If-Unmodified-Since"} {
			if v := r.Header.Values(key); len(v) > 0 {
				headers[key] = v
			}
		}
		lang := i18n.From(r.Context()).Or(i18n.OfWriter(w))
		in := sdk.HTTPRequest{Method: r.Method, URI: r.URL.RequestURI(), Language: string(lang), Header: headers, Body: body}
		var out sdk.HTTPResponse
		if err := c.Invoke(r.Context(), "mail.http", in, &out); err != nil {
			if errors.Is(err, ErrUnavailable) {
				http.NotFound(w, r)
				return
			}
			status := inboxsend.MailStatus(err)
			code := inboxsend.MailCode(err)
			if code == "" {
				code = sdk.ErrorCode(err)
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			w.WriteHeader(status)
			body := map[string]string{"error": publicErrorText(code, status)}
			if code != "" {
				body["code"] = code
			}
			_ = json.NewEncoder(w).Encode(body)
			return
		}
		for _, key := range []string{"Content-Type", "Content-Disposition", "Content-Length", "Content-Range", "Accept-Ranges", "ETag", "Cache-Control", "X-Content-Type-Options", "Allow"} {
			if v := out.Header.Get(key); v != "" {
				w.Header().Set(key, v)
			}
		}
		w.WriteHeader(out.Code)
		_, _ = w.Write(out.Body)
	})
}

func (c *Client) ListAccounts() ([]mailwire.MailAccount, error) {
	var out []mailwire.MailAccount
	err := c.Invoke(context.Background(), "mail.accounts", wire.Empty{}, &out)
	return out, err
}

func (c *Client) IntakeMailboxes(ctx context.Context, id string) ([]string, error) {
	var out []string
	err := c.Invoke(ctx, "mail.folders", sdk.MessageRef{Account: sdk.MailAccountID(id)}, &out)
	return out, err
}

func (c *Client) ListMessages(ctx context.Context, p mailwire.ListOptions) (*mailwire.ListResult, error) {
	var out mailwire.ListResult
	if err := c.Invoke(ctx, "mail.list", p, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

func (c *Client) GetMessage(ctx context.Context, id string, uid uint32, box string) (*mailwire.MailMessage, error) {
	var out sdk.Body
	err := c.Invoke(ctx, "mail.message", sdk.MessageRef{Account: sdk.MailAccountID(id), UID: uid, Mailbox: box}, &out)
	if out.Message != nil {
		out.Message.BodyDegraded = out.Degraded
	}
	return out.Message, err
}

func (c *Client) SeenFlags(ctx context.Context, id, box string, uids []uint32) (map[uint32]bool, error) {
	var out map[uint32]bool
	err := c.Invoke(ctx, "mail.flags", sdk.MessageRef{Account: sdk.MailAccountID(id), UIDs: uids, Mailbox: box}, &out)
	return out, err
}

func (c *Client) Send(ctx context.Context, p mailwire.SendRequest) error {
	return c.Invoke(ctx, "mail.reply", p, nil)
}

func (c *Client) FetchAttachment(ctx context.Context, id string, uid uint32, box, attachment string, max int64) (mailwire.Attachment, []byte, error) {
	var out sdk.File
	err := c.Invoke(ctx, "mail.file", sdk.MessageRef{Account: sdk.MailAccountID(id), UID: uid, Mailbox: box, Attachment: sdk.MailAttachmentID(attachment), Max: max}, &out)
	return out.Metadata, out.Data, err
}

func (c *Client) AddAccount(p mailwire.AddAccountRequest) (*mailwire.MailAccount, error) {
	var out *mailwire.MailAccount
	err := c.Invoke(context.Background(), "mail.add", p, &out)
	return out, err
}

func (c *Client) DeleteAccount(id string) error {
	return c.Invoke(context.Background(), "mail.delete", sdk.MessageRef{Account: sdk.MailAccountID(id)}, nil)
}

func (c *Client) ExportAccount(id string) ([]byte, error) {
	var out []byte
	err := c.Invoke(context.Background(), "mail.export", sdk.MessageRef{Account: sdk.MailAccountID(id)}, &out)
	return out, err
}

func (c *Client) ImportAccount(data []byte) (*mailwire.MailAccount, error) {
	var out *mailwire.MailAccount
	err := c.Invoke(context.Background(), "mail.import", data, &out)
	return out, err
}

func (c *Client) text(method string, in any) string {
	var out string
	_ = c.Invoke(context.Background(), method, in, &out)
	return out
}

func (c *Client) PasswordGuide(l, email string) string {
	return c.text("mail.guide", [2]string{l, email})
}

func (c *Client) ReadableText(html string) string { return c.text("mail.readable", html) }

func (c *Client) PlainText(html string) string { return c.text("mail.plain", html) }

func params(ctx context.Context, name string, args json.RawMessage) sdk.Call {
	return sdk.Call{ConnectorCallParams: wire.ConnectorCallParams{Contribution: "mail", Name: name, Args: args}, Language: string(i18n.From(ctx))}
}

func (c *Client) CallJSON(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, bool, error) {
	var out sdk.JSONResult
	err := c.Invoke(ctx, "tools.json", params(ctx, name, args), &out)
	return out.Data, out.Available || err != nil, err
}

type describeApproval struct {
	sdk.Approval
	Preview *proto.ApprovalMessagePreview `json:"preview,omitempty"`
}

func (c *Client) describe(ctx context.Context, name string, args json.RawMessage) (describeApproval, error) {
	var out describeApproval
	err := c.Invoke(ctx, "actions.describe", params(ctx, name, args), &out)
	return out, err
}

func (c *Client) SendSummary(args json.RawMessage) (string, error) {
	out, err := c.describe(context.Background(), mailwire.ToolSend, args)
	return out.Summary, err
}

// SendPreview returns mail_send's summary and optional canonical preview from actions.describe.
func (c *Client) SendPreview(args json.RawMessage) (string, *proto.ApprovalMessagePreview, error) {
	out, err := c.describe(context.Background(), mailwire.ToolSend, args)
	return out.Summary, out.Preview, err
}

func (c *Client) apply(ctx context.Context, name string, args json.RawMessage, token string, files bool) (sdk.Result, error) {
	var out sdk.Result
	p := sdk.Apply{ConnectorDoParams: wire.ConnectorDoParams{Contribution: "mail", Name: name, Args: args, RequestID: rand.Text()}, Token: token, FilesApproved: files, Language: string(i18n.From(ctx))}
	err := c.Invoke(ctx, "actions.do", p, &out)
	return out, err
}

func (c *Client) PrepareMove(ctx context.Context, args json.RawMessage) (string, mailwire.PreparedMove, error) {
	p, err := c.describe(ctx, mailwire.ToolMove, args)
	if err != nil {
		return "", nil, err
	}
	return p.Summary, func(ctx context.Context) (mailwire.MoveOutcome, error) {
		var result mailwire.MoveOutcome
		out, err := c.apply(ctx, mailwire.ToolMove, args, p.Token, false)
		if err != nil {
			return result, err
		}
		var response struct {
			Results json.RawMessage `json:"results"`
		}
		raw := []byte(out.Text)
		if err := json.Unmarshal(raw, &response); err != nil {
			return result, err
		}
		if response.Results != nil {
			err = json.Unmarshal(raw, &result.Batch)
		} else {
			err = json.Unmarshal(raw, &result.Single)
		}
		return result, err
	}, nil
}

type approvalFunc = func(context.Context, string, json.RawMessage) bool

func (c *Client) CallApprovedSend(ctx context.Context, args json.RawMessage, files approvalFunc) (proto.ToolResult, string) {
	var p describeApproval
	if files != nil {
		var err error
		p, err = c.describe(ctx, mailwire.ToolSend, args)
		if err != nil {
			return proto.TextResult(err.Error(), true), ""
		}
		if p.Files != "" && !files(ctx, p.Files, args) {
			return proto.TextResult(i18n.T(i18n.From(ctx), "mail-errors.attachments_declined"), true), ""
		}
	}
	out, err := c.apply(ctx, mailwire.ToolSend, args, p.Token, p.Files != "")
	if err != nil {
		return proto.TextResult(err.Error(), true), ""
	}
	return proto.TextResult(out.Text, out.Failed), out.MessageRef
}
