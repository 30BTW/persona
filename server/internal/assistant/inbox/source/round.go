package source

import (
	"context"
	"errors"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/ledger"
	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistant/inboxread"
	"github.com/nwverse/persona/server/internal/assistant/inboxview"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/connector"
)

// Begin starts a round: scoped for one that recovers named activities only. captures says whether arrivals go to the
// routing outbox, and states how the ends of things outside settle other items. The caller holds the rounds.
func (d *Desk) Begin(scoped, captures bool, states EntityStates) {
	d.Capture(captures, states)
	d.aside(func(b *Pass) { b.Begin(scoped) })
}

// Gather takes together what a round's sources changed: what the user muted is filed, releases of one thing become one
// item, and merged items follow their members. A replay keeps to what it recovers. The round goes on.
func (d *Desk) Gather(r assistantwire.InboxRound, changed []*record.InboxItem, now time.Time) []*record.InboxItem {
	d.aside(func(b *Pass) {
		round := b.Round()
		round.SetSources(r.Names)
		if r.Replay {
			for _, src := range r.Sources {
				for _, thing := range src.Things {
					b.Each(func(it *record.InboxItem) {
						if it.Open() && it.Source == src.ID && sameTrust(it, src.Trusted) && it.Connector != nil && it.ActivityThread() == inboxcontext.ActivityThread(thing.Kind, thing.Thread, thing.URL, thing.Tags) && it.HoldsLast(thing.Last) {
							round.Select(it.ID)
						}
					})
				}
			}
		} else {
			b.Forget()
		}
		changed = append(changed, b.Retake(changed, now)...)
		if !r.Replay {
			// Normal merge maintenance may change rows outside an explicit recovery's selection.
			changed = b.Follow(b.CorrelateReleases(changed, now), now)
		}
		// Settle alias-only writes before the step ends so that a rollback preserves owner actions during routing. Rows
		// also in changed can still be updated after routing and settle with the rest of the round.
		b.SettleSilent(changed)
	})
	return changed
}

// Move identifies one activity even if ordinary polling advances its row.
type Move struct{ id, last string }

func NewMove(id, last string) Move { return Move{id: id, last: last} }

func (m Move) ID() string   { return m.id }
func (m Move) Last() string { return m.last }

// Collected is what a round comes to: what it saves, the new items that wait for the model, newest first, and what a
// replay recovered.
type Collected struct {
	changed, silent []*record.InboxItem
	writes          []*ledger.Write
	waiting         []*record.InboxItem
	recovered       []Move
	round           *ledger.Round
}

func (c Collected) Changed() []*record.InboxItem { return c.changed }
func (c Collected) Silent() []*record.InboxItem  { return c.silent }
func (c Collected) Writes() []*ledger.Write      { return c.writes }
func (c Collected) Waiting() []*record.InboxItem { return c.waiting }
func (c Collected) Recovered() []Move            { return c.recovered }
func (c Collected) Round() *ledger.Round         { return c.round }

// Finish lets in the round's new items that need no model and ends the round. The caller saves what it comes to.
func (d *Desk) Finish(changed []*record.InboxItem, states EntityStates, now time.Time) (c Collected) {
	d.aside(func(b *Pass) {
		c.round = b.Round()
		c.changed, c.waiting = b.LetIn(changed, now)
		if !b.Scoped() && len(c.round.Staged()) > 0 {
			var admitted []*record.InboxItem
			for _, it := range c.changed {
				if c.round.Started(it.ID) {
					admitted = append(admitted, it)
				}
			}
			for _, it := range b.EndEntitiesOf(admitted, nil, now, true, states) {
				if !Contains(c.changed, it) {
					c.changed = append(c.changed, it)
				}
			}
		}
		for _, it := range c.changed {
			if it.Open() && it.Tier != "" && it.Tiered() && !it.Handled() {
				b.RoundWrite(it)
				b.ApplyPolicy(it)
			}
		}
		c.silent, c.writes = b.Saves(c.changed)
		for id := range c.round.Selection() {
			if it := b.Item(id); it != nil && it.Open() { // the mute pass may have filed a selected item
				c.recovered = append(c.recovered, Move{id, it.Last})
			}
		}
		b.End()
	})
	d.EndRound()
	return c
}

// LetIn files a round's new items: muted ones (done at once) and ones with nothing to triage (a connector's rule decided,
// or no text to read) enter the list now; the others, newest first, wait for the model and leave changed.
func (b *Pass) LetIn(changed []*record.InboxItem, now time.Time) (kept, waiting []*record.InboxItem) {
	round := b.Round()
	for _, it := range changed {
		if !round.Started(it.ID) {
			kept = append(kept, it)
		}
	}
	// Keep collection order when a provider and its mirror share a receipt.
	for _, it := range round.Staged() {
		if m := b.Muted(it); m != nil {
			b.RoundWrite(it)
			b.FileMuted(it, now, m)
		} else if round.WaitsFrom(it.ID) != "" && it.TriagedAt != it.Last && it.Context != "" {
			waiting = append(waiting, it)
			continue
		}
		b.Publish(it)
		kept = append(kept, it)
	}
	sort.Slice(waiting, func(i, j int) bool { return waiting[i].UpdatedAt.After(waiting[j].UpdatedAt) })
	return kept, waiting
}

