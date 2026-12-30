package entry

import (
	"encoding/json"
	"strings"
	"time"
)

const (
	ConfirmedBySupervisor  = "supervisor"
	HardReasonSupervisor   = "supervisor_confirmed"
	DispositionVerdictMark = "disposition"
)

// HasConfirmedBy is the exact confirmed_by test shared by standing/recall.
func HasConfirmedBy(confirmedBy string) bool {
	switch confirmedBy {
	case "user", "seed", ConfirmedBySupervisor:
		return true
	}
	return false
}

// HasNormalizedSovereignConfirmation preserves the older case-insensitive,
// trimmed origin/confirmed_by test used by supersession, plus supervisor.
func HasNormalizedSovereignConfirmation(origin, confirmedBy string) bool {
	switch strings.ToLower(strings.TrimSpace(origin)) {
	case "user_authored", "seed_confirmed":
		return true
	}
	switch strings.ToLower(strings.TrimSpace(confirmedBy)) {
	case "user", "seed", ConfirmedBySupervisor:
		return true
	}
	return false
}

// HasPrivacyOwnership preserves the privacy projector's narrower legacy ownership
// rule and treats supervisor decisions with the same care, without broadening
// it to seed confirmed_by or hard_reason values.
func HasPrivacyOwnership(origin, confirmedBy string) bool {
	if origin == "user_authored" || origin == "seed_confirmed" {
		return true
	}
	return confirmedBy == "user" || confirmedBy == ConfirmedBySupervisor
}

// HasExplicitConfirmation reports whether a person or supervisor explicitly
// confirmed the wording/status. It deliberately excludes a wording edit:
// callers decide separately whether UserEdited implies confirmation.
func HasExplicitConfirmation(origin, confirmedBy, hardReason string) bool {
	if origin == "user_authored" || origin == "seed_confirmed" {
		return true
	}
	if HasConfirmedBy(confirmedBy) {
		return true
	}
	switch hardReason {
	case "user_confirmed", "seed_hard", HardReasonSupervisor:
		return true
	}
	return false
}

// IsConfirmedHardLedger is the shared predicate for explicitly confirmed hard
// ledger rules. The confirmation branches deliberately use exact values so
// callers do not silently widen the definition. The status gate is exact too.
//
// This mirrors the ledger confirmation rule and adds only the hard-status
// requirement. In particular, a hypothesis seed is never confirmed here, even
// when it carries a wording edit or another confirmation-like field.
func IsConfirmedHardLedger(status, origin, confirmedBy, hardReason string, userEdited bool) bool {
	if status != LedgerStatusHard {
		return false
	}
	if origin == "seed_hypothesis" {
		return false
	}
	return userEdited || HasExplicitConfirmation(origin, confirmedBy, hardReason)
}

// IsAutoHardLedger reports whether a rule is hard without explicit user or confirmed-seed
// authority. Non-hard statuses are never automatic hard rules.
func IsAutoHardLedger(status, origin, confirmedBy, hardReason string, userEdited bool) bool {
	if status != LedgerStatusHard {
		return false
	}
	return !IsConfirmedHardLedger(status, origin, confirmedBy, hardReason, userEdited)
}

// IsConfirmedHard reports whether the projected item is a hard rule with explicit
// user or confirmed-seed authority. ConfirmedBy is declared for a follow-up projection
// change; when it is empty, Origin, HardReason, and UserEdited still participate.
func (r ResidentLedgerItem) IsConfirmedHard() bool {
	return IsConfirmedHardLedger(r.Status, r.Origin, r.ConfirmedBy, r.HardReason, r.UserEdited)
}

// IsAutoHard reports whether the projected item is a hard rule without explicit
// user or confirmed-seed authority.
func (r ResidentLedgerItem) IsAutoHard() bool {
	return IsAutoHardLedger(r.Status, r.Origin, r.ConfirmedBy, r.HardReason, r.UserEdited)
}

// TombstoneBlocksConfirmedHard applies the consumer-side tombstone rule: a confirmed-hard
// rule is blocked only by an explicit rule-page retirement targeting that same rule ID.
func TombstoneBlocksConfirmedHard(ts LineageTombstone, ruleID string) bool {
	rid := strings.TrimSpace(ruleID)
	if rid == "" {
		return false
	}
	return strings.EqualFold(strings.TrimSpace(ts.MarkedBy), "ledger_retire") &&
		strings.TrimSpace(ts.LedgerRef) == rid
}

// HardAuditEvent is a strictly text-free audit payload. Do not add wording, quote,
// summary, title, preview, or other free-form content fields. Layer, Op, From, To,
// and Reason carry enum/code values only; ID and CoveredBy carry identifiers only.
type HardAuditEvent struct {
	TS         string `json:"ts"`
	Layer      string `json:"layer"`
	ID         string `json:"id"`
	Op         string `json:"op"`
	From       string `json:"from,omitempty"`
	To         string `json:"to,omitempty"`
	HardBefore bool   `json:"hard_before"`
	HardAfter  bool   `json:"hard_after"`
	Reason     string `json:"reason,omitempty"`
	CoveredBy  string `json:"covered_by,omitempty"`
}

// HardAuditLogPrefix prefixes every formatted hard-policy audit line.
const HardAuditLogPrefix = "enkeep-memory: audit: "

// FormatHardAuditLog renders one deterministic JSON audit line with the shared prefix.
// A missing timestamp is filled with the current UTC time.
func FormatHardAuditLog(ev HardAuditEvent) string {
	if strings.TrimSpace(ev.TS) == "" {
		ev.TS = time.Now().UTC().Format(time.RFC3339)
	}
	b, _ := json.Marshal(ev)
	return HardAuditLogPrefix + string(b)
}
