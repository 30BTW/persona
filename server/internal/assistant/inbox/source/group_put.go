package source

import (
	"cmp"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/prompts"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// Put keeps an event the connector wrote (or the hub composed) for the append a, under the item's id: the model's
// title, summary and tier, or under the fallback a new event's title and rule tier with "By rule". Fallback messages
// joining an existing event leave its title, summary, urgency and triager unchanged and never lower its tier. The
// batch's rule floor may raise it, except that noise stays noise and a processing conversation keeps deciding its
// event's tier; only an actual rise replaces the reason with "By rule".
// A done existing event reopens by default; reopen:false or a matching mute keeps it done while its messages advance.
// An open event's fallback append can still need a fresh summary. Its count is the hub's (extra.count is not read
// for an event) and its start is set when it is made. An answer at the version the item has already is a repeat:
// nothing is stored or announced again (nil).
func (g *Grouping) Put(e Planned, a connector.GroupAppend, thing connector.InboxThing) ledger.Ref {
	var r ledger.Ref
	e.continues = a.Continues // a done event's follow-up continues it (Append)
	g.d.aside(func(b *Pass) {
		if it := b.putEvent(g, e, thing); it != nil {
			r = b.Ref(it)
			if !slices.Contains(g.saved, r) {
				g.saved = append(g.saved, r)
			}
		}
	})
	return r
}

func (b *Pass) putEvent(g *Grouping, e Planned, thing connector.InboxThing) *record.InboxItem {
	c, byModel, clip, oneLine := g.c, g.plan.model, textfmt.Clip, textfmt.OneLine
	it := b.Item(thing.ID)
	if it == nil {
		if r, ok := g.waiting[thing.ID]; ok {
			it = b.Of(r)
		}
	}
	if it != nil && it.HoldsLast(thing.Last) {
		return nil
	}
	wasDone := it != nil && it.DoneAt != nil
	var prev Seen
	if it != nil {
		prev = SeenOf(it)
	}
	if it == nil {
		it = &record.InboxItem{ID: thing.ID, Source: c.ID, Account: c.ID, AccountName: c.Name, StartedAt: thing.At}
		trust := c.Trusted
		it.SourceTrusted = &trust
		if x := thing.Extra; x != nil {
			if x.Source != "" {
				it.Source = x.Source
			}
			it.Account, it.AccountName = x.Account, x.AccountName
			if !x.StartedAt.IsZero() {
				it.StartedAt = x.StartedAt
			}
		}
	}
	// An event write can only lower trust: a privileged marker survives only when the item was trusted and this
	// writing source is trusted. A trusted source writing into an untrusted item never upgrades it.
	if it != nil {
		trust := it.FromTrustedSource() && c.Trusted
		it.SourceTrusted = &trust
	}
	count, started, title := it.Count, it.StartedAt, it.Title
	triagedAt, triageRev := it.TriagedAt, it.TriageRev
	summary, tier, reason, triagedBy, urgent, responseTier := it.Summary, it.Tier, it.Reason, it.TriagedBy, it.Urgent, it.ResponseTier
	if thing.Extra != nil {
		FillMigrated(it, thing)
	} else {
		thing.Tier = connector.Tier(inboxreconcile.EventRuleTier(thing)) // the rule tier, not a decision: set below
		FillConnector(it, thing)
	}
	// The event id belongs to the grouping. The original thread names its source.
	sourceThing := thing
	sourceThing.Thread = g.batch.Thread
	b.dir.SetExternalPath(it, sourceThing)
	// The hub assigns the messages, so it keeps the count (the connector's meta may hold only the newest ones): the
	// event had count, it takes these. Its start is set once, when it is made.
	it.Count, it.StartedAt = count+len(e.messages), started
	m := b.Muted(it)
	reopened := wasDone && (e.reopen == nil || *e.reopen) && m == nil
	keepDone := wasDone && !reopened
	it.Meta, it.Group = thing.Meta, &assistantwire.InboxGroup{Connector: c.ID, Thread: g.batch.Thread}
	if !keepDone {
		it.Read = false
	}
	// A composed event can share its batch cursor with another event. Use
	// its own most recent message as the receipt's source identity.
	b.NoteReceived(it, prev, nil, e.messages[max(0, len(e.messages)-1):]...)
	if reopened {
		it.RetireTurn(false)
		it.ClearDoneMarker()
		b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainReopened, Via: it.Source,
			Text: i18n.T(b.UserLang(), "assistant-inbox_chain.reopened")})
	}
	tierBefore := it.Tier
	owned := it.HandlesNewMessages()
	fallbackFloorRaised := false
	raiseFallbackFloor := func() {
		if floor, raised := inboxreconcile.ComputeFallbackFloorTier(tier, record.TierNoise, inboxreconcile.EventRuleTier(thing),
			owned, it.Handled(), e.dmJoined, e.dmAssigned, e.ruleFloorDefault, e.ruleFloor,
			func() string { return b.dir.EventTier(thing, it) }, higherTier); raised {
			it.Tier, it.Reason, it.ResponseTier = floor, ByRules(b.UserLang()), ""
			fallbackFloorRaised = true
		}
	}
	switch {
	case keepDone:
		// A wrap-up-only update advances the messages without retriaging or reopening the event. A fallback append still
		// takes its rule floor, including when a mute keeps the target done; a model closeout has no rule floor.
		it.Title, it.Summary, it.Tier, it.Reason, it.TriagedBy = title, summary, tier, reason, triagedBy
		it.Urgent, it.ResponseTier = urgent, responseTier
		tierBefore = tier
		if !byModel {
			raiseFallbackFloor()
		}
	case prev.Last() != "" && owned && !reopened:
		// Messages that join an event being handled follow it: its tier, words and urgency stay, even for a rewritten
		// direct-chat join; its processing conversation decides (inbox_handle.go). A reopen bypasses this branch so a
		// model reopen takes the model's triage; raiseFallbackFloor keeps a fallback reopen's handled triage unchanged.
		it.Title, it.Summary, it.Tier, it.Reason = title, summary, tier, reason
		it.TriagedBy = cmp.Or(it.TriagedBy, "model")
		it.Urgent, it.ResponseTier = urgent, responseTier
		tierBefore = tier // The fill's provisional rule tier is not a triage change.
	case byModel:
		if !it.KeepsWords() {
			summary = clip(oneLine(e.summary), 80)
			if it.TitleBy != record.TitleByAssistant {
				title, it.TitleBy = clip(oneLine(e.title), 40), titleByModel
			}
		}
		it.Title, it.Summary = title, summary
		it.Tier, it.Reason, it.TriagedBy = e.tier, clip(oneLine(e.reason), 30), "model"
		it.Urgent = e.urgent && e.tier == record.TierAction
		it.ResponseTier = inboxautoagent.ResolveTriageResponseTier(it.Tier, string(e.responseTier), it.Title, it.Summary, it.Preview, it.Context, it.Doc != nil, it.Mail != nil, it.Moment != nil)
		it.TriageRev = record.TierRev // decided now; a fallback append keeps the tier it had, and that tier's criteria
	case prev.Last() != "":
		// The fallback adds messages to an existing event; its structural title is only for new events. The saved tier,
		// not the fill's provisional rule tier, is the original against which this batch's floor may raise it.
		it.Title, it.Summary, it.Tier, it.Reason, it.TriagedBy = title, summary, tier, reason, triagedBy
		it.Urgent, it.ResponseTier = urgent, responseTier
		tierBefore = tier
		raiseFallbackFloor()
	default:
		tier := e.tier
		if tier == "" {
			tier = b.dir.EventTier(thing, it)
		}
		if t := inboxreconcile.FallbackEventTitle(e.title, it.Where); t != "" {
			it.Title = t
		}
		it.Summary, it.Tier, it.Reason, it.TriagedBy, it.TitleBy, it.ResponseTier = "", tier, ByRules(b.UserLang()), "rules", titleByRules, ""
		it.TriageRev = record.TierRev
	}
	policyChanged := false
	if !keepDone && !owned && (byModel || !it.Handled()) {
		policyChanged = b.ApplyPolicy(it)
	}
	it.TriagedAt, it.RuleOf = it.Last, ""
	switch {
	case fallbackFloorRaised && !policyChanged && higherTier(tierBefore, it.Tier) != tierBefore:
		// Only an actual final rise from this batch's fallback rule floor bypasses NoteTier's same-text dedup: a
		// conversation may since have concluded at a lower tier, making this a new decision despite the earlier text.
		b.ChainAdd(it, record.TriagedEntry(b.UserLang(), it))
	case !keepDone && (tierBefore != it.Tier || prev.Last() == ""):
		b.NoteTier(it)
	}
	if e.continues != "" && e.continues != it.ID {
		b.OfferParent(it, &record.InboxParent{Kind: ledger.ParentInbox, ID: e.continues, By: ledger.ParentByContinues})
	}
	b.OfferParent(it, Parent(thing))
	now := time.Now()
	if reopened && it.Agent != nil {
		// A close note belongs to the filing that just ended, not to the conversation's new turn.
		it.Agent.Pending = slices.DeleteFunc(it.Agent.Pending, func(n record.InboxNote) bool { return n.Name == prompts.NoteClosed })
		if inboxreconcile.ShouldReopenIntoLooking(g.twinOff, b.PolicyTwin(it) == ledger.TwinNever, it.FromTrustedSource(), it.Kind,
			it.Agent.SessionID, it.Context, it.ExternallyRouted(), it.VisibilityExcluded, it.Agent.Of, it.Last) {
			it.Agent.StartedAt, it.Agent.Back = nil, ""
			it.SetHandling(record.HandlingLooking, "", now)
		}
	}
	if m != nil && it.Open() {
		b.FileMuted(it, now, m)
	}
	if byModel && e.settled != "" && !keepDone && it.Open() && it.Tier != record.TierAction && !owned && record.CurrentSuggestion(it) == nil {
		b.SettleItem(it, e.settled, clip(oneLine(e.reason), 30), "", "", now)
	}
	it.GroupSummaryPending = !byModel && prev.Last() != "" && it.Open() && !it.HandlesNewMessages() && it.Context != ""
	if it.GroupSummaryPending {
		it.TriagedAt, it.TriageRev, it.RuleOf = triagedAt, triageRev, it.Last
	}
	if it.CheckingRoute() && !it.Urgent && b.Item(it.ID) == nil {
		g.waiting[it.ID] = b.Ref(it)
	} else {
		b.Publish(it)
	}
	return it
}

// EventTier is the tier the rules give an event: the connector's for the thing, else its source's.
func (d *Directory) EventTier(thing connector.InboxThing, it *record.InboxItem) string {
	return inboxreconcile.FallbackEventTier(thing, d.RuleTier(it), record.TierFYI)
}
