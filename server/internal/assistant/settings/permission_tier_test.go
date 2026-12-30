package settings

import (
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
)

func TestPermissionTierIsTheOwnersAlone(t *testing.T) {
	if got := SettingRiskTier(permissions.PermissionTierKey, "set", false, true); got != Tier3HardRedLine {
		t.Fatalf("SettingRiskTier(%q) = %v, want Tier3HardRedLine", permissions.PermissionTierKey, got)
	}
	if !IsTemplateExcluded(permissions.PermissionTierKey) {
		t.Fatalf("%q must be excluded from settings templates", permissions.PermissionTierKey)
	}
	// The tier and the policy share a conflict group, so contradictory batch writes fail deterministically.
	if tier, policy := BatchConflictGroup(permissions.PermissionTierKey), BatchConflictGroup(permissions.OrchestrationPolicyKey); tier != policy {
		t.Fatalf("conflict groups %q and %q", tier, policy)
	}
}
