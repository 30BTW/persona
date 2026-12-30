package source

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/connectorwire"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// How an item was settled in its source: the group answer's "settled", the settle model's "state".
const (
	SettledReplied = "replied" // the owner answered in the source
	SettledOver    = "over"    // the other side closed it, or someone else answered
	// SettledCommitted: the owner took on more work; the item stays open and is offered a to-do (#21483).
	SettledCommitted = "committed"
)

// SettlePerPass is how many items one pass looks at.
const SettlePerPass = 8

// settling is what the passes over open items keep, under the ledger's hold. Memory only.
type settling struct {
	asked map[string]time.Time // when each item was last looked at
	seen  map[string]string    // the newest later position the model said "open" to, by item
}

// JudgeAgain lets the next pass take the item again instead of after the recheck interval.
func (b *Pass) JudgeAgain(id string) { delete(b.d.settling.asked, id) }

// JudgeAgain is Pass.JudgeAgain in a step of its own.
func (d *Desk) JudgeAgain(id string) { d.aside(func(b *Pass) { b.JudgeAgain(id) }) }

// SettleItem files an open item handled elsewhere: how is SettledReplied (done_by replied, a self_replied entry at
// position) or SettledOver (done_by manager, a done entry saying so); why is the model's short reason, evidence the
// newest position it looked at ("": the item's own newest). Any superseded reply draft is cleared and handling closed;
// it reports whether a stop notice was queued for a bound processing conversation.
func (b *Pass) SettleItem(it *record.InboxItem, how, why, position, evidence string, now time.Time) bool {
	closed := false
	switch how {
	case SettledReplied:
		b.d.host.OwnerActive(it.ChatKey(), now, now)
		closed = b.ClearSupersededDraft(it, "self_replied", true, now)
		b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainSelfReplied, At: now.UTC(), Via: it.Source, Detail: why,
			Link: &record.InboxChainLink{Type: record.LinkSource, Position: position},
			Text: i18n.T(b.UserLang(), "assistant-inbox_chain.self_replied", i18n.Args{"source": b.name(it.Source)})})
		it.Done(now, "replied")
	case SettledOver:
		closed = b.ClearSupersededDraft(it, "read", true, now)
		it.Done(now, record.DoneByManager)
		b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainDone, At: now.UTC(), By: record.DoneByManager, Detail: why,
			Text: i18n.T(b.UserLang(), "assistant-inbox_chain.done_over")})
	default:
		return false
	}
	it.SettledOf = cmp.Or(evidence, position, it.Last)
	it.OwnerResponse = nil
	return closed
}

// settleResponse files the item on the owner's own reply or reaction, and reports what SettleItem does.
func (b *Pass) settleResponse(it *record.InboxItem, r connectorwire.OwnerResponse, why string, now time.Time) bool {
	if r.Kind != connectorwire.OwnerResponseReaction {
		b.d.host.OwnerActive(it.ChatKey(), r.At, now)
		return b.SettleItem(it, SettledReplied, why, r.Position, r.Position, now)
	}
	closed := b.ClearSupersededDraft(it, "self_replied", true, now)
	b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainSelfReplied, At: now.UTC(), Via: it.Source, Detail: why,
		Text: i18n.T(b.UserLang(), "assistant-inbox_chain.self_reacted", i18n.Args{"source": b.name(it.Source)})})
	it.Done(now, "replied")
	it.SettledOf = r.Position
	it.OwnerResponse = nil
	return closed
}

// offerFollowUp puts a to-do suggestion on the item for the follow-up the owner took on, cleanly replacing any waiting
// reply draft; nothing is created until they confirm it. false when nothing was offered.
func (b *Pass) offerFollowUp(it *record.InboxItem, text string, now time.Time) bool {
	text = textfmt.Clip(textfmt.OneLine(text), 200)
	if text == "" || !SettleAllowed(it) {
		return false
	}
	if record.LegacySuggestion(it) != nil {
		it.SuggestSeq = max(it.SuggestSeq, 1)
	}
	if g := record.CurrentSuggestion(it); g != nil {
		it.SuggestSeq = max(it.SuggestSeq, g.Version)
	}
	b.ClearSupersededDraft(it, "", false, now)
	it.SuggestSeq++
	it.Suggestion = &record.InboxSuggestion{Version: it.SuggestSeq, Kind: record.SuggestTodo, Text: text, At: now.UTC()}
	b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainHandling, At: now.UTC(), Detail: text,
		Text: i18n.T(b.UserLang(), "assistant-inbox_chain.suggested_todo")})
	return true
}

// settleAnchor is the message id to read around: InboxLark.ReplyTo when present, else the newest message id named in
// Context ("… (id=<id>…)"), or "" when none is known.
func settleAnchor(it *record.InboxItem) string {
	if it == nil || it.Lark == nil {
		return ""
	}
	if anchor := strings.TrimSpace(it.Lark.ReplyTo); anchor != "" {
		return anchor
	}
	return inboxcontext.ExtractLastContextID(it.Context)
}

