package devices

import (
	"cmp"
	"encoding/hex"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

const antigravityUsageProvider = "antigravity"

func canonicalUsageProvider(provider string) string {
	provider = strings.ToLower(strings.TrimSpace(provider))
	if provider == "agy" {
		return antigravityUsageProvider
	}
	return provider
}

// antigravityAccountIdentity extracts an explicit signed-in Antigravity user identity when present, returning ""
// for generic placeholder labels ("Antigravity", "Antigravity · Gemini", numbered suffixes, etc.).
func antigravityAccountIdentity(a proto.UsageAccount) string {
	if canonicalUsageProvider(a.Provider) != antigravityUsageProvider {
		return ""
	}
	name := cmp.Or(a.AccountLabel, a.Name)
	if a.AccountLabel == "" && a.Name == a.Plan {
		return ""
	}
	head, _, _ := strings.Cut(name, "·")
	head = strings.ToLower(strings.TrimSpace(head))
	if head == "" || head == antigravityUsageProvider || head == "agy" {
		return ""
	}
	if i := strings.LastIndexByte(head, ' '); i >= 0 {
		base := strings.TrimSpace(head[:i])
		if n, err := strconv.Atoi(head[i+1:]); err == nil && n > 1 && (base == antigravityUsageProvider || base == "agy") {
			return ""
		}
	}
	if strings.Contains(head, "@") {
		return "email:" + head
	}
	if a.Local && len(a.Sources) == 0 {
		return "name:" + head
	}
	return ""
}

func sameAntigravityAccountIdentity(a, b proto.UsageAccount) bool {
	id := antigravityAccountIdentity(a)
	return id != "" && id == antigravityAccountIdentity(b)
}

// isIdentifiedAntigravitySample reports whether a is a local Antigravity sample carrying a verified
// account key. External gateway rows (Sources or Ref set) remain separate for per-window display reconciliation.
func isIdentifiedAntigravitySample(a proto.UsageAccount) bool {
	return canonicalUsageProvider(a.Provider) == antigravityUsageProvider &&
		a.Local && a.CodexAccountKey != "" && len(a.Sources) == 0 && a.Ref == ""
}

// isFailedEmptyAntigravitySample reports an error reading with no live windows so it cannot displace
// an older healthy windowed reading for the same account.
func isFailedEmptyAntigravitySample(a proto.UsageAccount) bool {
	return a.Problem != "" && len(a.Windows) == 0
}

// antigravitySampleBefore orders Antigravity samples within one merged account deterministically:
// non-failed-empty readings first, then newest SampledAt, verified account key, explicit signed-in identity,
// known plan, window count, and source tie-breakers so merged readings never depend on machine map order.
func antigravitySampleBefore(a, b proto.UsageAccount) bool {
	if failA, failB := isFailedEmptyAntigravitySample(a), isFailedEmptyAntigravitySample(b); failA != failB {
		return !failA
	}
	if !a.SampledAt.Equal(b.SampledAt) {
		return a.SampledAt.After(b.SampledAt)
	}
	if hasA, hasB := a.CodexAccountKey != "", b.CodexAccountKey != ""; hasA != hasB {
		return hasA
	}
	if hasA, hasB := antigravityAccountIdentity(a) != "", antigravityAccountIdentity(b) != ""; hasA != hasB {
		return hasA
	}
	if hasA, hasB := a.Plan != "", b.Plan != ""; hasA != hasB {
		return hasA
	}
	if len(a.Windows) != len(b.Windows) {
		return len(a.Windows) > len(b.Windows)
	}
	if a.Origin != b.Origin {
		return a.Origin < b.Origin
	}
	if a.Provider != b.Provider {
		return a.Provider < b.Provider
	}
	if a.Name != b.Name {
		return a.Name < b.Name
	}
	if a.Plan != b.Plan {
		return a.Plan < b.Plan
	}
	return slices.Compare(a.Machines, b.Machines) < 0
}

// sameProviderAccountConflict reports whether two samples of the same provider carry distinct explicit account
// identities (distinct cryptographic node AccountKeys, distinct emails a local collector reported, or distinct
// signed-in Antigravity emails/names of the same kind). An unnamed/generic sample never conflicts here so rolling
// upgrades and generic external pools still reconcile.
func sameProviderAccountConflict(a, b proto.UsageAccount) bool {
	if a.CodexAccountKey != "" && b.CodexAccountKey != "" && a.CodexAccountKey != b.CodexAccountKey {
		return true
	}
	if ea, eb := usageDetailsEmail(a), usageDetailsEmail(b); ea != "" && eb != "" && ea != eb {
		return true // two accounts a local collector named, even with a reset second in common
	}
	idA, idB := antigravityAccountIdentity(a), antigravityAccountIdentity(b)
	if idA == "" || idB == "" || idA == idB {
		return false
	}
	kindA, _, _ := strings.Cut(idA, ":")
	kindB, _, _ := strings.Cut(idB, ":")
	return kindA == kindB
}

// antigravityPairConflict reports whether external is another account than the computer's sample local, from what the
// merged rows do not show sameProviderAccountConflict: the email that local's collector reported, which only the details
// answer has as its label (both answers must show the same rows), and what another hub's usage answer said of external,
// its public label (reconcileForwardedUsage adds it later) and the row ID that hub gave it.
//
// None of them ever links two rows. The ID only counts against a verified local account, and only when the other hub read
// the account on computers alone. It has to be one that local's account can have, unless external's own name accounts
// for it: then it says no more than the label. An older computer without an account key gives an ID that nothing here
// can check, so its row stays separate.
func antigravityPairConflict(local, external proto.UsageAccount) bool {
	f := cmp.Or(external.Forwarded, &proto.ForwardedUsage{})
	local.AccountLabel = cmp.Or(usageDetailsEmail(local), local.AccountLabel)
	if sameProviderAccountConflict(local, external) { // before the label, which can hide an email in the name
		return true
	}
	external.AccountLabel = cmp.Or(external.AccountLabel, f.AccountLabel)
	if sameProviderAccountConflict(local, external) {
		return true
	}
	digest, isRow := strings.CutPrefix(string(f.ID), antigravityUsageProvider+"-")
	if sum, err := hex.DecodeString(digest); !isRow || err != nil || len(sum) != 4 { // usageRowID's form
		return false
	}
	return !f.HasSources && isIdentifiedAntigravitySample(local) &&
		!slices.Contains(antigravityRowIDs(local), string(f.ID)) && !slices.Contains(antigravityRowIDs(external), string(f.ID))
}

// antigravityRowIDs lists the IDs usageAccountID gives a computer's row for a's account: by its key, or its name without
// one, and by its email, which another hub may have from a collector.
func antigravityRowIDs(a proto.UsageAccount) []string {
	row := proto.UsageAccount{Provider: antigravityUsageProvider, Local: true, Windows: a.Windows, Name: a.Name, Plan: a.Plan,
		AccountLabel: a.AccountLabel, CodexAccountKey: a.CodexAccountKey}
	ids := []string{usageAccountID(row)}
	if email, ok := strings.CutPrefix(antigravityAccountIdentity(row), "email:"); ok {
		row.Details = &proto.UsageAccountDetails{Email: email}
		ids = append(ids, usageAccountID(row))
	}
	return ids
}

type antigravityQuotaKey struct {
	scope   string
	minutes int
	reset   int64
}

func antigravityWindowKey(a proto.UsageAccount, w proto.UsageWindow, now time.Time) (antigravityQuotaKey, bool) {
	if w.ResetsAt == nil || !w.ResetsAt.After(now) {
		return antigravityQuotaKey{}, false
	}
	return antigravityQuotaKey{a.AntigravityQuotaScope(w), w.WindowMinutes, w.ResetsAt.Unix()}, true
}

type usageReading struct {
	at    time.Time
	stale bool
}

func usageAccountReading(a proto.UsageAccount, now time.Time) usageReading {
	return usageReading{a.SampledAt, a.Stale || a.StaleAt != nil && !a.StaleAt.After(now)}
}

func (a usageReading) preferredTo(b usageReading) bool {
	if a.stale != b.stale {
		return !a.stale
	}
	return a.at.After(b.at)
}

type antigravityAccountScope struct {
	account int
	scope   string
}

// A negative peer means that exact matches identified more than one account for this scope.
type antigravityPeers map[antigravityAccountScope]int

func (peers antigravityPeers) record(group antigravityAccountScope, peer int) {
	if previous, ok := peers[group]; ok && previous != peer {
		peer = -1
	}
	peers[group] = peer
}

// byAccount drops the scopes, so a peer stays only where every scope names the same one.
func (peers antigravityPeers) byAccount() antigravityPeers {
	out := antigravityPeers{}
	for group, peer := range peers {
		out.record(antigravityAccountScope{account: group.account}, peer)
	}
	return out
}

// antigravityPairs returns the external row each local scope uniquely matches, and claims: every local row with a
// timed match on an external scope, including the matches too ambiguous to pair.
func antigravityPairs(accounts []proto.UsageAccount, now time.Time) (pairs, claims antigravityPeers) {
	externals := map[antigravityQuotaKey][]int{}
	for i, a := range accounts {
		if a.Provider != antigravityUsageProvider || a.Local || len(a.Sources) == 0 {
			continue
		}
		for _, w := range a.Windows {
			if key, ok := antigravityWindowKey(a, w, now); ok {
				externals[key] = append(externals[key], i)
			}
		}
	}
	local, external := antigravityPeers{}, antigravityPeers{}
	for i, a := range accounts {
		if a.Provider != antigravityUsageProvider || !a.Local || len(a.Sources) != 0 || isLocalFileUsage(a) {
			continue
		}
		for _, w := range a.Windows {
			if key, ok := antigravityWindowKey(a, w, now); ok {
				for _, peer := range externals[key] {
					if antigravityPairConflict(a, accounts[peer]) {
						continue
					}
					local.record(antigravityAccountScope{i, key.scope}, peer)
					external.record(antigravityAccountScope{peer, key.scope}, i)
				}
			}
		}
	}
	for group, peer := range local {
		if peer < 0 || external[antigravityAccountScope{peer, group.scope}] != group.account {
			delete(local, group)
		}
	}
	return local, external
}

// antigravitySlots indexes a's windows of one scope by length.
func antigravitySlots(a proto.UsageAccount, scope string) map[int][]int {
	slots := map[int][]int{}
	for i, w := range a.Windows {
		if a.AntigravityQuotaScope(w) == scope {
			slots[w.WindowMinutes] = append(slots[w.WindowMinutes], i)
		}
	}
	return slots
}

// untouchedAntigravitySlots is antigravitySlots for a scope nobody has used: one window per length, each at 0% without
// a reset. It is nil when any window of the scope says otherwise.
func untouchedAntigravitySlots(a proto.UsageAccount, scope string) map[int][]int {
	slots := antigravitySlots(a, scope)
	for _, slot := range slots {
		if w := a.Windows[slot[0]]; len(slot) != 1 || w.ResetsAt != nil || w.UsedPercent != 0 {
			return nil
		}
	}
	return slots
}

type antigravityWindowRef struct {
	account, window int
}

// Collect exact matches first. A disagreement in any comparable timed slot disqualifies
// the whole scope from sibling inference, even if we already found a matching timed slot.
func antigravityFoldTargets(accounts []proto.UsageAccount, now time.Time) map[antigravityWindowRef]antigravityWindowRef {
	targets := map[antigravityWindowRef]antigravityWindowRef{}
	pairs, claims := antigravityPairs(accounts, now)
	for group, peer := range pairs {
		local, remote := accounts[group.account], accounts[peer]
		slots := antigravitySlots(remote, group.scope)
		foldSiblings := group.scope != ""
		idle := map[int]int{} // local window index -> external index (-1 for a missing slot)
		for i, w := range local.Windows {
			if local.AntigravityQuotaScope(w) != group.scope {
				continue
			}
			slot := slots[w.WindowMinutes]
			if w.ResetsAt == nil {
				switch {
				case len(slot) == 0:
					idle[i] = -1
				case len(slot) == 1 && remote.Windows[slot[0]].ResetsAt == nil:
					idle[i] = slot[0]
				}
				continue
			}
			if !w.ResetsAt.After(now) {
				continue
			}
			match, matches := -1, 0
			for _, j := range slot {
				reset := remote.Windows[j].ResetsAt
				if reset == nil || !reset.After(now) {
					continue
				}
				if reset.Unix() != w.ResetsAt.Unix() {
					foldSiblings = false
				} else {
					match = j
					matches++
				}
			}
			if matches == 1 {
				targets[antigravityWindowRef{group.account, i}] = antigravityWindowRef{peer, match}
			} else if matches > 1 {
				foldSiblings = false
			}
		}
		if foldSiblings {
			for i, j := range idle {
				targets[antigravityWindowRef{group.account, i}] = antigravityWindowRef{peer, j}
			}
		}
	}
	owners := claims.byAccount()
	for row, peer := range pairs.byAccount() {
		if peer >= 0 && owners[antigravityAccountScope{account: peer}] == row.account {
			foldUntouchedAntigravityScopes(accounts, row.account, peer, targets, now)
		}
	}
	return targets
}

// An untouched scope has no reset to match, so its account has to come from the row's timed windows: all of them must
// already fold into peer without a rival slot. Each untouched scope then folds as a whole or not at all, and only onto
// a scope that peer itself reports as untouched.
func foldUntouchedAntigravityScopes(accounts []proto.UsageAccount, row, peer int, targets map[antigravityWindowRef]antigravityWindowRef, now time.Time) {
	local, remote := accounts[row], accounts[peer]
	scopes := map[string]bool{}
	for i, w := range local.Windows {
		scope := local.AntigravityQuotaScope(w)
		scopes[scope] = true
		if _, timed := antigravityWindowKey(local, w, now); !timed {
			continue
		}
		if _, folded := targets[antigravityWindowRef{row, i}]; !folded || len(antigravitySlots(remote, scope)[w.WindowMinutes]) != 1 {
			return
		}
	}
	for scope := range scopes {
		from, onto := untouchedAntigravitySlots(local, scope), untouchedAntigravitySlots(remote, scope)
		whole := scope != ""
		for minutes := range from {
			whole = whole && onto[minutes] != nil
		}
		if !whole {
			continue
		}
		for minutes, slot := range from {
			targets[antigravityWindowRef{row, slot[0]}] = antigravityWindowRef{peer, onto[minutes][0]}
		}
	}
}

// DisplayUsageAccounts reconciles forwarded subscriptions and per-scope Antigravity allowances for display.
// The usage panel and assistant's live snapshot both list these. Scheduling reads the original accounts.
// The result may share memory with accounts and must not be written into.
func DisplayUsageAccounts(accounts []proto.UsageAccount, now time.Time) []proto.UsageAccount {
	return reconcileForwardedUsage(reconcileAntigravityUsage(accounts, now), now)
}

// Reconcile the display response on copies so that the scheduler still sees the gateway inventory.
func reconcileAntigravityUsage(accounts []proto.UsageAccount, now time.Time) []proto.UsageAccount {
	targets := antigravityFoldTargets(accounts, now)
	if len(targets) == 0 {
		return accounts
	}
	out := slices.Clone(accounts)
	for i, a := range accounts {
		if !a.Local || a.Provider != antigravityUsageProvider || len(a.Sources) != 0 {
			continue
		}
		reading := usageAccountReading(a, now)
		joined := map[int]bool{} // external rows that already carry this row's readings
		kept := make([]proto.UsageWindow, 0, len(a.Windows))
		for j, w := range a.Windows {
			to, ok := targets[antigravityWindowRef{i, j}]
			if !ok {
				kept = append(kept, w)
				continue
			}
			remote := &out[to.account]
			if !remote.Local {
				remote.Local = true
				remote.Windows = slices.Clone(remote.Windows)
			}
			remote.Machines = uniqueSorted(slices.Concat(remote.Machines, a.Machines))
			remote.MachineIDs = uniqueSortedMachineIDs(slices.Concat(remote.MachineIDs, a.MachineIDs))
			if len(a.LocalReadings) > 0 && !joined[to.account] {
				joined[to.account] = true
				remote.LocalReadings = append(slices.Clone(remote.LocalReadings), a.LocalReadings...)
			}
			if to.window < 0 {
				remote.Windows = append(remote.Windows, w)
			} else if reading.preferredTo(usageAccountReading(accounts[to.account], now)) {
				remote.Windows[to.window].UsedPercent = w.UsedPercent
			}
			if reading.preferredTo(usageAccountReading(*remote, now)) {
				remote.SampledAt, remote.StaleAt, remote.Stale, remote.Problem = a.SampledAt, a.StaleAt, reading.stale, a.Problem
			}
		}
		if len(kept) != len(a.Windows) {
			out[i].Windows = kept
		}
	}
	for i, a := range out {
		if !a.Pass && len(a.Windows) > len(accounts[i].Windows) {
			slices.SortStableFunc(a.Windows, func(a, b proto.UsageWindow) int {
				if n := cmp.Compare(a.WindowMinutes, b.WindowMinutes); n != 0 {
					return n
				}
				return strings.Compare(a.Model, b.Model)
			})
		}
	}
	out = slices.DeleteFunc(out, func(a proto.UsageAccount) bool {
		return a.Provider == antigravityUsageProvider && a.Local && len(a.Sources) == 0 && len(a.Windows) == 0 && !isBalanceSample(a)
	})
	sortUsageAccounts(out)
	return out
}
