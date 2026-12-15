package extmgr

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	sdk "github.com/nwverse/persona/sdk/go/mailwire"
	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connector/serve"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/extension"
	"github.com/nwverse/persona/server/internal/extmgr/mailport"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/mailwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// mailConnector keeps the manager's approval and receipt boundaries. The
// service used by the registry is pinned to one verified installation.
type mailConnector struct {
	h       *Manager
	service Mail
}

func (c mailConnector) backend() Mail {
	if c.service != nil {
		return c.service
	}
	return c.h.mail
}

// kbMailPoll is how often the knowledge base asks mail for changes (its manifest's Poll).
const kbMailPoll = 6 * time.Minute

func (mailConnector) ID() string   { return "mail" }
func (mailConnector) Name() string { return "邮件" }

// Manifest: the coding agents get mail too; IMAP is slow and Gmail goes through a proxy, so it is asked for changes
// less often. Its inbox is the mail rounds' (readMail), with the Add to Inbox switch (#5307).
func (mailConnector) Manifest() connector.Manifest {
	return connector.Manifest{
		Capabilities:  []connector.Capability{connector.CapTools, connector.CapActions, connector.CapArchive},
		AgentTools:    []string{"mail_*"},
		ConfirmAlways: []string{mailwire.ToolMove},
		VisibleWrites: []connector.VisibleWritePolicy{
			{
				Action:            mailwire.ToolSend,
				Audience:          connector.VisibleWriteAudienceHumanExternal,
				Format:            connector.VisibleWriteFormatPlain,
				VisibleTextFields: []string{"subject", "text", "html"},
			},
			{
				Action:   mailwire.ToolMove,
				Audience: connector.VisibleWriteAudienceOwnerInternal,
			},
		},
		Poll:        kbMailPoll,
		InboxSwitch: true,
	}
}

// hostedMail pins the gate to the process that listed the action. A stale
// connector must never forward an approved write to a replacement process.
type hostedMail struct {
	mailConnector
	client *mailport.Client
}
type mailArchiveReadError connectorwire.SyncReadCode

func (e mailArchiveReadError) Error() string { return "mail archive read: " + string(e) }

func (c hostedMail) Changes(ctx context.Context, cursor string, limit int) ([]connector.ChatBatch, string, bool, error) {
	round := c.h.startMailSync(kbMailPoll)
	var out struct {
		serve.ChangesResult
		Accounts []mailwire.MailAccountID
		Notes    []sdk.SyncNote
		Failure  connectorwire.SyncReadCode
	}
	if err := c.client.Invoke(ctx, "archive.changes", wire.ConnectorChangesParams{Cursor: cursor, Limit: limit}, &out); err != nil {
		return nil, cursor, false, err
	}
	err := c.h.recordArchive(ctx, round, out.Accounts, out.Notes, out.Failure)
	return out.Batches, out.Next, out.More, err
}

func (h *Manager) recordArchive(ctx context.Context, round mailSyncRound, accounts []mailwire.MailAccountID, notes []sdk.SyncNote, failure connectorwire.SyncReadCode) error {
	for _, n := range notes {
		if n.Stage == string(connectorwire.SyncArchiveAccounts) && n.Code == "" {
			round.accounts = make([]connectorwire.SyncSubject, len(accounts))
			for i, id := range accounts {
				round.accounts[i] = connectorwire.SyncSubject(id)
			}
		}
		round.note(connectorwire.SyncStage(n.Stage), n.Account, connectorwire.SyncReadCode(n.Code))
	}
	h.saveMailSync(ctx, round)
	if failure != "" {
		return mailArchiveReadError(failure)
	}
	return nil
}

func isMailAction(name string) bool { return name == mailwire.ToolSend || name == mailwire.ToolMove }

// Tools are mail's read tools. Writes go through the connector gate.
func (c mailConnector) Tools() []proto.Tool {
	var out []proto.Tool
	for _, t := range c.backend().Tools() {
		if !isMailAction(t.Name) {
			out = append(out, t)
		}
	}
	return out
}

func (c mailConnector) Actions() []proto.Tool {
	var out []proto.Tool
	for _, t := range c.backend().Tools() {
		if isMailAction(t.Name) {
			out = append(out, t)
		}
	}
	return out
}

func (c mailConnector) Call(ctx context.Context, name string, args json.RawMessage) (string, error) {
	return toolText(c.backend().Call(ctx, name, args, nil))
}

var _ connector.ReadJSON = mailConnector{}

// CallJSON is connector.ReadJSON: mail_accounts and mail_search as JSON for subscriptions (mailwire.Service.CallJSON),
// mail_read as its text.
func (c mailConnector) CallJSON(ctx context.Context, name string, args json.RawMessage) (json.RawMessage, bool, error) {
	return c.backend().CallJSON(ctx, name, args)
}

// mailMoveCall carries the prepared move from Describe to DoRef within this connector call. The registry invokes
// them synchronously around the confirmation step. Ungated paths never acquire a prepared move.
type mailMoveCall struct {
	apply   mailwire.PreparedMove
	summary string
}
type mailMoveKey struct{}

