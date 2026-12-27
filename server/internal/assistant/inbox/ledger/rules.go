package ledger

import (
	"context"
	"slices"
	"time"
)

// The user's rules: what never stays in the inbox (a mute) and how the items of a chat, a sender or a repository are
// handled (a policy). The book keeps them because a round applies them; adding and removing them is the flows'.

// Where the rules are kept.
const (
	MutesKey    = "inbox_mutes"
	PoliciesKey = "inbox_policies"
)

// InboxMute is a mute the user set: nothing of Source tagged Tag = Value stays in the inbox.
type InboxMute struct {
	ID                 string    `json:"id"`
	Source             string    `json:"source"`
	SourceName         string    `json:"source_name,omitempty"` // listed only
	Tag                string    `json:"tag"`
	Value              string    `json:"value"`
	Name               string    `json:"name"`
	CreatedByExtension string    `json:"created_by_extension,omitempty"`
	CreatedAt          time.Time `json:"created_at"`
}

// InboxPolicy is a policy the user set: items of Source tagged Tag = Value get Tier (when set), Twin (when set), and AutoAgent (when set).
type InboxPolicy struct {
	ID                 string    `json:"id"`
	Source             string    `json:"source"`
	SourceName         string    `json:"source_name,omitempty"` // listed only
	Tag                string    `json:"tag"`
	Value              string    `json:"value"`
	Name               string    `json:"name"`
	Tier               string    `json:"tier,omitempty"`       // action | fyi | noise; "" sets none
	Twin               string    `json:"twin,omitempty"`       // first | never; "" leaves the twin as configured
	AutoAgent          string    `json:"auto_agent,omitempty"` // auto | manual; "" follows global auto-start setting
	CreatedByExtension string    `json:"created_by_extension,omitempty"`
	CreatedAt          time.Time `json:"created_at"`
	UpdatedAt          time.Time `json:"updated_at"`
}

// SameTarget says whether both are about the same items: setting one twice keeps one.
func (m InboxMute) SameTarget(o InboxMute) bool {
	return m.Source == o.Source && m.Tag == o.Tag && m.Value == o.Value
}

func (p InboxPolicy) SameTarget(o InboxPolicy) bool {
	return p.Source == o.Source && p.Tag == o.Tag && p.Value == o.Value
}

// loadMutes reads the mutes kept, joining any added before; false when the database could not be read.
func (b *Book) loadMutes(ctx context.Context) bool {
	st := b.core.Store()
	if st == nil {
		return true
	}
	b.mutesMu.Lock()
	defer b.mutesMu.Unlock()
	var kept []InboxMute
	if _, err := st.Setting(ctx, MutesKey, &kept); err != nil {
		b.core.Logf("inbox: mutes: %v", err)
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.mutes = joinRules(kept, b.mutes, InboxMute.SameTarget)
	return true
}

// loadPolicies reads the policies kept, joining any added before; false when the database could not be read.
func (b *Book) loadPolicies(ctx context.Context) bool {
	st := b.core.Store()
	if st == nil {
		return true
	}
	b.policiesMu.Lock()
	defer b.policiesMu.Unlock()
	var kept []InboxPolicy
	if _, err := st.Setting(ctx, PoliciesKey, &kept); err != nil {
		b.core.Logf("inbox: policies: %v", err)
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.policies = joinRules(kept, b.policies, InboxPolicy.SameTarget)
	return true
}

func joinRules[R any](kept, added []R, same func(R, R) bool) []R {
	for _, r := range added {
		if !slices.ContainsFunc(kept, func(k R) bool { return same(k, r) }) {
			kept = append(kept, r)
		}
	}
	return kept
}

// HoldMutes keeps the mutes for one read, change and save; ReleaseMutes lets the next one start.
func (b *Book) HoldMutes() { b.mutesMu.Lock() }

func (b *Book) ReleaseMutes() { b.mutesMu.Unlock() }

// HoldPolicies keeps the policies for one read, change and save; ReleasePolicies lets the next one start.
func (b *Book) HoldPolicies() { b.policiesMu.Lock() }

func (b *Book) ReleasePolicies() { b.policiesMu.Unlock() }

// KeepMutes stores the mutes and then takes them; a failed write changes nothing. Without a store they are in memory
// only. The caller holds the mutes.
func (b *Book) KeepMutes(ctx context.Context, mutes []InboxMute) error {
	if st := b.core.Store(); st != nil {
		if err := st.PutSetting(ctx, MutesKey, mutes); err != nil {
			return err
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.mutes = mutes
	return nil
}

// KeepPolicies is KeepMutes for the policies. The caller holds the policies.
func (b *Book) KeepPolicies(ctx context.Context, policies []InboxPolicy) error {
	if st := b.core.Store(); st != nil {
		if err := st.PutSetting(ctx, PoliciesKey, policies); err != nil {
			return err
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.policies = policies
	return nil
}
