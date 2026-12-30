package source

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

// EntityStates says how the end of something outside (a merged pull request) settles the other items about it: whose
// items may be read, and whether the AI twin is on. The zero value changes nothing.
type EntityStates struct {
	index      *inboxview.EntityIndex[*record.InboxItem]
	visibility *assistantwire.InboxVisibilityConfig
	twin       bool
	ok         bool
	provider   func(source string) bool
}

// NewEntityStates is held to the Inbox's settings; provider says whether a source's things may be read.
func NewEntityStates(visibility *assistantwire.InboxVisibilityConfig, twin bool, provider func(source string) bool) EntityStates {
	return EntityStates{visibility: visibility, twin: twin, ok: true, provider: provider}
}

// Known reports whether the settings could be read.
func (rc EntityStates) Known() bool { return rc.ok }

func (d *Directory) SetExternalPath(it *record.InboxItem, thing connector.InboxThing) {
	via, _ := d.Subscription(it.Source)
	SetPath(it, via.Connector(), thing)
}

func SetPath(it *record.InboxItem, via string, thing connector.InboxThing) {
	var mailAcc, mailBox, mailThread, larkFeed string
	var larkAcc int
	if it.Mail != nil {
		mailAcc, mailBox, mailThread = it.Mail.AccountID, it.Mail.Mailbox, it.Mail.Thread
	}
	if it.Lark != nil {
		larkFeed, larkAcc = it.Lark.FeedID, it.Lark.AccountID
	}
	it.ExternalPath = inboxview.BuildExternalPath(
		it.Source, via, PostSource,
		it.Mail != nil, mailAcc, mailBox, mailThread,
		it.Lark != nil, larkFeed, larkAcc,
		thing,
	)
}

func GitHubRef(thing connector.InboxThing) assistantwire.ExternalRef {
	return inboxview.GitHubRef(thing)
}

func Tag(tags []connector.Tag, key string) string { return inboxview.ThingTag(tags, key) }

func EventIDs(it *record.InboxItem) []string {
	var mailMsgID, larkReplyTo, connURL string
	var mailGen uint32
	if it.Mail != nil {
		mailMsgID, mailGen = it.Mail.MessageID, it.Mail.Generation
	}
	if it.Lark != nil {
		larkReplyTo = it.Lark.ReplyTo
	}
	if it.Connector != nil {
		connURL = it.Connector.URL
	}
	return inboxview.ExternalEventIDs(it.ExternalPath, it.Last, mailMsgID, mailGen, larkReplyTo, connURL)
}

// Each pass gets a private index. The collection releases the
// lock between sources, so the round's stored context must stay unindexed.
func (b *Pass) entityIndex() *inboxview.EntityIndex[*record.InboxItem] {
	return inboxview.NewEntityIndex(b.Rows(), func(it *record.InboxItem) ([]assistantwire.ExternalRef, *assistantwire.InboxFollow) {
		if it == nil || !it.Open() {
			return nil, nil
		}
		return it.ExternalPath, it.Follow
	})
}

func (b *Pass) roundEntityRecon() EntityStates {
	if b.Running() && b.states.ok && !b.Scoped() {
		rc := b.states
		rc.index = b.entityIndex()
		return rc
	}
	return EntityStates{}
}

func (rc EntityStates) excluded(b *Pass, it *record.InboxItem) bool {
	if !rc.ok || it == nil || it.VisibilityExcluded {
		return true
	}
	return rc.provider == nil || !rc.provider(it.Source) || b.Excluded(it, rc.visibility)
}

func TerminalState(it *record.InboxItem) (assistantwire.ExternalRef, assistantwire.ExternalEntityState, bool) {
	if it == nil || len(it.ExternalPath) == 0 {
		return assistantwire.ExternalRef{}, "", false
	}
	var threadState string
	var tags []connector.Tag
	if it.Connector != nil {
		threadState, tags = it.Connector.ThreadState, it.Connector.Tags
	}
	return inboxview.ExtractTerminalEntityState(it.ExternalPath, threadState, tags)
}

