package assistant

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/wire"
	"github.com/nwverse/persona/server/internal/apierr"
	"github.com/nwverse/persona/server/internal/assistant/conversationhistory"
	"github.com/nwverse/persona/server/internal/assistant/models"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/bus"
	"github.com/nwverse/persona/server/internal/buswire"
	"github.com/nwverse/persona/server/internal/lazyre"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/transcript"
)

// What an extension granted assistant.read reads of the assistant's conversations (#1288, docs/extensions/extensions.md
// "Assistant conversations"): the conversations of the assistant's own space (never the health space's, never a
// guest's), and of each only the words, the user's and the assistant's. The hub checked the grant; this only reads.

const (
	conversationsLimit     = 50
	conversationsLimitMost = 200
	messagesLimit          = 200
	messagesLimitMost      = 500
	// messagesScanPages bounds how many of the node's pages (500 items each) one call reads: a long conversation is
	// scanned over several calls, each returning next_seq.
	messagesScanPages = 8
	messagesNodePage  = 500
)

// slashCommandRe is a message that is only a slash command (/compact, /clear, /model x…): an instruction to the
// tool, not the user's words.
var slashCommandRe = lazyre.New(`^/[A-Za-z][\w:-]*(\s[^\n]*)?$`)

// conversationsRequest answers assistant.conversations and assistant.messages; false for any other method.
func (s *Service) conversationsRequest(ctx context.Context, method string, params json.RawMessage) (any, bool, error) {
	decode := func(out any) error { return strictParams(method, params, out) }
	switch method {
	case assistantwire.MethodExtensionTrustForget: // an extension was removed (extension_trust.go)
		return models.HandleAssistantRequest(ctx, assistantwire.ExtensionTrustForgetMethod, decode, func(ctx context.Context, p assistantwire.ExtensionTrustForget) (buswire.None, error) {
			return buswire.None{}, s.forgetExtensionTrust(ctx, p.Extension)
		})
	case assistantwire.MethodAssistantExtensionRead: // one of them for an extension the extension manager names
		return models.HandleAssistantRequest(ctx, assistantwire.AssistantExtensionReadMethod, decode, s.extensionRead)
	case assistantwire.MethodAssistantConversations:
		return models.HandleAssistantRequest(ctx, assistantwire.AssistantConversationsMethod, decode, s.extensionConversations)
	case assistantwire.MethodAssistantMessages:
		return models.HandleAssistantRequest(ctx, assistantwire.AssistantMessagesMethod, decode, s.extensionMessages)
	case assistantwire.MethodAssistantEntriesList:
		return models.HandleAssistantRequest(ctx, assistantwire.AssistantEntriesListMethod, decode, s.extensionEntries)
	case assistantwire.MethodAssistantMemory:
		return models.HandleAssistantRequest(ctx, assistantwire.AssistantMemoryMethod, decode, s.extensionMemory)
	}
	return nil, false, nil
}

func (s *Service) extensionRead(ctx context.Context, p assistantwire.AssistantExtensionRead) (json.RawMessage, error) {
	switch p.Method {
	case assistantwire.MethodAssistantConversations, assistantwire.MethodAssistantMessages, assistantwire.MethodAssistantMemory:
	default:
		return nil, conversationsInvalid(assistantwire.MethodAssistantExtensionRead, "method must be an assistant read")
	}
	if len(p.Params) == 0 {
		p.Params = json.RawMessage("{}")
	}
	out, _, err := s.conversationsRequest(s.withExtensionReader(ctx, p.Extension), p.Method, p.Params)
	if err != nil {
		return nil, err
	}
	return rpc.Marshal(out)
}

func (s *Service) extensionEntries(ctx context.Context, p assistantwire.AssistantEntriesParams) (assistantwire.AssistantEntriesResult, error) {
	personal, err := s.extensionEntriesPersonal(ctx)
	if err != nil {
		return assistantwire.AssistantEntriesResult{}, err
	}
	if extID := assistantwire.EntriesReader(ctx); extID != "" {
		ctx = s.withExtensionReader(ctx, extID)
	}
	return s.listEntriesForExtension(ctx, p, personal)
}