// SaveSynthetic runs scoped admission outside the item lock before settling the
// round. The caller holds the round until the publication receipt is durable.
func (d *Desk) SaveSynthetic(ctx context.Context, from string, thing connector.InboxThing, captures bool,
	admit func(context.Context, []*record.InboxItem)) ([]*record.InboxItem, error) {
	changed := d.Synthetic(from, thing, captures)
	admit(ctx, changed)
	changed, writes := d.FinishSynthetic(changed, thing.At)
	if failed := d.book.SaveUndo(ctx, changed, d.book.UndoWrites(writes, "synthetic Inbox item")); len(failed) != 0 {
		return nil, errors.New("synthetic Inbox item could not be saved")
	}
	return d.book.SavedItems(changed, nil), nil
}

// Synthetic starts a round of one thing Persona itself found. This already-tiered activity skips model admission,
// including on an extension; mutes and rollback stay, scoped to it.
func (d *Desk) Synthetic(from string, thing connector.InboxThing, captures bool) (changed []*record.InboxItem) {
	d.Begin(true, captures, EntityStates{})
	d.aside(func(b *Pass) {
		changed = b.ApplyConnector(from, d.Said(from), []connector.InboxThing{thing}, thing.At, false)
		for _, it := range changed {
			b.Round().Select(it.ID)
		}
		changed = append(changed, b.Retake(nil, thing.At)...)
	})
	return changed
}

// FinishSynthetic ends such a round: its item enters as it was found, whatever the user's policies say of its source.
func (d *Desk) FinishSynthetic(changed []*record.InboxItem, now time.Time) (kept []*record.InboxItem, writes []*ledger.Write) {
	d.aside(func(b *Pass) {
		kept, _ = b.LetIn(changed, now)
		writes = b.Saved(kept)
		b.End()
	})
	d.EndRound()
	return kept, writes
}

// FollowsDue reports whether one of the items waits for the end of something outside that is to be looked at now.
func (d *Desk) FollowsDue(items []*record.InboxItem, now time.Time) (due bool) {
	d.aside(func(*Pass) {
		due = slices.ContainsFunc(items, func(it *record.InboxItem) bool {
			return it.Open() && it.Follow != nil && it.Follow.TargetKind == assistantwire.FollowTargetExternalEntity &&
				(it.Follow.Due || it.Follow.CheckAt != nil && !it.Follow.CheckAt.After(now))
		})
	})
	return due
}

// Recorded reports whether an item has id, one the running round started too.
func (d *Desk) Recorded(id string) (there bool) {
	d.aside(func(b *Pass) { there = b.Has(id) })
	return there
}

// Replayed are copies of the items whose newest message is one of those wanted of the chat base names.
func (d *Desk) Replayed(base string, wanted map[string]struct{}) []record.InboxItem {
	return d.copies(func(it *record.InboxItem) bool {
		if !it.FromTrustedSource() || it.Connector == nil {
			return false
		}
		_, ok := wanted[inboxview.LarkReplayMessage(base, it.Connector.Thread, it.Last)]
		return ok
	})
}

// BotMentions are copies of the open items that hand a mention of the user's bot over, those among only (all when empty).
func (d *Desk) BotMentions(only []string) []record.InboxItem {
	return d.copies(func(it *record.InboxItem) bool {
		if !((len(only) == 0 || slices.Contains(only, it.ID)) && it.FromTrustedSource() && it.Kind == "bot_handoff" && it.Open() && it.Context != "") {
			return false
		}
		// A user merge with another source appends that source's text to Context; automatic handoff must not forward
		// it. ReplyPolicySourceSet also keeps the foreign source after Undo, when the merged text is still retained.
		// Such mixed items stay in the inbox and remain available to an explicit manual handoff.
		for _, source := range record.ReplyPolicySourceSet(it) {
			if source != it.Source {
				return false
			}
		}
		return true
	})
}

// AtMessage are the ids of a source's items of thread whose newest message is last.
func (d *Desk) AtMessage(source, thread, last string) (ids []string) {
	d.aside(func(b *Pass) {
		b.Kept(func(it *record.InboxItem) {
			if it.Source == source && it.Connector != nil && it.Connector.Thread == thread && it.Last == last {
				ids = append(ids, it.ID)
			}
		})
	})
	return ids
}

// copies are copies of the items the Inbox has that pick accepts, by id. pick only reads.
func (d *Desk) copies(pick func(*record.InboxItem) bool) (out []record.InboxItem) {
	d.aside(func(b *Pass) {
		b.Kept(func(it *record.InboxItem) {
			if pick(it) {
				out = append(out, inboxread.Clone(*it))
			}
		})
	})
	slices.SortFunc(out, func(a, b record.InboxItem) int { return strings.Compare(a.ID, b.ID) })
	return out
}
