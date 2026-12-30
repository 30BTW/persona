package permissions

import (
	"encoding/json"
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
)

func TestAnOldClientCannotReachFullAccessUnconfirmed(t *testing.T) {
	for _, tier := range []string{dispatchcap.TierDefault, dispatchcap.TierAcceptEdits, dispatchcap.TierAuto} {
		var s Settings
		var watch *bool
		s.SetTier(tier, &watch)
		if err := s.SetDefaultMode(dispatchcap.TierFullAccess, false, &watch); !errors.Is(err, ErrConfirmRequired) || s.Tier() != tier || s.Autonomous() || *watch {
			t.Fatalf("%s: err %v, tier %s", tier, err, s.Tier())
		}
		if err := s.SetDefaultMode(dispatchcap.TierFullAccess, true, &watch); err != nil || s.Tier() != dispatchcap.TierFullAccess || !s.Autonomous() || !s.InSync(watch) {
			t.Fatalf("%s confirmed: err %v, tier %s", tier, err, s.Tier())
		}
	}
}

func TestGuidedEndsFullAccessAndEverythingItDrove(t *testing.T) {
	var s Settings
	var watch *bool
	s.SetPolicy(OrchestrationAutonomous, &watch)
	if s.Tier() != dispatchcap.TierFullAccess || !*watch || !s.ApprovesReversible(false) || !s.InSync(watch) {
		t.Fatalf("autonomous: %+v", s)
	}
	s.SetPolicy(OrchestrationGuided, &watch)
	if s.Tier() != dispatchcap.TierDefault || *watch || s.ApprovesReversible(true) || s.Autonomous() || !s.InSync(watch) {
		t.Fatalf("guided: %+v", s)
	}
}

func TestASetTierDecidesOverWhatIsStored(t *testing.T) {
	s := Settings{v: stored{PermissionTier: dispatchcap.TierDefault, OrchestrationPolicy: OrchestrationAutonomous, DefaultPermissionMode: dispatchcap.TierFullAccess}}
	if s.Autonomous() || !s.SavedAutonomous() {
		t.Fatal("the policy in force and the stored one were mixed up")
	}
	if p := s.Projected(); p.SavedAutonomous() || p.DefaultMode() != dispatchcap.TierDefault {
		t.Fatalf("projected %+v", p)
	}
}

// The tier a change of the policy leaves is the one its writer leaves, for every state that can be stored.
func TestKeepsTierAsTheWriterDoes(t *testing.T) {
	tiers, kept := []string{"", "default", "acceptEdits", "auto", "bypassPermissions"}, 0
	for _, tier := range tiers {
		for _, mode := range append(tiers, "plan") {
			for _, policy := range []string{"", OrchestrationGuided, OrchestrationAutonomous} {
				for _, next := range []string{OrchestrationGuided, OrchestrationAutonomous} {
					before := state(tier, mode, policy, nil)
					after, watch := before, (*bool)(nil)
					after.SetPolicy(next, &watch)
					want := after.Tier() == before.Tier()
					if got := before.KeepsTier(OrchestrationPolicyKey, "set", json.RawMessage(`"`+next+`"`)); got != want {
						t.Errorf("tier %q, mode %q, policy %q set to %s: %v, want %v", tier, mode, policy, next, got, want)
					}
					if tier == dispatchcap.TierFullAccess && next == OrchestrationGuided && want {
						t.Error("full access outlives guided")
					}
					if want {
						kept++
					}
				}
			}
		}
	}
	var none Settings
	if kept == 0 || none.KeepsTier("assistant.agent_card_supervision", "set", json.RawMessage(`"guided"`)) ||
		none.KeepsTier(OrchestrationPolicyKey, "reset", nil) || none.KeepsTier(OrchestrationPolicyKey, "set", json.RawMessage(`{`)) {
		t.Error("another setting, another action or an unreadable value counts as one that keeps the tier")
	}
}
