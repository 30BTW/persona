package source

import (
	"crypto/sha1"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxreconcile"
	"github.com/nwverse/persona/server/internal/assistant/inboxrun"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
	"github.com/nwverse/persona/server/internal/connectorwire"
)

// sameTrust keeps one collection from merging an item whose host trust state differs. Rows written before the marker
// read as untrusted; Book.Stored backfills the qualifying built-in Lark CLI rows first.
func sameTrust(it *record.InboxItem, trusted bool) bool { return it.FromTrustedSource() == trusted }

// applyConnector turns a connector's things into items: one open item per thread gathers its later
// moves until it is done; an exact-ID recovery retains its selected moves separately. A move after done starts
// a new item; a thing that is over closes its open item.
func (b *Pass) ApplyConnector(id, name string, things []connector.InboxThing, now time.Time, trusted bool) []*record.InboxItem {
	rc := b.roundEntityRecon()
	var changed, renamed []*record.InboxItem
	changed = append(changed, b.migrateReleaseThreads(id, things)...)
	scoped := b.Scoped()
	if name != "" && !scoped {
		// A connector renamed (a new localized name, say) renames its items too, not only the ones that move next.
		for _, it := range b.Rows() {
			if it.Source == id && it.Connector != nil && it.AccountName != name {
				b.RoundWrite(it)
				it.AccountName = name
				renamed = append(renamed, it)
			}
		}
	}
	type move struct{ thread, last string }
	selected := make(map[move]*record.InboxItem, len(things))
	recoveredOpen := map[string]*record.InboxItem{}
	for _, t := range things {
		selected[move{inboxcontext.ActivityThread(t.Kind, t.Thread, t.URL, t.Tags), t.Last}] = nil
	}
	selectMove := func(it *record.InboxItem, last string) {
		key := move{it.ActivityThread(), last}
		if prior, ok := selected[key]; ok && (prior == nil || ledger.NewerItem(it, prior)) {
			selected[key] = it
		}
	}
	b.Each(func(it *record.InboxItem) {
		if it.Source != id || it.Connector == nil || !sameTrust(it, trusted) || (!scoped && !it.Connector.Replay) {
			return
		}
		thread := it.ActivityThread()
		selectMove(it, it.Last)
		if it.LastAlias != "" {
			selectMove(it, it.LastAlias)
		}
		if !scoped && it.DoneAt == nil {
			if prior := recoveredOpen[thread]; prior == nil || ledger.NewerItem(it, prior) {
				recoveredOpen[thread] = it
			}
		}
	})
	index := b.Threads(func(it *record.InboxItem) (string, bool) {
		if it.Source != id || it.Connector == nil || !sameTrust(it, trusted) {
			return "", false
		}
		if scoped {
			_, lastSelected := selected[move{it.ActivityThread(), it.Last}]
			_, aliasSelected := selected[move{it.ActivityThread(), it.LastAlias}]
			if lastSelected || it.LastAlias != "" && aliasSelected {
				return "", false // another selected move must not absorb this activity, even on a retry
			}
		}
		if it.Connector.Replay && it.DoneAt == nil {
			// An ordinary move must establish that it follows a recovered one before advancing it.
			return "", false
		}
		return it.ActivityThread(), true
	}, nil)
	// A reply can precede its request within one collection. Revisit unmatched
	// dated replies once after the remaining moves, without changing the input.
	initial := len(things)
	things = slices.Clip(things)
	for i := 0; i < len(things); i++ {
		t := things[i]
		// Explicit migration can re-present an already persisted move under a new thread. Keep its original member.
		migratedDuplicate := false
		if t.ReleaseEntity.Key() != "" {
			b.Each(func(it *record.InboxItem) {
				if it.Source == id && it.Connector != nil && sameTrust(it, trusted) && it.HoldsLast(t.Last) && it.Connector.ReleaseEntity.Key() == t.ReleaseEntity.Key() && slices.Contains(t.ReleaseLegacyThreads, it.Connector.Thread) {
					migratedDuplicate = true
				}
			})
		}
		if migratedDuplicate {
			continue
		}
		thread := inboxcontext.ActivityThread(t.Kind, t.Thread, t.URL, t.Tags)
		open, done := index.OpenFor(thread)
		if open != nil && inboxreconcile.CanAliasLast(t, open.Last, open.LastAlias, open.UpdatedAt, scoped,
			len(open.MergedFrom) != 0 || len(open.VisibilityContentRefs) != 0) {
			b.RoundWrite(open)
			open.LastAlias = t.Last
			b.Silently(open)
		}
		if open == nil && done != nil && (t.ReleaseEntity.Key() != "" || done.Connector.ReleaseEntity.Key() != "") {
			open, done = done, nil
		}
		// Media enriches an exact saved move even when Done or a selected recovery
		// takes an early return below. Completion and unread/count state stay intact.
		for _, item := range []*record.InboxItem{open, done, selected[move{thread, t.Last}]} {
			if item == nil || item.Connector == nil || !item.HoldsLast(t.Last) || len(t.PreviewMedia) == 0 ||
				slices.Equal(item.Connector.PreviewMedia, t.PreviewMedia) {
				continue
			}
			b.RoundWrite(item)
			item.Connector.PreviewMedia = slices.Clone(t.PreviewMedia)
			if !slices.Contains(changed, item) {
				changed = append(changed, item)
			}
		}
		if exact := selected[move{thread, t.Last}]; exact != nil {
			if !exact.HoldsLast(t.Last) {
				continue // ordinary activity already advanced this recovered row in the same batch
			}
			if exact.Connector.OwnerAssigned != t.OwnerAssigned || !slices.Equal(exact.Connector.Tags, t.Tags) ||
				scoped && exact.DoneAt == nil && !exact.Connector.Replay {
				b.RoundWrite(exact)
				exact.Connector.OwnerAssigned, exact.Connector.Tags = t.OwnerAssigned, t.Tags
				if scoped && exact.DoneAt == nil {
					exact.Connector.Replay = true
				}
				if !slices.Contains(changed, exact) {
					changed = append(changed, exact)
				}
			}
			if exact.DoneAt != nil {
				continue // recovery must not reopen an already handled selected activity
			}
			open, done = exact, nil
		} else if scoped {
			open = nil // only the exact selected message may be changed; keep the completed-thread guard
		} else if recovered := recoveredOpen[thread]; recovered != nil && recovered.DoneAt == nil &&
			recovered.Connector.Replay && t.At.After(recovered.UpdatedAt) &&
			(open == nil || ledger.NewerItem(recovered, open)) &&
			(done == nil || (!done.HoldsLast(t.Last) && t.At.After(done.UpdatedAt))) {
			open = recovered
		}
		// The script ran outside the book lock. A concurrent collection or an
		// owner reopening this move wins over every first-ingest verdict.
		command := id == inboxrun.SourceID && t.Kind == "command"
		if command && open != nil && open.HoldsLast(t.Last) {
			continue
		}
		filtered := command && t.Done == connector.DoneRead && open == nil
		if t.Done != "" && !filtered {
			if t.Done == connector.DoneReplied {
				if open == nil && !scoped && i+1 < initial && !t.At.IsZero() && t.Last != "" {
					things = append(things, t)
					continue
				}
				if open != nil && !replyApplies(open, t) {
					continue
				}
			}
			if open != nil {
				// The user's reply is evidence for the settle pass, not a filing (inbox_owner_response.go).
				if deferred, moved := b.deferOwnerReply(open, t, now); deferred {
					if moved && !slices.Contains(changed, open) {
						changed = append(changed, open)
					}
					continue
				}
			}
			if open != nil && b.SettleThing(open, t, now) {
				if len(open.ExternalPath) == 0 {
					b.dir.SetExternalPath(open, t)
					rc.index.Note(open.ID)
				}
				index.Note(open)
				if !slices.Contains(changed, open) {
					changed = append(changed, open)
				}
			}
			if !scoped {
				changed = b.applyConnectorTerminalEntityLocked(rc, id, open, done, t, now, changed)
			}
			continue
		}
		if open != nil {
			// A thing older than the item's newest move is an earlier move read again (a connector restarted, or
			// several notifications of one thread): not a new move, and it never winds the item back.
			if !open.HoldsLast(t.Last) {
				if !moveApplies(open, t) {
					continue
				}
				prev := SeenOf(open)
				b.RoundWrite(open)
				open.Count += inboxview.MoveCount(t)
				FillConnector(open, t)
				b.dir.SetExternalPath(open, t)
				rc.index.Note(open.ID)
				b.ReplaceContext(open, open.Context)
				index.Note(open)
				// Capture against this move's read state. The read pass below applies its receipt.
				open.Read = t.Read
				b.NoteReceived(open, prev, nil)
				if t.Tier != "" {
					b.NoteTier(open)
				}
				if open.DoneAt == nil {
					open.Read = false
				}
				b.OfferParent(open, Parent(t))
				changed = append(changed, open)
			} else if t.Tier != "" && !open.KeepExternalDecision() && (open.Tier != string(t.Tier) || open.Reason != t.Why) {
				// The rules decide this one now (an item tiered before, or under other options).
				b.RoundWrite(open)
				setRuleTier(open, t)
				b.NoteTier(open)
				if !slices.Contains(changed, open) {
					changed = append(changed, open)
				}
			}
			// The thread's picture is the conversation's now, not a move's: a new one (or a connector that began to send
			// one) shows on the open item at once. An older thing says nothing of it, as of the rest.
			if av := inboxview.ThingAvatar(t); open.Connector != nil && open.Connector.Avatar != av && (t.At.IsZero() || !t.At.Before(open.UpdatedAt)) {
				b.RoundWrite(open)
				open.Connector.Avatar = av
				if !slices.Contains(changed, open) {
					changed = append(changed, open)
				}
			}
			// An open move can also lose its media; positive projections were copied above.
			if open.Connector != nil && open.HoldsLast(t.Last) && len(t.PreviewMedia) == 0 && len(open.Connector.PreviewMedia) > 0 {
				b.RoundWrite(open)
				open.Connector.PreviewMedia = nil
				if !slices.Contains(changed, open) {
					changed = append(changed, open)
				}
			}
			// The user's reaction (or its absence) is evidence about the item's newest move only.
			if (t.At.IsZero() || !t.At.Before(open.UpdatedAt)) && b.takeOwnerResponse(open, t) && !slices.Contains(changed, open) {
				changed = append(changed, open)
			}
			// Read elsewhere counts only for the item's newest move: an older thing read (a connector restarted after it
			// moved the item to a later step it was not notified of) says nothing of whether that step was seen.
			if t.Read && !open.Read && (t.At.IsZero() || !t.At.Before(open.UpdatedAt)) {
				b.RoundWrite(open)
				open.Read = true
				if open.CanFileOnRead() {
					b.File(open, now, "read")
				}
				if !slices.Contains(changed, open) {
					changed = append(changed, open)
				}
			}
			continue
		}
		// Nothing open: only a move not yet seen, unread, recent, starts an item.
		if t.Read || (!t.At.IsZero() && now.Sub(t.At) > Window) || done != nil && (done.HoldsLast(t.Last) || !t.At.After(done.UpdatedAt)) {
			continue
		}
		itemID := ItemID(id, thread, t.Last)
		if b.Has(itemID) {
			continue // this move started an item already (one handled since): adding it again would replace that item
		}
		it := &record.InboxItem{ID: itemID, Source: id, Account: id, AccountName: name, StartedAt: t.At, Count: inboxview.MoveCount(t)}
		trust := trusted
		it.SourceTrusted = &trust
		FillConnector(it, t)
		it.Connector.Replay = scoped
		if t.OwnerPromise != nil {
			it.Summary = t.Preview
			it.Suggestion = &record.InboxSuggestion{Version: 1, Kind: record.SuggestTodo, Text: t.Preview, At: now.UTC()}
			it.SuggestSeq = 1
		}
		b.dir.SetExternalPath(it, t)
		initOwnerResponse(it, t.OwnerResponse) // judged once triage makes it Needs you
		b.NoteReceived(it, Seen{}, nil)
		if t.Tier != "" {
			b.NoteTier(it)
		}
		if filtered {
			b.File(it, now, record.DoneByManager)
		}
		b.OfferParent(it, Parent(t))
		b.enter(id, it)
		rc.index.Note(it.ID)
		b.RoundNew(it)
		index.Note(it)
		if scoped {
			selected[move{thread, t.Last}] = it
		}
		changed = append(changed, it)
	}
	for _, it := range renamed {
		if !slices.Contains(changed, it) {
			changed = append(changed, it)
		}
	}
	if !scoped {
		changed = b.EndEntitiesOf(changed, nil, now, true, rc)
	}
	return b.CorrelateReleases(changed, now)
}

