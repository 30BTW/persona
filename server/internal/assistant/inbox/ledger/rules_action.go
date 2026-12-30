package ledger

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/inbox/record"
	"github.com/nwverse/persona/server/internal/assistant/inboxautoagent"
	"github.com/nwverse/persona/server/internal/assistant/inboxcontext"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// The user's rules decide what stays out (a mute) and how an item is handled (a policy). The matching and the tier
// application run under the items' lock; the add/remove operations persist the rule first and then re-judge the items.

// Tag order for policy specificity: sender beats chat beats repository. The values are the connector tags' wire values.
var policyTagRank = []string{"sender", "chat", "repo"}

// Twin values a policy gives the AI twin.
const (
	TwinFirst = "first"
	TwinNever = "never"
)

// DoneByMuted marks a filing a mute caused.
const DoneByMuted = "muted"

// mutedByLocked returns the mute that covers it, nil when none does. Extension-created mutes never cover an item the
// extension rule snapshot hides. The caller holds mu.
func (b *Book) mutedByLocked(it *record.InboxItem) *InboxMute {
	return inboxcontext.MatchMute(b.mutes, record.MutesOf(it), it.Source, it.MuteSkipsSender(),
		func(o record.MuteOption) (string, string) { return o.Tag, o.Value },
		func(m *InboxMute) (string, string, string, string) {
			return m.Source, m.Tag, m.Value, m.CreatedByExtension
		},
		func() bool { return b.extRuleAllowsLocked(it) })
}

// policyOfLocked returns the most specific policy covering it, nil when none does. The caller holds mu.
func (b *Book) policyOfLocked(it *record.InboxItem) *InboxPolicy {
	return inboxautoagent.SelectPolicy(b.policies, record.MutesOf(it), policyTagRank, it.Source,
		func(p *InboxPolicy) (string, string, string) {
			if p.CreatedByExtension != "" && !b.extRuleAllowsLocked(it) {
				return "", "", ""
			}
			return p.Source, p.Tag, p.Value
		},
		func(o record.MuteOption) (string, string) { return o.Tag, o.Value })
}

// policyTwinLocked is the twin treatment its policy gives it: a connector owner promise keeps it theirs. The caller
// holds mu.
func (b *Book) policyTwinLocked(it *record.InboxItem) string {
	if it.OwnerPromiseKeepsTwin() {
		return TwinNever
	}
	if p := b.policyOfLocked(it); p != nil {
		return p.Twin
	}
	return ""
}

// policyAutoAgentLocked is the auto-start treatment its policy gives it. The caller holds mu.
func (b *Book) policyAutoAgentLocked(it *record.InboxItem) string {
	if p := b.policyOfLocked(it); p != nil && b.policyTwinLocked(it) != TwinNever {
		return p.AutoAgent
	}
	return ""
}

// tierPolicyLocked is p when it sets a tier and may apply to the item. The caller holds mu.
func tierPolicyLocked(it *record.InboxItem, p *InboxPolicy) *InboxPolicy {
	if p == nil || p.Tier == "" || !it.PolicyTierApplies() {
		return nil
	}
	return p
}

// policyReasonText is the reason a policy name set its tier, in the book's language.
func (b *Book) policyReasonText(name string) string {
	return i18n.T(b.UserLang(), "assistant-inbox.by_policy", i18n.Args{"name": name})
}

// MutedReasonText is the reason a mute name closed an item, in the book's language.
func (b *Book) MutedReasonText(name string) string {
	return i18n.T(b.UserLang(), "assistant-inbox.muted", i18n.Args{"name": name})
}

// applyPolicyTierLocked gives a just sorted item the tier its policy sets. It says whether it changed the item. The
// caller holds mu.
func (b *Book) applyPolicyTierLocked(it *record.InboxItem) bool {
	p := tierPolicyLocked(it, b.policyOfLocked(it))
	if p == nil || it.Tier == p.Tier || it.ExternallyRouted() && (it.Urgent || it.OwnerOK()) {
		return false
	}
	it.Tier, it.Reason = p.Tier, b.policyReasonText(p.Name)
	if it.Tier != "action" {
		it.Urgent, it.ResponseTier = false, ""
	}
	return true
}

