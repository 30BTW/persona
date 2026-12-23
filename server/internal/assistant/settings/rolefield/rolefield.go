// Package rolefield holds the pure collaboration-role contract field helpers shared by the
// settings approval card and the models role editor: approval-card labels, card suffixes,
// request validation, presence recording and omitted-field restore. Keeping them here
// (instead of the grandfathered settings/models packages) lets those frozen packages stay
// net-flat as role fields grow.
//
//persona:layer library
package rolefield

import (
	"encoding/json"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/i18n"
)

// DelegationDiff names a delegation mode on an approval card.
func DelegationDiff(l i18n.Lang, mode string) string {
	if mode == assistantwire.DelegationModeAlways {
		return i18n.T(l, "assistant-settings_diff.delegation_always")
	}
	return i18n.T(l, "assistant-settings_diff.delegation_prefer")
}

// BriefingDiff names the role's briefing granularity on an approval card; empty is default.
func BriefingDiff(l i18n.Lang, style string) string {
	switch style {
	case assistantwire.BriefingStyleOutcome:
		return i18n.T(l, "assistant-settings_diff.briefing_outcome")
	case assistantwire.BriefingStyleGuided:
		return i18n.T(l, "assistant-settings_diff.briefing_guided")
	default:
		return i18n.T(l, "assistant-settings_diff.briefing_default")
	}
}

// RoleCardSuffix renders the TierCardText " — …" suffixes for the delegation and briefing
// fields, which otherwise each append a conditional line.
func RoleCardSuffix(l i18n.Lang, t *assistantwire.ModelTier) string {
	var suffix string
	if t.Delegation() == assistantwire.DelegationModeAlways {
		suffix += " — " + i18n.T(l, "assistant-model_profiles.role_always_delegate")
	}
	if style, ok := assistantwire.CanonicalBriefingStyle(t.BriefingStyle); ok && style != "" {
		suffix += " — " + i18n.T(l, "assistant-model_profiles.role_briefing_"+style)
	}
	return suffix
}

// ValidateContract validates the role delegation mode and briefing style together.
func ValidateContract(name, delegation, briefing string) error {
	if _, ok := assistantwire.CanonicalDelegationMode(delegation); !ok {
		return i18n.Err("assistant-model_profiles.err_role_delegation_mode", i18n.Args{"tier": name, "mode": delegation})
	}
	if _, ok := assistantwire.CanonicalBriefingStyle(briefing); !ok {
		return i18n.Err("assistant-model_profiles.err_role_briefing_style", i18n.Args{"tier": name, "style": briefing})
	}
	return nil
}

// RestorePairBool restores two string fields from their stored values when the matching
// request flags say the fields were omitted.
func RestorePairBool(d1 *string, s1 string, sent1 bool, d2 *string, s2 string, sent2 bool) {
	if !sent1 {
		*d1 = s1
	}
	if !sent2 {
		*d2 = s2
	}
}

// RestorePairMap restores two string fields from the raw field map when each key is absent.
func RestorePairMap(d1 *string, s1 string, m1 map[string]json.RawMessage, k1 string, d2 *string, s2 string, m2 map[string]json.RawMessage, k2 string) {
	if _, ok := m1[k1]; !ok {
		*d1 = s1
	}
	if _, ok := m2[k2]; !ok {
		*d2 = s2
	}
}

// Present2 records whether the body carried two adjacent keys, in one assignment.
func Present2(fields map[string]json.RawMessage, a, b string) (bool, bool) {
	_, oka := fields[a]
	_, okb := fields[b]
	return oka, okb
}