// A positionless, undated thread status and an exact receipt describe the
// current move. Independent replies need evidence that they came later.
func replyApplies(open *record.InboxItem, t connector.InboxThing) bool {
	at := t.At
	if r := t.OwnerResponse; r != nil && !r.At.IsZero() {
		at = r.At
	}
	if at.IsZero() {
		// Some connectors report ordered inbound and response positions
		// without timestamps. Opaque cursors cannot establish this order.
		return t.Last == "" || t.OwnerResponse != nil &&
			inboxcontext.PositionAfter(t.Last, open.Last) &&
			inboxcontext.PositionAfter(t.OwnerResponse.Position, t.Last)
	}
	if open.UpdatedAt.IsZero() {
		return false
	}
	if !at.Equal(open.UpdatedAt) {
		return at.After(open.UpdatedAt)
	}
	// A coarse clock can put an inbound message and the owner's answer in
	// the same second. Prefer the explicit target over a thread position.
	if r := t.OwnerResponse; r != nil && r.Kind == connectorwire.OwnerResponseReply {
		if r.On != "" {
			return open.HoldsLast(r.On)
		}
		if inboxcontext.PositionAfter(r.Position, open.Last) {
			return true
		}
	}
	return t.Last != "" && (open.HoldsLast(t.Last) || inboxcontext.PositionAfter(t.Last, open.Last))
}