func entityMark(ref assistantwire.ExternalRef) assistantwire.TaskID {
	return assistantwire.TaskID("entity:" + inboxview.CanonicalEntityKey(ref))
}

func hasPendingSendAttempt(it *record.InboxItem) bool {
	return slices.ContainsFunc(it.SuggestionAttempts, func(a *record.InboxSuggestionAttempt) bool {
		return a != nil && (a.Status == record.SuggestionSending || a.Status == record.SuggestionUnknown)
	})
}

// reconcileExternalEntityStateLocked supersedes stale open siblings and wakes matching external-entity waits.
func (b *Pass) EndEntity(excludeIDs map[string]bool, ref assistantwire.ExternalRef, state assistantwire.ExternalEntityState, now time.Time, inRound bool, rc EntityStates, existing map[string]*ledger.Write) ([]*record.InboxItem, []*ledger.Write) {
	if !rc.ok {
		return nil, nil
	}
	markID := entityMark(ref)
	rows := b.Rows()
	if rc.index != nil {
		rows = rc.index.Candidates(ref)
	}
	cands := make([]inboxview.EntityCandidate, 0, len(rows))
	for _, it := range rows {
		if it == nil || !it.Open() {
			continue
		}
		sug := record.CurrentSuggestion(it)
		isExtFollow := it.Follow != nil && it.Follow.TargetKind == assistantwire.FollowTargetExternalEntity
		hasUnsentReply := sug != nil && sug.Kind == record.SuggestReply ||
			it.Suggestion != nil && it.Suggestion.Kind == record.SuggestReply && it.Suggestion.OnDemand ||
			it.Agent != nil && strings.TrimSpace(it.Agent.Draft) != "" ||
			hasPendingSendAttempt(it)
		activeHandling := sug != nil && (sug.Kind != record.SuggestConclusion || sug.Handback || isExtFollow) ||
			it.Handling != nil && (it.Handling.State == record.HandlingLooking || it.Handling.State == record.HandlingAgent) ||
			it.Agent != nil && (it.Agent.Wake || it.Agent.DeferredAt != nil || it.Agent.State == record.AgentRunning || it.Agent.State == record.AgentQueued) ||
			it.Follow != nil && !isExtFollow && (it.Follow.CheckAt != nil || it.Follow.Due || it.Handling != nil && it.Handling.State == record.HandlingWaiting)
		fKind, fRef, fPending := inboxview.EntityFollowState(it.Follow, now)
		cands = append(cands, inboxview.NewEntityCandidate(
			it.ID, it.Kind, it.Tier, true, rc.excluded(b, it), b.Muted(it) != nil,
			hasUnsentReply, activeHandling, it.ExternalPath, fKind, fRef, fPending, it.TaskEventMark(markID).Key == string(state),
		))
	}
	plan := inboxview.PlanEntityStateReconciliation(excludeIDs, ref, state, cands)
	if plan.Empty() {
		return nil, nil
	}
	lang := b.UserLang()
	var items []*record.InboxItem
	var writes []*ledger.Write
	write := func(target *record.InboxItem, mutate func()) {
		var w *ledger.Write
		reused := false
		if inRound {
			b.RoundWrite(target)
		} else if existing != nil && existing[target.ID] != nil {
			w, reused = existing[target.ID], true
		} else {
			w = ledger.BeginWrite(target)
			if existing != nil {
				existing[target.ID] = w
			}
		}
		mutate()
		if w != nil {
			b.Settle(w)
			if !reused {
				writes = append(writes, w)
			}
		}
		items = append(items, target)
	}
	for _, id := range plan.SupersedeIDs() {
		target := b.Item(id)
		if target == nil || !target.Open() {
			continue
		}
		write(target, func() {
			if target.Connector != nil {
				target.Connector.ThreadState = string(state)
			}
			reason := inboxview.EntitySupersededReason(lang, state)
			target.Reason = reason
			target.Done(now, "superseded")
			b.CloseHandling(target, "superseded", now)
			b.ChainAdd(target, record.InboxChainEntry{Kind: record.ChainDone, At: now.UTC(), By: "superseded", Text: inboxview.EntitySupersededChainText(lang), Detail: reason})
		})
	}
	for _, id := range plan.WakeIDs() {
		target := b.Item(id)
		if target == nil || !target.Open() || target.Follow == nil {
			continue
		}
		write(target, func() {
			target.MarkTaskEvent(markID, string(state))
			text := inboxview.EntityTerminalChainText(lang, state)
			if n := len(target.Chain); n == 0 || target.Chain[n-1].Kind != record.ChainCheck || target.Chain[n-1].Text != text {
				b.ChainAdd(target, record.InboxChainEntry{Kind: record.ChainCheck, At: now.UTC(), Via: record.ViaAssistant, Text: text, Detail: target.Follow.Next})
			}
			if rc.twin && target.Agent != nil && target.Agent.SessionID != "" && target.Agent.Of == target.Last &&
				target.Handling != nil && target.Handling.State == record.HandlingWaiting {
				nowUTC := now.UTC()
				target.Follow.CheckAt, target.Follow.Due = &nowUTC, false
			} else {
				target.Follow.CheckAt, target.Follow.Due = nil, true
				target.Tier = record.TierAction
				if target.Handling != nil {
					target.SetHandling(record.HandlingDone, "", now)
				}
			}
		})
	}
	return items, writes
}

