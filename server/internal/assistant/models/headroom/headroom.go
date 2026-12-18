// Package headroom holds pure quota-headroom window and account-filtering helpers.
//
//persona:layer library
package headroom

import (
	"strings"
	"time"
	"unicode"

	"github.com/nwverse/persona/server/internal/proto"
)

// modelGroupFiller lists words in group window names that do not identify a model family.
var modelGroupFiller = map[string]bool{
	"and": true, "models": true, "model": true, "the": true, "all": true, "other": true, "others": true,
}

// CanonicalProvider normalizes a usage provider identifier into its merged-account canonical form.
func CanonicalProvider(p string) string {
	p = strings.ToLower(strings.TrimSpace(p))
	if p == "agy" {
		return "antigravity"
	}
	return p
}

// WindowForModel reports whether window w measures model's usage: plan windows always match, while per-model windows
// match only when the candidate model belongs to them.
func WindowForModel(w proto.UsageWindow, model string) bool {
	if w.Model == "" {
		return true
	}
	model = strings.ToLower(strings.TrimSpace(model))
	if model == "" {
		return false
	}
	named := strings.ToLower(strings.TrimSpace(w.Model))
	if strings.Contains(named, "-") && !strings.ContainsAny(named, " /") {
		return proto.SameLauncherModel(named, model)
	}
	if named == model || strings.Contains(model, named) || strings.Contains(named, model) {
		return true
	}
	for _, word := range strings.FieldsFunc(named, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len(word) < 3 || modelGroupFiller[word] {
			continue
		}
		if strings.Contains(model, word) {
			return true
		}
	}
	return false
}

// LocalAccountOriginMachine extracts the machine ID prefix from a local-only account origin ("<machine>/<source>").
func LocalAccountOriginMachine(a proto.UsageAccount) string {
	if !a.Local || len(a.Sources) > 0 || a.Origin == "" {
		return ""
	}
	id, _, ok := strings.Cut(a.Origin, "/")
	if !ok || id == "" || strings.ContainsAny(id, ":#") {
		return ""
	}
	return id
}

// IsLocalOnlyAccount reports whether a usage account reflects only machine-local CLI subscriptions (never a gateway).
func IsLocalOnlyAccount(a proto.UsageAccount) bool {
	if len(a.Sources) > 0 || a.Ref != "" || a.Pass {
		return false
	}
	return a.Local || len(a.MachineIDs) > 0 || len(a.Machines) > 0 || len(a.LocalReadings) > 0 || LocalAccountOriginMachine(a) != ""
}

// NonLocalAccounts filters out machine-local subscription rows so unmatched third-party custom gateways
// never inherit a computer's own subscription headroom.
func NonLocalAccounts(accounts []proto.UsageAccount) []proto.UsageAccount {
	if len(accounts) == 0 {
		return nil
	}
	var out []proto.UsageAccount
	for _, a := range accounts {
		if IsLocalOnlyAccount(a) {
			continue
		}
		out = append(out, a)
	}
	return out
}

// HasLocalOnlyAccountForProvider reports whether accounts contains at least one machine-local subscription row for provider.
func HasLocalOnlyAccountForProvider(accounts []proto.UsageAccount, provider string) bool {
	target := CanonicalProvider(provider)
	if target == "" {
		return false
	}
	for _, a := range accounts {
		if CanonicalProvider(a.Provider) == target && IsLocalOnlyAccount(a) {
			return true
		}
	}
	return false
}

// InventoryModelRecovery reports when a blocked gateway model answer may take work again: the account or model
// cooldown and the model's available_at, then an applicable quota-window reset only for a temporary quota hold.
func InventoryModelRecovery(a proto.GatewayAccount, m proto.GatewayModelAvailability, model string, cooling bool, now time.Time) *time.Time {
	var soonest *time.Time
	add := func(at time.Time) {
		if !at.After(now) || soonest != nil && !at.Before(*soonest) {
			return
		}
		t := at
		soonest = &t
	}
	if cooling && a.CooldownUntil != nil && ModelRecoveryPlausible(m) {
		add(*a.CooldownUntil)
	}
	add(m.CooldownUntil)
	add(m.AvailableAt)
	if soonest != nil || !ModelQuotaHold(m) || !ModelRecoveryPlausible(m) {
		return soonest
	}
	for _, w := range a.Windows {
		if w.ResetsAt != nil && GatewayWindowAppliesToModel(w, model) {
			add(*w.ResetsAt)
		}
	}
	return soonest
}

// ModelRecoveryPlausible is false when the answer says the model is unsupported or its selectability is unknown.
func ModelRecoveryPlausible(m proto.GatewayModelAvailability) bool {
	return m.Capability != "unsupported" && m.State != "unsupported" && m.State != "unknown" && m.Selectable != "unknown"
}

// ModelQuotaHold reports whether a gateway model availability state represents a temporary quota or rate hold.
func ModelQuotaHold(m proto.GatewayModelAvailability) bool {
	switch m.State {
	case "cooldown", "exhausted", "restricted":
		return true
	}
	switch m.Reason {
	case "upstream_quota", "five_hour", "weekly", "rate_limited", "account_hold", "quota_gate":
		return true
	}
	return false
}

// GatewayWindowAppliesToModel reports whether a gateway inventory window applies to model.
func GatewayWindowAppliesToModel(w proto.GatewayWindow, model string) bool {
	switch strings.ToLower(strings.TrimSpace(w.Scope)) {
	case "", "account":
		return true
	case "model":
		name := strings.TrimSpace(w.ScopedModel)
		return name != "" && WindowForModel(proto.UsageWindow{Model: name}, model)
	default:
		return false
	}
}

// InventoryRecovery reports when an account the gateway cannot schedule may take work again.
func InventoryRecovery(a proto.GatewayAccount, cooling bool, now time.Time) *time.Time {
	if cooling && a.CooldownUntil != nil {
		t := *a.CooldownUntil
		return &t
	}
	var soonest *time.Time
	for _, w := range a.Windows {
		if w.ResetsAt != nil && w.ResetsAt.After(now) && (soonest == nil || w.ResetsAt.Before(*soonest)) {
			t := *w.ResetsAt
			soonest = &t
		}
	}
	return soonest
}