func strictParams(method string, raw json.RawMessage, out any) error {
	if len(raw) == 0 {
		raw = json.RawMessage(`{}`)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(out); err != nil {
		return conversationsInvalid(method, err.Error())
	}
	return nil
}

func conversationsInvalid(method, message string) error {
	return &rpc.Error{Code: bus.CodeInvalidParams, Message: method + ": " + message}
}

func parseTimeParam(method, name, v string, required bool) (time.Time, error) {
	if v == "" {
		if required {
			return time.Time{}, conversationsInvalid(method, name+" is required (an RFC 3339 time)")
		}
		return time.Time{}, nil
	}
	t, err := time.Parse(time.RFC3339, v)
	if err != nil {
		return time.Time{}, conversationsInvalid(method, name+" must be an RFC 3339 time")
	}
	return t, nil
}

// ownConversations are the assistant's conversations the reading extension may read (extensionHidesConversation,
// scene 6: by each conversation's categories and the extension's grant; a plain read, with no extension named, is a
// third party's with none), no guest's.
func (s *Service) ownConversations(ctx context.Context, archived bool) ([]proto.Session, string, error) {
	here := s.settings(ctx)
	if here.MachineID == "" {
		return nil, "", nil
	}
	all, err := s.sessions(ctx, here.MachineID)
	if err != nil {
		return nil, "", conversationsCallError(err)
	}
	var out []proto.Session
	addList := func(machine string, list []proto.Session) {
		for _, c := range list {
			mid := cmp.Or(c.MachineID, machine)
			if !c.Assistant || c.IsDeleted() || c.Archived && !archived || s.isGuest(ctx, mid, c.SessionID) ||
				s.extensionHidesConversation(ctx, c) {
				continue
			}
			c.MachineID = mid
			out = append(out, c)
		}
	}
	addList(here.MachineID, all)
	primaryCanon := s.canonical(here.MachineID)
	for _, mid := range s.assistantMachines(ctx, here) {
		canon := s.canonical(mid)
		if canon == "" || canon == primaryCanon {
			continue
		}
		if extra, err := s.sessions(ctx, mid); err == nil {
			addList(mid, extra)
		}
	}
	return s.dedupeAssistantConversations(here, out), here.Main, nil
}

func conversationsCallError(err error) error {
	var re *rpc.Error
	switch {
	case errors.Is(err, apierr.ErrOffline), errors.Is(err, rpc.ErrClosed), errors.As(err, &re) && re.Code == assistantwire.CodeMachineOffline:
		return &rpc.Error{Code: assistantwire.CodeMachineOffline, Message: "the assistant's computer is not connected"}
	case errors.Is(err, ErrNoDevice):
		return &rpc.Error{Code: assistantwire.CodeMachineOffline, Message: "the assistant's computer is not set up"}
	}
	return err
}

func (s *Service) extensionConversations(ctx context.Context, p assistantwire.AssistantConversationsParams) (assistantwire.AssistantConversationsResult, error) {
	m := assistantwire.MethodAssistantConversations
	out := assistantwire.AssistantConversationsResult{Items: []assistantwire.AssistantConversation{}}
	since, err := parseTimeParam(m, "since", p.Since, true)
	if err != nil {
		return out, err
	}
	until, err := parseTimeParam(m, "until", p.Until, false)
	if err != nil {
		return out, err
	}
	if p.Limit < 0 || p.Limit > conversationsLimitMost || p.Offset < 0 {
		return out, conversationsInvalid(m, fmt.Sprintf("limit is 0 to %d, offset nonnegative", conversationsLimitMost))
	}
	if p.Limit == 0 {
		p.Limit = conversationsLimit
	}
	list, main, err := s.ownConversations(ctx, p.IncludeArchived)
	if err != nil {
		return out, err
	}
	// The live inventory is bounded by the node's 7-day / 100-conversation offline caps and skips Codex's
	// archived_sessions; conversationhistory adds the node's assistant history window for older or archived
	// requests and owns the wire mapping, sort and offset paging (the assistant root ratchet stays closed).
	opts := s.conversationHistoryOptions(ctx, p.IncludeArchived)
	opts.Since, opts.Until, opts.Limit, opts.Offset, opts.Main = since, until, p.Limit, p.Offset, main
	res := conversationhistory.Run(ctx, opts, list)
	out.Total = res.Total
	out.NextOffset = res.NextOffset
	out.Items = res.Items
	return out, nil
}

// conversationHistoryOptions builds the injected callbacks the conversationhistory package needs from the
// Service's live state; keeping them here avoids an import cycle on root-package origin types.
func (s *Service) conversationHistoryOptions(ctx context.Context, includeArchived bool) conversationhistory.Options {
	here := s.settings(ctx)
	machines := []string{here.MachineID}
	primary := s.canonical(here.MachineID)
	for _, mid := range s.assistantMachines(ctx, here) {
		if canon := s.canonical(mid); canon != "" && canon != primary {
			machines = append(machines, mid)
		}
	}
	origins, _ := s.conversationOrigins()
	return conversationhistory.Options{
		IncludeArchived: includeArchived, Main: here.Main, Machines: machines,
		Canonical: s.canonical, Call: s.call, Now: time.Now,
		IsGuest:    func(ctx context.Context, machine, id string) bool { return s.isGuest(ctx, machine, id) },
		Hidden:     func(ctx context.Context, c proto.Session) bool { return s.extensionHidesConversation(ctx, c) },
		IsArchived: s.isArchived,
		IsDeleted: func(ctx context.Context, machine, id string) bool {
			_, ok, err := s.deletedConversation(ctx, machine, id)
			return err == nil && ok
		},
		Origins:   func(id string) (string, bool) { o, ok := origins[id]; return o.origin, ok },
		StartedAt: func(id string) (time.Time, bool) { _, t := s.titleOf(id); return t, !t.IsZero() },
	}
}

// ownTitle is the conversation's title, "" while it has none (the node then gives the directory's name or Claude
// Code's default).
func ownTitle(c proto.Session) string {
	if t := strings.TrimSpace(c.Title); t != "" && t != "Claude Code" && t != path.Base(c.Cwd) {
		return t
	}
	return ""
}

func (s *Service) extensionMessages(ctx context.Context, p assistantwire.AssistantMessagesParams) (assistantwire.AssistantMessagesResult, error) {
	m := assistantwire.MethodAssistantMessages
	out := assistantwire.AssistantMessagesResult{Messages: []assistantwire.AssistantMessage{}}
	if row, ok, err := s.deletedConversation(ctx, s.directionMachine(ctx, s.settings(ctx), p.ID), p.ID); err != nil {
		return out, err
	} else if ok && row.Space == "" {
		return out, s.conversationAvailable(ctx, row.Machine, row.ID)
	}
	if strings.TrimSpace(p.ID) == "" {
		return out, conversationsInvalid(m, "id is required")
	}
	since, err := parseTimeParam(m, "since", p.Since, false)
	if err != nil {
		return out, err
	}
	until, err := parseTimeParam(m, "until", p.Until, false)
	if err != nil {
		return out, err
	}
	if p.Limit < 0 || p.Limit > messagesLimitMost || p.AfterSeq != nil && *p.AfterSeq < 0 {
		return out, conversationsInvalid(m, fmt.Sprintf("limit is 0 to %d, after_seq nonnegative", messagesLimitMost))
	}
	if p.Limit == 0 {
		p.Limit = messagesLimit
	}
	list, _, err := s.ownConversations(ctx, true)
	if err != nil {
		return out, err
	}
	// Find covers the live inventory plus the B4 history window, so conversations older than the live cap or
	// in Codex archived_sessions are still readable through assistant.messages.
	c, err := conversationhistory.Find(ctx, s.conversationHistoryOptions(ctx, true), list, p.ID)
	if err != nil {
		return out, &rpc.Error{Code: assistantwire.CodeConversationNotFound, Message: m + ": no conversation " + p.ID + " in the assistant's own space"}
	}
	after := 0
	if p.AfterSeq != nil {
		after = *p.AfterSeq
	}
	for range messagesScanPages {
		var page struct {
			Items     []proto.Item `json:"items"`
			MoreAfter bool         `json:"more_after"`
		}
		if err := s.call(ctx, c.MachineID, DeviceSessionItems, map[string]any{"session_id": c.SessionID, "after_seq": after, "lazy_images": true}, &page); err != nil {
			return out, conversationsCallError(err)
		}
		more := page.MoreAfter
		for _, it := range page.Items {
			if it.Seq <= after { // a node that does not page by after_seq answers everything
				continue
			}
			after = it.Seq
			if !until.IsZero() && !it.TS.IsZero() && !it.TS.Before(until) {
				return out, nil // in time order: nothing more in range
			}
			if !since.IsZero() && it.TS.Before(since) {
				continue
			}
			msg, ok := extensionMessage(it)
			if !ok {
				continue
			}
			out.Messages = append(out.Messages, msg)
			if len(out.Messages) == p.Limit {
				next := after
				out.NextSeq = &next
				return out, nil
			}
		}
		if !more || len(page.Items) == 0 {
			return out, nil
		}
	}
	next := after // scanned as far as one call goes: more on the next
	out.NextSeq = &next
	return out, nil
}

// extensionMessage is item as an extension reads it: the user's words or the assistant's reply; false for anything
// else (tools, thinking, notices, images, what Persona typed in for the model, another session's message, a slash
// command).
func extensionMessage(it proto.Item) (assistantwire.AssistantMessage, bool) {
	if it.Kind != proto.KindText {
		return assistantwire.AssistantMessage{}, false
	}
	msg := assistantwire.AssistantMessage{Seq: it.Seq, At: it.TS, Truncated: it.FullSize > 0}
	switch it.Role {
	case "user":
		if it.From != "" || it.Injected != nil || prompts.ItemSource(it) != nil || it.ClientMsgID == "" && !prompts.UserAuthoredContext(it.Text) && prompts.ParseInjected(it.Text) != nil {
			return msg, false
		}
		text := transcript.StripInjected(it.Text)
		if text == "" || slashCommandRe.MatchString(text) {
			return msg, false
		}
		msg.Role, msg.Text = "user", text
	case "assistant":
		text := strings.TrimSpace(wire.AssistantCardText(it.Text))
		if text == "" {
			return msg, false
		}
		msg.Role, msg.Text = "assistant", text
	default:
		return msg, false
	}
	return msg, true
}