// Compare distinct moves only. When their order is unknown, keep a request
// over a lower tier. An empty tier still needs triage. FillConnector advances
// Last without replacing the existing tier until that decision arrives.
func moveApplies(open *record.InboxItem, t connector.InboxThing) bool {
	if !t.At.IsZero() && !open.UpdatedAt.IsZero() && !t.At.Equal(open.UpdatedAt) {
		return t.At.After(open.UpdatedAt)
	}
	// Numeric message IDs can share a thread with positions. Compare only
	// when the incoming move guarantees one order across the whole thread.
	if t.LastIsPosition {
		if inboxcontext.PositionAfter(t.Last, open.Last) {
			return true
		}
		if inboxcontext.PositionAfter(open.Last, t.Last) {
			return false
		}
	}
	return open.Tier != record.TierAction || t.Tier == "" || t.Tier == connector.TierAction
}

func (b *Pass) applyConnectorTerminalEntityLocked(rc EntityStates, id string, open, done *record.InboxItem, t connector.InboxThing, now time.Time, changed []*record.InboxItem) []*record.InboxItem {
	if !rc.ok {
		return changed
	}
	src := open
	if src == nil {
		src = done
	}
	var ti *record.InboxItem
	var path []assistantwire.ExternalRef
	if src != nil && len(src.ExternalPath) > 0 {
		path = src.ExternalPath
	} else {
		ti = ThingItem(id, t)
		b.dir.SetExternalPath(ti, t)
		path = ti.ExternalPath
	}
	ref, state, ok := inboxview.ExtractTerminalEntityState(path, t.ThreadState, t.Tags)
	if !ok {
		return changed
	}
	markID := entityMark(ref)
	if open == nil && done != nil {
		if done.Connector != nil && strings.EqualFold(done.Connector.ThreadState, string(state)) ||
			done.Connector == nil && done.TaskEventMark(markID).Key == string(state) {
			return changed
		}
	}
	if src != nil {
		if rc.excluded(b, src) || b.Muted(src) != nil {
			return changed
		}
	} else {
		if ti == nil {
			ti = ThingItem(id, t)
		}
		if rc.provider == nil || !rc.provider(id) || ti.IsVisibilityExcluded(rc.visibility) || b.Muted(ti) != nil {
			return changed
		}
	}
	var excludeIDs map[string]bool
	if src != nil {
		excludeIDs = map[string]bool{src.ID: true}
		if len(src.ExternalPath) == 0 {
			b.RoundWrite(src)
			src.ExternalPath = path
			rc.index.Note(src.ID)
			if !slices.Contains(changed, src) {
				changed = append(changed, src)
			}
		}
		if src.Connector == nil && src.TaskEventMark(markID).Key != string(state) {
			b.RoundWrite(src)
			src.MarkTaskEvent(markID, string(state))
			if !slices.Contains(changed, src) {
				changed = append(changed, src)
			}
		} else if src.Connector != nil && !strings.EqualFold(src.Connector.ThreadState, string(state)) {
			b.RoundWrite(src)
			src.Connector.ThreadState = string(state)
			if !slices.Contains(changed, src) {
				changed = append(changed, src)
			}
		}
		if b.captureEnd(src, ref, state, t.Last) && !slices.Contains(changed, src) {
			changed = append(changed, src)
		}
	}
	extra, _ := b.EndEntity(excludeIDs, ref, state, now, true, rc, nil)
	for _, x := range extra {
		if !slices.Contains(changed, x) {
			changed = append(changed, x)
		}
	}
	return changed
}