// noteTierLocked records the tier chain entry when the text changed. The caller holds mu.
func (b *Book) noteTierLocked(it *record.InboxItem) {
	if e, needs := it.TierChainNote(b.UserLang()); needs {
		b.ChainAdd(it, e)
	}
}

// applyPoliciesLocked gives the open sorted items the policies cover their tier. The writes are settled so a failed
// row gets its old tier back. The caller holds mu.
func (b *Book) applyPoliciesLocked(only map[string]bool) []*Write {
	var changed []*Write
	for _, it := range b.items {
		if only != nil && !only[it.ID] || !it.Open() || it.Tier == "" || it.Handled() {
			continue
		}
		if p := tierPolicyLocked(it, b.policyOfLocked(it)); p == nil || it.Tier == p.Tier {
			continue
		}
		w := BeginWrite(it)
		b.applyPolicyTierLocked(it)
		b.noteTierLocked(it)
		b.Settle(w)
		changed = append(changed, w)
	}
	return changed
}

// fileMutedLocked keeps done_by=read for compatibility and records the mute as the cause. The caller holds mu.
func (b *Book) fileMutedLocked(it *record.InboxItem, at time.Time, name string) {
	it.Done(at, "read")
	b.ChainAdd(it, record.InboxChainEntry{Kind: record.ChainDone, At: at.UTC(),
		Text: i18n.T(b.UserLang(), "assistant-inbox_chain.done_muted"), By: DoneByMuted})
	it.Reason = b.MutedReasonText(name)
}

// applyMutesLocked files the open items the mutes cover as done, saying which mute. The writes are settled so a failed
// filing reopens the item. The caller holds mu.
func (b *Book) applyMutesLocked(now time.Time, only map[string]bool) []*Write {
	if len(b.mutes) == 0 {
		return nil
	}
	var changed []*Write
	for _, it := range b.items {
		if only != nil && !only[it.ID] {
			continue
		}
		if !it.Open() {
			continue
		}
		if m := b.mutedByLocked(it); m != nil {
			w := BeginWrite(it)
			b.fileMutedLocked(it, now, m.Name)
			b.Settle(w)
			changed = append(changed, w)
		}
	}
	return changed
}

// MuteOptionFor returns the source and the mute option tag names an item offers, for one tag. The caller holds mu.
func (b *Book) muteOptionForLocked(itemID, tag string) (source string, opt record.MuteOption, foundItem, hasOption bool) {
	it, ok := b.items[itemID]
	if !ok {
		return "", record.MuteOption{}, false, false
	}
	opt, has := inboxcontext.FindMuteOption(record.MutesOf(it), tag, func(o record.MuteOption) string { return o.Tag })
	return it.Source, opt, true, has
}

// MuteOptionFor is muteOptionForLocked with the items' lock taken.
func (b *Book) MuteOptionFor(itemID, tag string) (string, record.MuteOption, bool, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.muteOptionForLocked(itemID, tag)
}

// SyncRuleVisibility resolves the extension-rule visibility snapshot from the flows and stores it. It runs after a
// rule change and at load.
func (b *Book) SyncRuleVisibility(ctx context.Context) { b.syncRuleVisibility(ctx) }

func (b *Book) syncRuleVisibility(ctx context.Context) bool {
	b.mu.Lock()
	hasExt := false
	for _, m := range b.mutes {
		if m.CreatedByExtension != "" {
			hasExt = true
			break
		}
	}
	if !hasExt {
		for _, p := range b.policies {
			if p.CreatedByExtension != "" {
				hasExt = true
				break
			}
		}
	}
	b.mu.Unlock()
	snap, ok := b.flows.RuleVisibility(ctx, hasExt)
	if !ok {
		return false
	}
	b.mu.Lock()
	b.extRuleVis = snap
	b.mu.Unlock()
	return true
}