// Describe refuses an invalid write before the user is asked.
func (c mailConnector) Describe(ctx context.Context, name string, args json.RawMessage) (connector.Action, string, error) {
	act := connector.Action{Name: name}
	if name == mailwire.ToolMove {
		call, _ := ctx.Value(mailMoveKey{}).(*mailMoveCall)
		if call == nil {
			return act, "", mailMoveNeedsApproval(ctx)
		}
		summary, move, err := c.backend().PrepareMove(ctx, args)
		if err != nil {
			return act, "", mailMoveError(ctx, err)
		}
		call.apply = move
		call.summary = summary
		return act, summary, nil
	}
	summary, err := c.backend().SendSummary(args)
	return act, summary, err
}

func mailMoveNeedsApproval(ctx context.Context) error {
	return errors.New(i18n.T(i18n.From(ctx), "mail-errors.move_approval_required"))
}

func mailMoveError(ctx context.Context, err error) error {
	text := i18n.Localize(err, i18n.From(ctx))
	var coded interface{ Code() string }
	if errors.As(err, &coded) {
		return fmt.Errorf("%s: %s", coded.Code(), text)
	}
	return errors.New(text)
}

// Do sends it (the gate let it through).
func (c mailConnector) Do(ctx context.Context, name string, args json.RawMessage) (string, error) {
	done, err := c.DoRef(ctx, name, args)
	return done.Text, err
}

var _ connector.RefActions = mailConnector{}

// A send with files must go through both owner decisions. Old providers
// cannot silently discard references or send files under a plain send grant.
type mailAttachmentSender interface {
	CallApprovedSend(context.Context, json.RawMessage, func(context.Context, string, json.RawMessage) bool) (proto.ToolResult, string)
}

func mailHasAttachments(name string, args json.RawMessage) bool {
	if name != mailwire.ToolSend {
		return false
	}
	var req struct {
		Attachments []json.RawMessage `json:"attachments"`
	}
	return json.Unmarshal(args, &req) == nil && len(req.Attachments) > 0
}

// DoRef is Do with the Message-ID written into the header of the mail handed to the transport, without the angle
// brackets (connector.RefActions); whether a provider keeps it as written has not been verified.
func (c mailConnector) DoRef(ctx context.Context, name string, args json.RawMessage) (connector.DoResult, error) {
	if name == mailwire.ToolMove {
		call, _ := ctx.Value(mailMoveKey{}).(*mailMoveCall)
		if call == nil || call.apply == nil || ctx.Err() != nil {
			return connector.DoResult{}, mailMoveNeedsApproval(ctx)
		}
		apply := call.apply
		call.apply = nil
		result, err := apply(ctx)
		if err != nil {
			return connector.DoResult{}, mailMoveError(ctx, err)
		}
		raw, err := json.Marshal(result)
		if err != nil {
			return connector.DoResult{}, mailMoveError(ctx, err)
		}
		return connector.DoResult{Text: string(raw)}, nil
	}
	var res proto.ToolResult
	var messageID string
	sender, ok := c.backend().(mailAttachmentSender)
	if mailHasAttachments(name, args) {
		trace, _ := ctx.Value(sentTraceKey{}).(*sentTrace)
		if !ok || trace == nil || trace.card == "" || trace.answeredBy != "" || !connector.ConfirmsEach(ctx) {
			return connector.DoResult{}, errors.New(i18n.T(i18n.From(ctx), "mail-errors.attachments_declined"))
		}
		res, messageID = sender.CallApprovedSend(ctx, args, func(ctx context.Context, summary string, input json.RawMessage) bool {
			answer, _ := c.h.approveCardWithClass(ctx, trace.by, name, summary, input, proto.DecisionOutward, true)
			return answer.UserAllowed() && !answer.Remembered
		})
	} else if name == mailwire.ToolSend && ok {
		res, messageID = sender.CallApprovedSend(ctx, args, nil)
	} else {
		res, messageID = c.backend().CallRef(ctx, name, args, nil)
	}
	text, err := toolText(res)
	return connector.DoResult{Text: text, MessageRef: messageID}, err
}

// errMailAttachmentUnavailable: mail_save_attachment is not offered to the caller (mail is off, not set up, or not
// given to it), so neither are the bytes.
var errMailAttachmentUnavailable = errors.New("mail is not available")

// MailAttachment answers a node's mail.attachment (proto.MethodMailAttachment) for mail_save_attachment: one
// attachment's bytes, at most proto.MaxMailAttachment, only while the mail connector offers the tool to that caller
// (assistant: an assistant conversation, which the assistant has checked; an agent gets it only when mail's tools go to
// the agents too). The machine and conversation checks of mcp.call are the assistant's (fleet_tools.go mailAttachment).
func (h *Manager) MailAttachment(ctx context.Context, req proto.MailAttachmentRequest) (proto.MailAttachment, error) {
	if !h.ready(ctx) || h.mail == nil || h.connectors == nil || !h.offersTool(ctx, mailwire.ToolSaveAttachment, req.Assistant) {
		return proto.MailAttachment{}, errMailAttachmentUnavailable
	}
	a, data, err := h.mail.FetchAttachment(ctx, req.AccountID, req.UID, req.Mailbox, req.AttachmentID, proto.MaxMailAttachment)
	if err != nil {
		return proto.MailAttachment{}, err
	}
	return proto.MailAttachment{Filename: a.Filename, Mime: a.Mime, Size: a.Size, Data: data}, nil
}