func ItemID(source, thread, last string) string {
	sum := sha1.Sum([]byte(thread + "\n" + last))
	return source + ":" + hex.EncodeToString(sum[:8])
}

// settleThing ends an open item a thing says is over: the user's own reply in the source is recorded as such (and the
// processing conversation, if one works on it, is told), anything else as filed.
// A "replied" that is the reply Persona just sent for a confirmed suggestion is not the user's: the event stays open,
// waiting for the other side (false: nothing changed).
func (b *Pass) SettleThing(open *record.InboxItem, t connector.InboxThing, now time.Time) bool {
	if t.Done == connector.DoneRead && open.KeepExternalDecision() || t.Done == connector.DoneReplied && open.OwnSend(t.Last) {
		return false
	}
	b.RoundWrite(open)
	if t.ThreadState != "" && open.Connector != nil {
		open.Connector.ThreadState = t.ThreadState
		open.Connector.HeadOID = t.HeadOID
	}
	if t.Done == connector.DoneReplied {
		replyAt := now
		if t.OwnerResponse != nil && !t.OwnerResponse.At.IsZero() && !t.OwnerResponse.At.After(now) {
			replyAt = t.OwnerResponse.At
		}
		b.d.host.OwnerActive(open.ChatKey(), replyAt, now)
		b.NoteSelfReplied(open, now)
		open.Done(now, t.Done)
		if record.ReplaceableReplyDraft(open, record.CurrentSuggestion(open)) {
			b.ClearSupersededDraft(open, "self_replied", true, now)
		} else {
			if open.Suggestion != nil && open.Suggestion.OnDemand && open.Agent != nil && open.Handling != nil {
				open.RememberRejectedDraft(open.Suggestion.Text)
			}
			b.CloseHandling(open, "self_replied", now) // told on the AI twin's next pass (deliverPending)
		}
	} else {
		b.File(open, now, t.Done)
		b.CloseHandling(open, t.Done, now)
	}
	open.OwnerResponse = nil
	if t.Why != "" {
		open.Reason = t.Why
	}
	return true
}

