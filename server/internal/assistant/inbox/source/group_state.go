package source

import (
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/prompts"
)

// Reports takes the source's state reports out of its batches. A report names an existing grouped event and carries
// only what the owner did in the source; all item content and rules in it are ignored.
func Reports(things []connector.InboxThing) (rest, reports []connector.InboxThing) {
	return inboxreconcile.PartitionGroupStates(things, func(t connector.InboxThing) bool {
		return t.Group != nil && t.Group.Batch == "" && len(t.Group.New) == 0
	})
}

// Reported applies the reports of the source id and returns what they changed.
//
// Reports repeat until the event takes new messages. A reply is therefore recorded once per Last position (RepliedOf,
// which outlives the chain's cap), and a read only while Read is false; group.append clears Read when new messages
// arrive. A read caused by Persona's own reply, or following a reply already recorded at that position, only sets Read.
// With the AI twin off, these changes are still recorded, but an existing conversation gets no note or wake and is not
// moved to Looking. loc is the user's zone.
func (d *Desk) Reported(id string, reports []connector.InboxThing, twin assistantwire.InboxAgentConfig, loc *time.Location) (changed []ledger.Ref) {
	now := time.Now()
	d.collect(func(b *Pass) {
		var items []*record.InboxItem
		fresh := map[*record.InboxItem]bool{}
		for _, t := range reports {
			it := b.Item(t.ID)
			if it == nil || !it.Open() || !inConversation(it, id, t.Thread) || !it.HoldsLast(t.Last) {
				continue
			}
			took := b.readReported
			if t.Done == connector.DoneReplied {
				took = b.replyReported
			} else if !t.Read {
				continue
			}
			if took(it, t, twin.Enabled, loc, now, fresh) && !slices.Contains(items, it) {
				items = append(items, it)
			}
		}
		b.AdmitFreshWakes(twin, now, fresh)
		changed = refsOf(b, items)
	})
	return changed
}

// replyReported takes that the owner answered in the source; false when there is nothing new in it.
func (b *Pass) replyReported(it *record.InboxItem, t connector.InboxThing, twin bool, loc *time.Location, now time.Time, fresh map[*record.InboxItem]bool) bool {
	hasConversation := it.Agent != nil && it.Agent.SessionID != ""
	reuseSlot := it.ConversationRunning()
	if it.OwnSend(t.Last) {
		return false // A confirmed reply Persona sent keeps the event waiting for the other side.
	}
	if SelfReplied(it, it.Last) {
		return false
	}
	b.d.host.OwnerActive(it.ChatKey(), t.At, now)
	b.RoundWrite(it)
	b.NoteSelfReplied(it, now)
	entry := &it.Chain[len(it.Chain)-1]
	entry.Via, entry.Link.Type, entry.Link.Position = it.Source, record.LinkSource, t.Last
	it.RepliedOf = it.Last
	action := inboxreconcile.DecideGroupRepliedAction(it.Suggestion != nil, record.ReplaceableReplyDraft(it, it.Suggestion),
		it.Suggestion != nil && it.Suggestion.Kind == record.SuggestConclusion && !it.Suggestion.Handback,
		record.LegacySuggestion(it) != nil, it.Handling != nil && it.Handling.State == record.HandlingAgent)
	if action.ClearSuggestion() {
		if it.Suggestion != nil && it.Suggestion.OnDemand {
			it.RememberRejectedDraft(it.Suggestion.Text)
		}
		it.Suggestion = nil
		it.ClearDraft()
	} else if action.DisarmAutoStart() && it.Suggestion != nil && it.Suggestion.Kind == record.SuggestAgent && it.Suggestion.AutoStartAt != nil {
		it.Suggestion.AutoStartAt, it.Suggestion.AutoStartPaused = nil, ""
	}
	it.ResetFollowChecks()
	if !hasConversation {
		if action.ClearSuggestion() {
			it.Done(now, connector.DoneReplied)
			b.CloseHandling(it, "self_replied", now)
		}
		return true
	}
	if action.SynthesizeFollow() {
		follow := record.DefaultFollow(now)
		if it.Follow != nil {
			follow.Who, follow.Next = it.Follow.Who, it.Follow.Next
		}
		it.Follow = follow
	}
	if action.KeepAgent() {
		it.SetHandling(record.HandlingAgent, "", now)
	} else if action.SetWaiting() {
		it.SetHandling(record.HandlingWaiting, "", now)
	}
	if twin {
		it.QueueWake(record.InboxNote{Name: prompts.NoteSelfReplied, Text: inboxreconcile.GroupStateReplyStamp(t.At, now, loc)}, reuseSlot, now)
		fresh[it] = it.Agent.DeferredAt != nil
	}
	return true
}

// readReported takes that the owner read the event in the source; false when it was read already.
func (b *Pass) readReported(it *record.InboxItem, t connector.InboxThing, twin bool, _ *time.Location, now time.Time, fresh map[*record.InboxItem]bool) bool {
	if it.Read {
		return false
	}
	hasConversation := it.Agent != nil && it.Agent.SessionID != ""
	reuseSlot := it.ConversationRunning()
	b.RoundWrite(it)
	it.Read = true
	hasPendingWake := it.Agent != nil && (it.Agent.Wake || it.Agent.DeferredAt != nil || it.Agent.State == record.AgentQueued)
	legacyRunning := it.Handling == nil && it.Agent != nil && it.Agent.State == record.AgentRunning
	switch inboxreconcile.DecideGroupReadAction(it.OwnSend(t.Last) || SelfReplied(it, it.Last), record.CurrentSuggestion(it) != nil,
		it.HandlingActive() || reuseSlot || legacyRunning, hasConversation, twin, it.Follow != nil, hasPendingWake, it.Tier) {
	case inboxreconcile.GroupReadWake():
		it.QueueWake(record.InboxNote{Name: prompts.NoteSelfRead}, reuseSlot, now)
		fresh[it] = it.Agent.DeferredAt != nil
	case inboxreconcile.GroupReadFile():
		b.File(it, now, connector.DoneRead)
		b.CloseHandling(it, "read", now)
	}
	return true
}

// SelfReplied reports whether last already has the idempotency marker of an answer the owner gave in the source.
func SelfReplied(it *record.InboxItem, last string) bool {
	return inboxreconcile.GroupStateHasSelfReply(it.SettledOf, it.RepliedOf, last, it.Chain, inboxcontext.PositionAfter,
		func(e record.InboxChainEntry) bool {
			return e.Kind == record.ChainSelfReplied && e.Link != nil && e.Link.Position == last
		})
}
