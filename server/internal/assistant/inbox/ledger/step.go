package ledger

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// Step is one step of a collection: which item a thing belongs to and what it changes there are decided and done under
// one hold of the items. It ends with the function it is given to, which must not keep it, ask a model, the hub or the
// store, or open another. Only package inbox/source opens one (archguard TestInboxStepsAreTheSources).
type Step struct{ b *Book }

// Step runs one step.
func (b *Book) Step(run func(*Step)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	run(&Step{b: b})
}

// SettleRound settles the running round's writes at the end of one of its own steps, so that a rollback keeps what the
// owner does later. A step beside the collection must not: the round may still be changing its items.
func (s *Step) SettleRound() { s.b.SettleRound() }

// Each calls f for every item, and every item the running round started; Has says whether one of those has id, and
// Threads files them all by key. Item and Kept leave out what the round only started.
func (s *Step) Each(f func(*record.InboxItem)) { s.b.Each(f) }
func (s *Step) Has(id string) bool             { return s.b.Has(id) }
func (s *Step) Threads(key func(*record.InboxItem) (string, bool), in func(it *record.InboxItem, thread string) bool) *Threads {
	return s.b.Threads(key, in)
}

// Item is the item the Inbox has under id, nil for none.
func (s *Step) Item(id string) *record.InboxItem { return s.b.items[id] }

// Kept calls f for every item the Inbox has.
func (s *Step) Kept(f func(*record.InboxItem)) {
	for _, it := range s.b.items {
		f(it)
	}
}

// Rows are the items the Inbox has, by id: for an index over them, never to change the collection.
func (s *Step) Rows() map[string]*record.InboxItem { return s.b.items }

// Running reports whether a collection runs, and Scoped whether it recovers named activities only.
func (s *Step) Running() bool          { return s.b.batch != nil }
func (s *Step) Scoped() bool           { return s.b.batch.Scoped() }
func (s *Step) Creates(id string) bool { return s.b.batch.Creates(id) }

// Silently has an item saved without announcing it, unless the round changes more of it.
func (s *Step) Silently(it *record.InboxItem) { s.b.batch.Silently(it) }

// RoundWrite is called before the step changes an item, RoundNew for an item it creates.
func (s *Step) RoundWrite(it *record.InboxItem) { s.b.RoundWrite(it) }
func (s *Step) RoundNew(it *record.InboxItem)   { s.b.RoundNew(it) }

// Round is the running collection, nil when none runs; Begin starts one and End ends it.
func (s *Step) Round() *Round     { return s.b.batch }
func (s *Step) Begin(scoped bool) { s.b.BeginRound(scoped) }
func (s *Step) End()              { s.b.EndRound() }

// Forget drops the items done long ago from memory; their rows stay as history until they are purged.
func (s *Step) Forget() {
	for id, it := range s.b.items {
		if it.DoneAt != nil && time.Since(*it.DoneAt) > ForgetAfter {
			s.b.Drop(id)
		}
	}
}

// Retake takes up the round's writes of the items its last step changes again, those to save silently among them, and
// files what the user muted; it returns the items that filed. A row that fails is undone to what it holds, and the
// sources bring it again (#91).
func (s *Step) Retake(changed []*record.InboxItem, now time.Time) []*record.InboxItem {
	for _, it := range changed {
		s.b.RoundWrite(it)
	}
	s.b.RoundSilent()
	return s.b.roundMuted(s.b.applyMutesLocked(now, s.b.batch.Selection()))
}

// Follow has the survivors of merged items follow what their members got, and frees members whose survivor is gone.
func (s *Step) Follow(changed []*record.InboxItem, now time.Time) []*record.InboxItem {
	return s.b.followMerged(append(changed, s.b.releaseMembers()...), now)
}

// FollowMerged is Follow for a step beside the round, which frees no members.
func (s *Step) FollowMerged(changed []*record.InboxItem, now time.Time) []*record.InboxItem {
	return s.b.followMerged(changed, now)
}

// AdmitFreshWakes lets the held wakes of the items in fresh go at once, while none overtakes an older one or a due look.
func (s *Step) AdmitFreshWakes(cfg assistantwire.InboxAgentConfig, now time.Time, fresh map[*record.InboxItem]bool) {
	s.b.admitFreshWakesLocked(cfg, now, fresh)
}

// SettleSilent settles the silent writes of items not in changed: a rollback preserves the owner's actions meanwhile.
func (s *Step) SettleSilent(changed []*record.InboxItem) { s.b.SettleSilent(changed) }