func FillConnector(it *record.InboxItem, t connector.InboxThing) {
	it.Kind, it.Title, it.Sender, it.Preview, it.Context = t.Kind, t.Title, t.Sender, t.Preview, t.Context
	it.UpdatedAt, it.Last, it.LastAlias, it.Rules = t.At, t.Last, "", t.Rules
	it.KeepNewestText(CleanText(t.LastText, LastTextMost), t.Mentioned)
	// A connector may use the existing document block while it is still a
	// generic connector source (lark-cli does this for read-only comments). The
	// generic connector block remains present for source/thread bookkeeping, but
	// clients render the document block first and can open its comment link.
	it.Doc = nil
	if t.Extra != nil && len(t.Extra.Doc) > 0 {
		_ = json.Unmarshal(t.Extra.Doc, &it.Doc)
	}
	it.Connector = inboxview.ConnectorRecord(t, it.Connector)
	if where := whereOf(t.Tags); where != "" {
		it.Where = where
	}
	if t.Tier != "" {
		setRuleTier(it, t)
	}
}

// setRuleTier gives an item the tier its connector's rules decided: triage leaves it alone (it is triaged at this
// move), the reason is the rule.
func setRuleTier(it *record.InboxItem, t connector.InboxThing) {
	it.Tier, it.Reason, it.TriagedAt, it.TriageRev = string(t.Tier), t.Why, it.Last, record.TierRev
	if it.Connector != nil {
		it.Connector.RuleTier = string(t.Tier)
	}
}