// settleConversation is the connector and conversation thread to read for a Lark item: a grouping event's own
// connector/thread, or for an ungrouped migrated Lark direct chat its migrated connector and chat thread ("chat:<feed>"
// or "chat:<account>:<feed>").
func settleConversation(it *record.InboxItem) (connectorID, thread string, ok bool) {
	if it == nil || it.Lark == nil {
		return "", "", false
	}
	var gc, gt string
	if it.Group != nil {
		gc, gt = it.Group.Connector, it.Group.Thread
	}
	return inboxreconcile.ExtractSettleConversation(true, it.Group != nil, gc, gt, it.Source, record.MigratedConnectorID, it.Connector != nil, it.Lark.IsGroup, it.Kind, it.Lark.FeedID, record.MigratedThread(it))
}

// SettleCandidate: an open "Needs you" Lark event (grouped, or an ungrouped migrated direct chat) without connector
// owner-response evidence (which owns the item through OwnerResponseCandidate, so that the two never undo each other's
// record), not actively handled by its conversation, not waiting on Persona's own send, with no suggestion other than a
// replaceable reply draft, and whose newest message from someone else is known.
func SettleCandidate(it *record.InboxItem) bool {
	if !it.Open() || it.VisibilityExcluded || it.ExternallyRouted() || it.Tier != record.TierAction ||
		it.Lark == nil || it.Last == "" || it.OwnerResponse != nil ||
		ConversationHandles(it) || it.OwnSend("") || !SettleAllowed(it) ||
		settleAnchor(it) == "" {
		return false
	}
	_, _, ok := settleConversation(it)
	return ok
}

// readable is SettleCandidate that also skips connectors known not to answer what is around a message.
func (b *Pass) readable(it *record.InboxItem) bool {
	if !SettleCandidate(it) {
		return false
	}
	connectorID, _, ok := settleConversation(it)
	return ok && b.dir.Groups(connectorID)
}

// responded reports whether the connector reported the owner's reply or reaction and it is not judged yet.
func (b *Pass) responded(it *record.InboxItem) bool {
	return OwnerResponseCandidate(it) && b.d.settling.seen[it.ID] != it.OwnerResponse.Position
}

// SettleBatch takes the open "Needs you" items one pass looks at, those not looked at for every, the longest unasked
// first.
func (d *Desk) SettleBatch(now time.Time, every time.Duration) (batch []ledger.Ref) {
	d.aside(func(b *Pass) {
		items := inboxcontext.SelectSettleBatch(b.Rows(), d.settling.asked, d.settling.seen, now, every, SettlePerPass,
			func(it *record.InboxItem) string { return it.ID },
			(*record.InboxItem).Open,
			func(it *record.InboxItem) time.Time { return it.UpdatedAt },
			func(it *record.InboxItem) bool { return b.readable(it) || OwnerResponseCandidate(it) },
			func(it *record.InboxItem) bool { return b.readable(it) || b.responded(it) })
		batch = refsOf(b, items)
	})
	return batch
}

// SettleBy says how an item of the batch is judged now: on what the connector reported the owner did, or by reading its
// conversation; neither when it needs no look any more.
func (d *Desk) SettleBy(r ledger.Ref) (response, conversation bool) {
	d.aside(func(b *Pass) {
		it := b.Of(r)
		if it == nil {
			return
		}
		response = b.responded(it)
		conversation = !response && b.readable(it)
	})
	return response, conversation
}

// SettleUndone has the items whose filing could not be stored judged again at the next pass.
func (d *Desk) SettleUndone(filed []*ledger.Write) {
	d.aside(func(b *Pass) {
		for _, w := range filed {
			if w.Undone() {
				delete(d.settling.seen, w.Ref().ID())
				b.JudgeAgain(w.Ref().ID())
			}
		}
	})
}

// Settling is an item as it is when one asks whether it was handled in its source. The model is asked about this copy,
// and what it says is applied only while the item still is the same.
type Settling struct {
	d                         *Desk
	ref                       ledger.Ref
	copied                    record.InboxItem
	version                   int
	connector, thread, anchor string
	asked                     string
	// others are the newest positions of the conversation's other open events: in a direct chat, the owner's message
	// after one of those answers that one, not necessarily this.
	others []string
}

func settlingOf(it *record.InboxItem) Settling {
	return Settling{copied: it.SourceCopy(), version: SuggestionVersion(it)}
}

// SettlingOf is a Lark item with its conversation, by itself; false when there is none to read.
func SettlingOf(it *record.InboxItem) (Settling, bool) {
	v := settlingOf(it)
	var ok bool
	v.connector, v.thread, ok = settleConversation(it)
	v.anchor = settleAnchor(it)
	return v, ok && v.anchor != ""
}

// Conversation is the item with the conversation to read, and the other open events there.
func (d *Desk) Conversation(r ledger.Ref) (v Settling, ok bool) {
	d.aside(func(b *Pass) {
		it := b.Of(r)
		if it == nil {
			return
		}
		v, ok = b.Conversation(it)
		v.ref = r
	})
	return v, ok
}