// Saves settles the round and is what it has to save: the silent items, and the writes of both.
func (s *Step) Saves(changed []*record.InboxItem) (silent []*record.InboxItem, ws []*Write) {
	return s.b.roundWrites(changed)
}

// Saved settles the round and is its writes of the items changed.
func (s *Step) Saved(changed []*record.InboxItem) []*Write {
	s.b.SettleRound()
	return s.b.RoundSaved(changed)
}

// Touched marks a change of the item that is stored already.
func (s *Step) Touched(id string) { s.b.Touched(id) }

// Publish lets an item in, and FileMuted files it for the user's mute.
func (s *Step) Publish(it *record.InboxItem) { s.b.Publish(it.ID, it) }
func (s *Step) FileMuted(it *record.InboxItem, now time.Time, mute *InboxMute) {
	s.b.fileMutedLocked(it, now, mute.Name)
}

// ApplyPolicy gives the item the tier the user's policy says, and Policy is that policy, nil for none.
func (s *Step) ApplyPolicy(it *record.InboxItem) bool    { return s.b.applyPolicyTierLocked(it) }
func (s *Step) Policy(it *record.InboxItem) *InboxPolicy { return s.b.policyOfLocked(it) }

// PolicyTwin is what the user's policy says about conversations for the item, and LiftMerged keeps a merged row at its
// rows' highest tier.
func (s *Step) PolicyTwin(it *record.InboxItem) string { return s.b.policyTwinLocked(it) }
func (s *Step) LiftMerged(it *record.InboxItem)        { s.b.LiftMerged(it) }

// Filing reports whether the item is being filed.
func (s *Step) Filing(it *record.InboxItem) bool { return s.b.filing[it.ID] != nil }

// Holds says whether the item is still the one the write left.
func (s *Step) Holds(w *Write) bool { return s.b.Holds(w) }

// Settle settles a write of a step outside a collection, which the caller saves.
func (s *Step) Settle(w *Write) { s.b.Settle(w) }

// Add enters a new item. While a collection runs, one that waits for the model (from names its source; "" when it does
// not wait) or whose route is still looked up is kept aside; an urgent signal must be visible even then.
func (s *Step) Add(it *record.InboxItem, from string) {
	if r := s.b.batch; r != nil && !it.Urgent {
		if r.Scoped() {
			from = ""
		}
		if from != "" || it.CheckingRoute() {
			r.Stage(it, from)
			return
		}
	}
	s.b.Publish(it.ID, it)
}

func (s *Step) UserLang() i18n.Lang { return s.b.UserLang() }

// ChainAdd adds to the item's history, and Relist has the list read it again.
func (s *Step) ChainAdd(it *record.InboxItem, e record.InboxChainEntry) { s.b.ChainAdd(it, e) }
func (s *Step) Relist(id string)                                        { s.b.Relist(id) }
func (s *Step) NoteTier(it *record.InboxItem)                           { s.b.noteTierLocked(it) }

// File files the item as done, and CloseHandling ends the work on it; that reports whether its conversation is to be told.
func (s *Step) File(it *record.InboxItem, at time.Time, by string) { s.b.File(it, at, by) }
func (s *Step) CloseHandling(it *record.InboxItem, why string, now time.Time) bool {
	return s.b.CloseHandling(it, why, now)
}

// Merge folds items into sv, and MergeMember files one under another item.
func (s *Step) Merge(items []*record.InboxItem, now time.Time, sv *record.InboxItem) (*record.InboxItem, []*record.InboxItem) {
	return s.b.mergeReleaseMembers(items, now, sv)
}
func (s *Step) MergeMember(it *record.InboxItem, into string) { s.b.MergeMember(it, into) }

// OfferParent puts the item under the parent its source names, unless the user placed it.
func (s *Step) OfferParent(it *record.InboxItem, p *record.InboxParent) { s.b.OfferParent(it, p) }

// ReplaceContext gives the item a new text and keeps its merged members'.
func (s *Step) ReplaceContext(it *record.InboxItem, text string) {
	s.b.ReplaceContextKeepingMergedMembers(it, text)
}

// Muted is the mute that covers the item, nil for none, and Excluded says whether the item may not be read.
func (s *Step) Muted(it *record.InboxItem) *InboxMute { return s.b.mutedByLocked(it) }
func (s *Step) Excluded(it *record.InboxItem, cfg *assistantwire.InboxVisibilityConfig) bool {
	return s.b.visibilityWithMembersExcludedLocked(it, cfg)
}