func (b *Pass) EndEntitiesOf(changed []*record.InboxItem, excludeIDs map[string]bool, now time.Time, inRound bool, rc EntityStates) []*record.InboxItem {
	if !rc.ok {
		return changed
	}
	if rc.index == nil && len(changed) > 1 {
		rc.index = b.entityIndex()
	}
	for _, it := range slices.Clone(changed) {
		if it == nil || b.Item(it.ID) != it || rc.excluded(b, it) || b.Muted(it) != nil {
			continue
		}
		if ref, st, ok := TerminalState(it); ok {
			ex := excludeIDs
			if ex == nil {
				ex = map[string]bool{it.ID: true}
			}
			extra, _ := b.EndEntity(ex, ref, st, now, inRound, rc, nil)
			for _, x := range extra {
				if !slices.Contains(changed, x) {
					changed = append(changed, x)
				}
			}
		}
	}
	return changed
}

func (b *Pass) EndEntitiesAdmitted(in []*ledger.Write, rc EntityStates, now time.Time) []*ledger.Write {
	if !rc.ok || len(in) == 0 {
		return in
	}
	if len(in) > 1 {
		rc.index = b.entityIndex()
	}
	byID := make(map[string]*ledger.Write, len(in))
	for _, w := range in {
		byID[w.Ref().ID()] = w
	}
	for _, w := range slices.Clone(in) {
		it := b.Of(w.Ref())
		if it == nil || !it.Open() || b.Item(it.ID) != it || rc.excluded(b, it) || b.Muted(it) != nil {
			continue
		}
		if ref, st, ok := TerminalState(it); ok {
			_, extra := b.EndEntity(map[string]bool{it.ID: true}, ref, st, now, false, rc, byID)
			in = append(in, extra...)
		}
	}
	return in
}

func terminalEventID(state assistantwire.ExternalEntityState, cursor string, ref assistantwire.ExternalRef) string {
	return "entity-state:" + string(state) + ":" + cmp.Or(cursor, string(ref.Item.ID))
}

// Admits reports whether what a source brings may settle the items about the same thing.
func (rc EntityStates) Admits(source string, it *record.InboxItem) bool {
	return rc.provider != nil && rc.provider(source) && !it.IsVisibilityExcluded(rc.visibility)
}

// Ended settles the other items about what it says has ended, outside a collection; the writes are the caller's to save.
func (d *Desk) Ended(r ledger.Ref, states EntityStates, now time.Time) (writes []*ledger.Write) {
	if !states.ok {
		return nil
	}
	d.aside(func(b *Pass) {
		it := b.Of(r)
		if it == nil || b.Item(r.ID()) != it || states.excluded(b, it) || b.Muted(it) != nil {
			return
		}
		if ref, st, ok := TerminalState(it); ok {
			_, writes = b.EndEntity(map[string]bool{it.ID: true}, ref, st, now, false, states, nil)
		}
	})
	return writes
}