// migrateReleaseThreads is an explicit same-source migration, not a heuristic over titles or IDs. The original
// rows remain members (with their source threads and reply targets) and no receipt or notification ledger is reset.
func (b *Pass) migrateReleaseThreads(source string, things []connector.InboxThing) []*record.InboxItem {
	var changed []*record.InboxItem
	for _, t := range things {
		if t.ReleaseEntity.Key() == "" || len(t.ReleaseLegacyThreads) > 256 {
			continue
		}
		b.Each(func(it *record.InboxItem) {
			if it.Source != source || it.Connector == nil {
				return
			}
			if it.Connector.Thread != t.Thread && !slices.Contains(t.ReleaseLegacyThreads, it.Connector.Thread) {
				return
			}
			key := it.Connector.ReleaseEntity.Key()
			if key != "" {
				return
			} // an established entity can never be reassigned
			b.RoundWrite(it)
			it.Connector.ReleaseEntity = inboxview.ValidReleaseEntity(t.ReleaseEntity)
			changed = append(changed, it)
		})
	}
	return changed
}

// correlateReleases folds verified entities through the same membership and progress machinery as manual merges.
// An existing survivor keeps its identity; completed releases gather progress without reopening or notifying again.
func (b *Pass) CorrelateReleases(changed []*record.InboxItem, now time.Time) []*record.InboxItem {
	keys := map[string]bool{}
	for _, it := range changed {
		if it.Connector != nil && it.Connector.ReleaseEntity.Key() != "" {
			keys[it.Connector.ReleaseEntity.Key()] = true
		}
	}
	for key := range keys {
		var items []*record.InboxItem
		b.Each(func(it *record.InboxItem) {
			if it.Connector != nil && it.Connector.ReleaseEntity.Key() == key && it.MergedInto == "" {
				items = append(items, it)
			}
		})
		if len(items) < 2 {
			continue
		}
		// A previously established aggregate or a completed row wins over new observations. Ties are deterministic.
		slices.SortFunc(items, func(a, c *record.InboxItem) int {
			aNew, cNew := b.Creates(a.ID), b.Creates(c.ID)
			return inboxview.CompareReleaseSurvivor(len(a.MergedFrom) > 0, len(c.MergedFrom) > 0, a.DoneAt != nil, c.DoneAt != nil, aNew, cNew, a.StartedAt, c.StartedAt, a.ID, c.ID)
		})
		sv := items[0]
		read := sv.Read
		for _, it := range items {
			b.RoundWrite(it)
		}
		sv, took := b.Merge(items, now, sv)
		if sv.DoneAt != nil {
			sv.Read = read
		}
		// Newly merged moves are already in the combined chain; followMerged must not count them a second time.
		for _, it := range took {
			it.TakeReceived()
			if !slices.Contains(changed, it) {
				changed = append(changed, it)
			}
		}
		if !slices.Contains(changed, sv) {
			changed = append(changed, sv)
		}
	}
	return changed
}

// thingParent is the parent a connector gave a thing, nil when it gave none or one that does not hold up.
func Parent(t connector.InboxThing) *record.InboxParent {
	if t.Parent == nil || ledger.CheckParentRef(t.Parent.Kind, t.Parent.ID) != nil {
		return nil
	}
	return &record.InboxParent{Kind: t.Parent.Kind, ID: t.Parent.ID, By: ledger.ParentByConnector}
}