// AddMute adds a mute (the same target twice is one) and files what it covers. It persists the rule before judging the
// items; a failed item write leaves the rule kept and returns ErrNotPersisted so a retry is idempotent.
func (b *Book) AddMute(ctx context.Context, m InboxMute) (InboxMute, int, error) {
	b.mutesMu.Lock()
	defer b.mutesMu.Unlock()
	b.mu.Lock()
	next, resolved, persist := inboxcontext.UpsertMute(b.mutes, m,
		InboxMute.SameTarget,
		func(x InboxMute) string { return x.CreatedByExtension },
		func(x *InboxMute) { x.CreatedByExtension = "" },
		func(x *InboxMute) {
			if x.ID == "" {
				x.ID = fmt.Sprintf("m%d", b.core.Now().UnixNano())
			}
			if x.CreatedAt.IsZero() {
				x.CreatedAt = b.core.Now().UTC()
			}
		})
	b.mu.Unlock()
	if persist {
		if err := b.keepMutes(ctx, next); err != nil {
			return resolved, 0, err
		}
	}
	b.SyncRuleVisibility(ctx)
	b.mu.Lock()
	changed := b.applyMutesLocked(b.core.Now(), b.visibleIDSet(ctx)) // filed now, not when the rule was asked for
	b.mu.Unlock()
	failed := b.SaveWrites(ctx, changed, "its filing by a mute")
	if len(failed) > 0 {
		return resolved, 0, ErrNotPersisted
	}
	return resolved, len(changed), nil
}

// RemoveVisibleMute deletes the mute id when it is visible to the caller; an owner request (ext false) removes it
// regardless of the extension boundary. What it covered stays done.
func (b *Book) RemoveVisibleMute(ctx context.Context, id string, cfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool, ext bool) error {
	return b.removeMutes(ctx, func(m InboxMute) bool {
		return m.ID == id && (!ext || b.ruleVisibleLocked(m.Source, m.Tag, m.Value, cfg, allowed))
	})
}

// RemoveRepoMutes deletes the repository mutes of source/tag whose value is not in keep. The whole keep set is
// required: the selection is a single deletion, not a per-value removal.
func (b *Book) RemoveRepoMutes(ctx context.Context, source, tag string, keep map[string]bool) error {
	return b.removeMutes(ctx, func(m InboxMute) bool {
		return m.Source == source && m.Tag == tag && !keep[m.Value]
	})
}

// removeMutes deletes the mutes drop selects; what they covered stays done. The smaller set is persisted first, so a
// failure leaves the mutes in memory and a retry removes them cleanly.
func (b *Book) removeMutes(ctx context.Context, drop func(InboxMute) bool) error {
	b.mutesMu.Lock()
	defer b.mutesMu.Unlock()
	b.mu.Lock()
	next := deleteRules(b.mutes, drop)
	removed := len(next) != len(b.mutes)
	b.mu.Unlock()
	if !removed {
		return nil
	}
	return b.keepMutes(ctx, next)
}

// ListedMutes returns the mutes as copies; source names are filled by the caller through SourceName.
func (b *Book) ListedMutes() []InboxMute {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.mutes)
}

// SetPolicy adds or changes a policy and applies its tier to the open items. It persists before memory changes. kept says
// the policy itself is stored: what follows from it must happen even when an item's row failed (ErrNotPersisted).
func (b *Book) SetPolicy(ctx context.Context, p InboxPolicy) (saved InboxPolicy, applied int, kept bool, err error) {
	b.policiesMu.Lock()
	defer b.policiesMu.Unlock()
	now := b.core.Now().UTC()
	b.mu.Lock()
	next, resolved, found := inboxcontext.UpsertPolicy(b.policies, p,
		func(x InboxPolicy) bool { return x.ID != "" },
		func(x, in InboxPolicy) bool {
			return in.ID != "" && x.ID == in.ID || in.ID == "" && x.SameTarget(in)
		},
		func(x, in InboxPolicy) (InboxPolicy, bool) {
			x.Tier, x.Twin, x.AutoAgent, x.CreatedByExtension, x.UpdatedAt = in.Tier, in.Twin, in.AutoAgent, in.CreatedByExtension, now
			return x, x.Tier == "" && x.Twin == "" && x.AutoAgent == ""
		},
		func(x *InboxPolicy) {
			x.ID, x.CreatedAt, x.UpdatedAt = fmt.Sprintf("p%d", b.core.Now().UnixNano()), now, now
		})
	b.mu.Unlock()
	if !found {
		return resolved, 0, false, ErrNoPolicy
	}
	if err := b.keepPolicies(ctx, next); err != nil {
		return resolved, 0, false, err
	}
	b.SyncRuleVisibility(ctx)
	b.mu.Lock()
	changed := b.applyPoliciesLocked(b.visibleIDSet(ctx))
	b.mu.Unlock()
	failed := b.SaveWrites(ctx, changed, "its tier by a policy")
	if len(failed) > 0 {
		return resolved, 0, true, ErrNotPersisted
	}
	return resolved, len(changed), true, nil
}

