package source

import (
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Seen is what an item held before a collection moved it: received entries say what came in since.
type Seen struct {
	last  string
	count int
	uids  []uint32
}

// Last is the newest message it had, "" for a new item.
func (s Seen) Last() string { return s.last }

func SeenOf(it *record.InboxItem) Seen {
	s := Seen{last: it.Last, count: it.Count}
	if it.Mail != nil {
		s.uids = slices.Clone(it.Mail.UIDs)
	}
	return s
}

// noteReceived records the batch that just came into the item (its Last moved from prev's). A batch immediately after
// another received batch merges into that entry: its count and messages join the earlier ones, its time becomes the
// entry's, and the entry keeps the first batch's id and link. messages, when the caller has them (mail), are the
// batch's; else they are read from the item.
func (b *Pass) NoteReceived(it *record.InboxItem, prev Seen, messages []assistantwire.InboxChainMessage, sourceEvent ...string) {
	// Only this message's event (captureExternalInbox, below) carries the full text; later ones match on the preview.
	defer it.DropNewestText()
	if it.Last == prev.last && prev.last != "" {
		return
	}
	// followMerged consumes this per-round fact before the next collection. Unlike a timestamp comparison with the
	// survivor, it proves that this member itself advanced even when its source event is older than the survivor's.
	it.InvalidateExternalReview()
	it.MarkReceived()
	b.captureMove(it, sourceEvent)
	fresh := prev.last == "" && len(it.Chain) == 0
	n := max(it.Count-prev.count, 1)
	if fresh {
		n = max(it.Count, 1)
	}
	var lastAt time.Time
	if len(it.Chain) > 0 {
		lastAt = it.Chain[len(it.Chain)-1].At
	}
	e := record.InboxChainEntry{Kind: record.ChainReceived, Count: n, Sender: it.Sender, At: inboxcontext.ClampReceivedAt(it.UpdatedAt, time.Now(), lastAt), Via: it.Source}
	e.Text = record.ReceivedText(b.UserLang(), it, n, e.Sender)
	switch {
	case it.Lark != nil:
		e.Link = &record.InboxChainLink{Type: record.LinkSource, Position: batchStart(it, prev, n, fresh)}
	case it.Mail != nil:
		e.Link = &record.InboxChainLink{Type: record.LinkSource, UID: inboxcontext.FirstNewMailUID(it.Mail.UIDs, prev.uids)}
	default:
		e.Link = record.SourceLink(it)
	}
	if messages == nil {
		messages = ContextMessages(it.Context, n)
	}
	if len(messages) == 0 && strings.TrimSpace(it.Preview) != "" && n == 1 {
		messages = []assistantwire.InboxChainMessage{{Sender: it.Sender, Text: textfmt.Clip(textfmt.OneLine(it.Preview), chainText)}}
	}
	e.Messages = inboxcontext.TailSlice(messages, chainMost)
	if len(it.Chain) > 0 && it.Chain[len(it.Chain)-1].Kind == record.ChainReceived {
		last := &it.Chain[len(it.Chain)-1]
		b.Relist(it.ID)
		last.Count += e.Count
		last.At, last.Via = e.At, e.Via
		if last.Sender != e.Sender {
			last.Sender = ""
		}
		last.Text = record.ReceivedText(b.UserLang(), it, last.Count, last.Sender)
		last.Messages = inboxcontext.TailSlice(append(slices.Clone(last.Messages), e.Messages...), chainMost)
		return
	}
	b.ChainAdd(it, e)
}

func batchStart(it *record.InboxItem, prev Seen, n int, fresh bool) string {
	return inboxview.LarkBatchStart(it.Lark.StartPosition, it.Last, prev.last, n, fresh)
}

func ContextMessages(context string, n int) []assistantwire.InboxChainMessage {
	return inboxcontext.MapSlice(inboxview.ParseContextMessages(context, n, chainText), func(p [2]string) assistantwire.InboxChainMessage {
		return assistantwire.InboxChainMessage{Sender: p[0], Text: p[1]}
	})
}

// noteSelfReplied records that the user answered in the source itself, not through Persona.
func (b *Pass) NoteSelfReplied(it *record.InboxItem, at time.Time) {
	b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainSelfReplied, At: at.UTC(),
		Text: i18n.T(b.UserLang(), "assistant-inbox_chain.self_replied", i18n.Args{"source": b.name(it.Source)}), Link: &record.InboxChainLink{Type: record.LinkSource}})
}