// offersTool says whether a connector that is ok lists the tool name for this caller: the agents' tools to everyone,
// the assistant-only ones to an assistant conversation (what AgentTools hands out).
func (h *Manager) offersTool(ctx context.Context, name string, assistant bool) bool {
	is := func(t proto.Tool) bool { return t.Name == name }
	return slices.ContainsFunc(h.connectors.ToolsFor(ctx, true), is) ||
		assistant && slices.ContainsFunc(h.connectors.ToolsFor(ctx, false), is)
}

// toolText is a tool result as text, its error as an error (connector.ReadTools / Actions return them that way).
func toolText(r proto.ToolResult) (string, error) {
	var b strings.Builder
	for _, c := range r.Content {
		b.WriteString(c.Text)
	}
	if r.IsError {
		return "", errors.New(b.String())
	}
	return b.String(), nil
}

const mailID = "mail"

// The manager's stable service follows the currently admitted installation.
// Connector actions and archive calls additionally pin their original runtime.
func (h *Manager) mailClient(bound *hubExtension) *mailport.Client {
	return mailport.NewClient(func(ctx context.Context, method string, in, out any) error {
		ps := h.extensions
		if ps == nil || h.connectors == nil || !h.connectors.Enabled(mailID) {
			return mailport.ErrUnavailable
		}
		hp := ps.runtimeAt(mailID)
		if hp == nil || bound != nil && bound != hp || hp.proc == nil || len(hp.conns) != 1 || h.connectors.Get(mailID) != hp.conns[0] {
			return mailport.ErrUnavailable
		}
		p := ps.reg.SnapshotExact(mailID)
		if !h.trustedMail(ctx, p) || !hp.recordUpdatedAt.Equal(p.Record.UpdatedAt) {
			return mailport.ErrUnavailable
		}
		err := hp.proc.Call(ctx, method, in, out)
		// Keep an acknowledged write even if retirement raced its reply.
		// Stale archive reads cannot publish a new checkpoint.
		if err == nil && method == "connector.archive.changes" && ps.runtimeAt(mailID) != hp {
			return mailport.ErrUnavailable
		}
		return err
	})
}

func (h *Manager) mailAvailable() bool {
	if _, hosted := h.mail.(*mailport.Client); hosted {
		return h.connectors != nil && h.connectors.Enabled(mailID) && h.connectors.Get(mailID) != nil
	}
	return h.mail != nil
}

func (h *Manager) startMail() {
	_, ok := h.store.(mailStore)
	if !ok {
		return
	}
	h.mail = h.mailClient(nil)
}

// Import old sealed files on first load, including when the module was
// disabled at manager startup. Never create a second service in the manager.
func (h *Manager) importLegacyMail(db mailStore) error {
	if open := mailport.Factory(h.modules()); open != nil {
		_, err := open(mailwire.Config{DataDir: h.cfg.dir, SecretKey: h.secretKeyPath(), Store: db, Runtime: h.mail})
		return err
	}
	return nil
}

func (ps *extensions) mailStoreCall(ctx context.Context, hp *hubExtension, p *extension.Extension, method string, raw json.RawMessage) (any, error) {
	h := ps.h
	db, ok := h.store.(mailStore)
	if !ok || h.mail == nil || !h.trustedMail(ctx, p) {
		return nil, extension.ErrIdentity
	}
	ch := h.connectorChange(mailID)
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if ps.runtimeAt(mailID) != hp || !hp.proc.OwnsInvocation(ctx) || !h.connectors.Enabled(mailID) || !sameExtensionRevision(ps.reg.SnapshotExact(mailID), p) {
		return nil, extension.ErrIdentity
	}
	if method == "mailstore.load" {
		if err := h.importLegacyMail(db); err != nil {
			return nil, err
		}
	}
	cfg := sdk.RuntimeConfig{GoogleClientID: sdk.OAuthClientID(h.cfg.Google.ClientID), GoogleProxy: h.cfg.Google.Proxy, MicrosoftClientID: sdk.OAuthClientID(h.cfg.Microsoft.ClientID), MicrosoftRedirect: h.cfg.Microsoft.RedirectURI}
	return mailport.StoreCall(ctx, db, h.secret, cfg, method, raw)
}

func (h *Manager) syncMailConnector() bool {
	if h.ctx == nil || h.ctx.Err() != nil || h.extensions == nil {
		return false
	}
	reg := h.extensions.reg
	off := !h.modules().On(mailID)
	if reg == nil || reg.ModuleHeld(mailID) == off {
		return false
	}
	reg.HoldModule(mailID, off)
	h.extensions.apply(h.ctx, mailID)
	return true
}
