package source

import (
	"cmp"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/outboundvoice"
	"github.com/nwverse/persona/server/internal/assistant/task/taskapp"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/textfmt"
)

const LastTextMost = 4000 // InboxThing.LastText's limit in docs/protocol/connector-protocol.md

func (b *Pass) captureMove(it *record.InboxItem, sourceEvent []string) {
	if c := it.Connector; c != nil && c.Oncall != nil && c.Oncall.Severity == connectorwire.OncallSeverityP0 {
		it.Urgent, it.Tier = true, record.TierAction
		b.Explain(it)
	}
	if it.CommandFYI() {
		return // The command filter has already settled this record.
	}
	if !b.capture || len(it.ExternalPath) == 0 || !it.Open() || it.Read || it.Kind == "bot_handoff" {
		return
	}
	if captured := Events(it, Update(it), sourceEvent, b.d.host.Claim); len(captured) != 0 {
		it.CaptureMoves(captured)
	}
}

func (b *Pass) captureEnd(it *record.InboxItem, ref assistantwire.ExternalRef, state assistantwire.ExternalEntityState, cursor string) bool {
	if !b.capture || it == nil || len(it.ExternalPath) == 0 || !state.IsTerminal() ||
		it.VisibilityExcluded || b.Muted(it) != nil || it.Kind == "bot_handoff" {
		return false
	}
	ev := Update(it)
	ev.EntityState = state
	ev.WatchOnly = true
	if captured := Events(it, ev, []string{terminalEventID(state, cursor, ref)}, b.d.host.Claim); len(captured) != 0 {
		it.CaptureMoves(captured)
		return true
	}
	return false
}

func Update(it *record.InboxItem) assistantwire.ExternalInboxEvent {
	event := assistantwire.ExternalInboxEvent{
		Path: it.ExternalPath, InboxID: assistantwire.ExternalInboxItemID(it.ID), Cursor: it.Last,
		Title: CleanText(it.Title, 120), Summary: CleanText(it.Preview, 600), Kind: assistantwire.ExternalEventKind(CleanText(it.Kind, 64)),
		Payload: EventBody(it), Body: it.NewestText(),
		Senders: []string{CleanText(it.Sender, 256)},
	}
	if len(event.Path) > 0 {
		event.Ref = event.Path[0]
	}
	if _, st, ok := TerminalState(it); ok {
		event.EntityState = st
	}
	event.URL = taskapp.SourceURL(record.SourceLink(it).URL)
	if it.Connector != nil {
		if event.URL == "" {
			event.URL = taskapp.SourceURL(it.Connector.OpenURL)
		}
		event.Senders = append(event.Senders, CleanText(Tag(it.Connector.Tags, connector.TagSender), 256))
		if refURL := Tag(it.Connector.Tags, connector.TagExternalObject); refURL != "" {
			event.URL = taskapp.SourceURL(refURL)
		}
	}
	if it.Mail != nil {
		event.Senders = append(event.Senders, CleanText(it.Mail.From.Email, 256))
	}
	ownerMentioned := it.NewestMentionsOwner()
	if it.Lark != nil {
		event.Senders = append(event.Senders, CleanText(it.Lark.SenderID, 256))
		ownerMentioned = ownerMentioned || it.Lark.AtMe
	}
	event.Mentions = taskapp.ExternalEventMentions(ownerMentioned, it.Lark != nil && it.Lark.AtAll, it.Kind)
	return event
}

// Both forwarding paths claim the same provider event, even when it arrived in
// a different Inbox row or was collected at a new cursor.
func Events(it *record.InboxItem, event assistantwire.ExternalInboxEvent, ids []string, claim func(string) string) []assistantwire.ExternalInboxEvent {
	if len(ids) == 0 {
		ids = EventIDs(it)
	}
	return taskapp.BuildExternalInboxEvents(it.ExternalPath, it.Mail != nil, it.Kind, event, ids, claim)
}

func (d *Directory) BackfillExternalPath(snap *record.InboxItem) {
	// Old Inbox rows predate external_path. Reconstruct it from the same
	// connector metadata used on collection, without interpreting message text.
	if len(snap.ExternalPath) == 0 {
		var thing connector.InboxThing
		if conn := snap.Connector; conn != nil {
			thing = connector.InboxThing{Thread: conn.Thread, URL: conn.URL, OpenURL: conn.OpenURL, Tags: conn.Tags}
		}
		if snap.Group != nil {
			thing.Thread = snap.Group.Thread
		}
		d.SetExternalPath(snap, thing)
	}
}

func CleanText(text string, limit int) string {
	return textfmt.Clip(textfmt.OneLine(strings.ReplaceAll(text, "\x00", "")), limit)
}

func (b *Pass) Explain(it *record.InboxItem) {
	if strings.TrimSpace(it.Reason) == "" {
		it.Reason = textfmt.Clip(textfmt.OneLine(cmp.Or(strings.TrimSpace(it.Summary), strings.TrimSpace(it.Preview),
			strings.TrimSpace(it.Title), inboxcontext.TierWord(b.UserLang(), record.TierAction))), 160)
	}
	it.NameCommand(b.name(it.Source), it.Reason)
}

func EventBody(it *record.InboxItem) string {
	return cmp.Or(strings.TrimSpace(it.Context), strings.TrimSpace(it.Body), strings.TrimSpace(it.Preview))
}

// inboxVisibilityMatch evaluates only stored metadata. Explicit ids match groups and direct chats; the direct-chat
// switch fails closed when a Lark item has no verifiable type. Non-Lark sources are untouched unless named explicitly.
// inboxVisibilityThingItem gives pre-admission batches the same metadata-only decision as stored items. No body or
// connector call is needed: migrated Lark blocks, generic chat tags/kind and the legacy chat:<feed> thread are enough.
func ThingItem(source string, t connector.InboxThing) *record.InboxItem {
	it := &record.InboxItem{Source: source}
	FillConnector(it, t)
	if t.Extra != nil && t.Extra.HasBlock() {
		SetBlocks(it, t.Extra)
	}
	if it.Lark == nil && source == record.MigratedConnectorID {
		if feed, ok := outboundvoice.LarkChatFeed(t.Thread); ok {
			it.Lark = &assistantwire.InboxLark{FeedID: feed, IsGroup: t.Kind == record.KindGroup || t.Kind == record.KindMention}
		}
	}
	return it
}