func (b *Pass) Conversation(it *record.InboxItem) (Settling, bool) {
	if !b.readable(it) {
		return Settling{}, false
	}
	v, ok := SettlingOf(it)
	if !ok {
		return Settling{}, false
	}
	v.d, v.asked = b.d, b.d.settling.seen[it.ID]
	b.Kept(func(o *record.InboxItem) {
		if o == it || !o.Open() {
			return
		}
		if c, t, ok := settleConversation(o); ok && c == v.connector && t == v.thread {
			v.others = append(v.others, o.Last)
		}
	})
	return v, true
}

// Response is the item with what its connector reported the owner did.
func (d *Desk) Response(r ledger.Ref) (v Settling, ok bool) {
	d.aside(func(b *Pass) {
		it := b.Of(r)
		if it == nil {
			return
		}
		if ok = b.responded(it); ok {
			v = settlingOf(it)
			v.ref = r
			v.d = d
		}
	})
	return v, ok
}

// Item is the copy the model is asked about.
func (v Settling) Item() *record.InboxItem { return &v.copied }

// Connector, Thread and Anchor are where to read: the connector, its conversation and the message to read around.
func (v Settling) Connector() string { return v.connector }
func (v Settling) Thread() string    { return v.thread }
func (v Settling) Anchor() string    { return v.anchor }

// Asked is the newest position the model already said "open" to, and Others the newest of the other open events.
func (v Settling) Asked() string    { return v.asked }
func (v Settling) Others() []string { return slices.Clone(v.others) }

// Verdict is what the messages around the item say without a model: how, resting on position at, and the newest later one.
func (v Settling) Verdict(msgs []inboxcontext.SettleMessage) (how, at, newest string) {
	it := &v.copied
	return inboxcontext.EvalSettleVerdict(v.anchor, it.Context, it.Last, it.Lark.StartPosition, it.SettledOf, it.Lark.IsGroup, v.others, msgs)
}

// Concerns reports whether the messages after the item concern the owner, or came after what a model read (modelRead).
func (v Settling) Concerns(modelRead func(pos string) bool, msgs []inboxcontext.SettleMessage, named func(string) bool) bool {
	it := &v.copied
	return inboxcontext.SettleConcernsOwner(v.anchor, it.Context, it.Last, it.Lark.StartPosition, it.SettledOf, v.asked, it.Lark.IsGroup, modelRead, msgs, named)
}

// Read applies what the model said of the conversation up to position newest: how "" leaves the item open, and at is the
// position the verdict rests on. The write is the caller's to save, nil when nothing changed; tell says that the item's
// conversation is to hear of its end once that is saved.
func (v Settling) Read(how, why, todo, at, newest string, now time.Time) (w *ledger.Write, tell bool) {
	v.d.aside(func(b *Pass) {
		it := b.Of(v.ref)
		if it == nil {
			return
		}
		if !b.readable(it) || it.Last != v.copied.Last || it.SettledOf != v.copied.SettledOf || SuggestionVersion(it) != v.version {
			// Moved (or a fresh draft replaced the card) while the model was asked: look again on the next pass.
			b.JudgeAgain(it.ID)
			return
		}
		b.d.settling.seen[it.ID] = newest
		if how == "" {
			return
		}
		change := ledger.BeginWrite(it)
		if how != SettledCommitted {
			tell = b.SettleItem(it, how, why, at, newest, now)
		} else if !b.offerFollowUp(it, inboxreconcile.FirstNonBlank(todo, it.Summary), now) {
			return
		}
		b.Settle(change)
		w = change
	})
	return w, tell
}

// Responded applies what the model said of the owner's reply or reaction, as Read does. moved says that the item changed
// while the model was asked: the answer is for what it held then, and the next pass looks again rather than a recheck
// interval later, which would leave a new reply unjudged for that long.
func (v Settling) Responded(how, why, todo string, now time.Time) (w *ledger.Write, tell, moved bool) {
	v.d.aside(func(b *Pass) {
		it := b.Of(v.ref)
		if it == nil {
			return
		}
		r := *v.copied.OwnerResponse
		if moved = !OwnerResponseCandidate(it) || *it.OwnerResponse != r || SuggestionVersion(it) != v.version; moved {
			b.JudgeAgain(it.ID)
			return
		}
		change := ledger.BeginWrite(it)
		switch how {
		case SettledReplied:
			tell = b.settleResponse(it, r, why, now)
		case SettledOver:
			tell = b.SettleItem(it, SettledOver, why, "", r.Position, now)
		case SettledCommitted:
			b.d.settling.seen[it.ID] = r.Position
			if !b.offerFollowUp(it, inboxreconcile.FirstNonBlank(todo, r.Text, it.Summary), now) {
				return
			}
		default:
			b.d.settling.seen[it.ID] = r.Position
			return
		}
		b.Settle(change)
		w = change
	})
	return w, tell, moved
}