// RemoveVisiblePolicy deletes the policy id when it is visible to the caller. It reports whether one was removed; a
// persistence failure after a match returns true with the error and keeps the old policy in memory.
func (b *Book) RemoveVisiblePolicy(ctx context.Context, id string, cfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool, ext bool) (bool, error) {
	return b.removePolicy(ctx, func(p InboxPolicy) bool {
		return p.ID == id && (!ext || b.ruleVisibleLocked(p.Source, p.Tag, p.Value, cfg, allowed))
	})
}

// removePolicy deletes the policies drop selects. It reports whether any was removed.
func (b *Book) removePolicy(ctx context.Context, drop func(InboxPolicy) bool) (bool, error) {
	b.policiesMu.Lock()
	defer b.policiesMu.Unlock()
	b.mu.Lock()
	next := deleteRules(b.policies, drop)
	removed := len(next) != len(b.policies)
	b.mu.Unlock()
	if !removed {
		return false, nil
	}
	if err := b.keepPolicies(ctx, next); err != nil {
		return true, err
	}
	return true, nil
}

// PolicyPatchAllowed reports whether a policy id exists and, for an extension request, its rule is visible under the
// boundary snapshot. An owner request only needs the id to exist.
func (b *Book) PolicyPatchAllowed(id string, ext bool, cfg *assistantwire.InboxVisibilityConfig, allowed map[string]bool) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, p := range b.policies {
		if p.ID != id {
			continue
		}
		return !ext || b.ruleVisibleLocked(p.Source, p.Tag, p.Value, cfg, allowed)
	}
	return false
}

// ListedPolicies returns the policies as copies.
func (b *Book) ListedPolicies() []InboxPolicy {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.policies)
}

func deleteRules[R any](rules []R, drop func(R) bool) []R {
	out := make([]R, 0, len(rules))
	for _, r := range rules {
		if !drop(r) {
			out = append(out, r)
		}
	}
	return out
}

// RecordActivity saves an already managed activity without ever publishing
// it as pending. A matching open thread may have arrived independently.
// The original mute decision survives a retry after the row was saved.
// A row of another trust state is left alone: this content did not come from its source.
func (b *Book) RecordActivity(ctx context.Context, it *record.InboxItem, managed bool) (bool, error) {
	if err := b.Ready(ctx); err != nil {
		return false, err
	}
	defer b.OneRound()()
	visible := b.syncRuleVisibility(ctx)
	b.mu.Lock()
	if prior := b.items[it.ID]; prior != nil {
		muted := prior.NowKey() == "done_muted"
		b.mu.Unlock()
		return muted, nil
	}
	w := NewWrite(it)
	if it.Connector != nil {
		for _, prior := range b.items {
			if prior.Source == it.Source && prior.FromTrustedSource() == it.FromTrustedSource() && prior.Kind == it.Kind && prior.Connector != nil && prior.ActivityThread() == it.ActivityThread() {
				if prior.Last == it.Last {
					muted := prior.NowKey() == "done_muted"
					b.mu.Unlock()
					return muted, nil
				}
				if !prior.Open() {
					continue
				}
				w = BeginWrite(prior)
				prior.LastAlias, prior.Last, prior.UpdatedAt = prior.Last, it.Last, it.UpdatedAt
				prior.Connector, prior.Context, prior.Preview = it.Connector, it.Context, it.Preview
				it = prior
				break
			}
		}
	}
	m := b.mutedByLocked(it)
	muted := m != nil && (m.CreatedByExtension == "" || visible)
	b.noteTierLocked(it)
	if muted {
		b.fileMutedLocked(it, it.UpdatedAt, m.Name)
	} else if managed {
		b.File(it, it.UpdatedAt, record.DoneByManager)
	}
	b.Publish(it.ID, it)
	b.Settle(w)
	b.mu.Unlock()
	if len(b.SaveWrites(ctx, []*Write{w}, "record activity")) != 0 {
		return false, ErrNotPersisted
	}
	return muted, nil
}
