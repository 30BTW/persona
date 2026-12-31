package autonomy

import (
	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/assistant/settings/permissions"
)

// Effective defaults: what a setting the owner never set means under the autonomous orchestration tier. They are read
// on every use and never written into the saved settings, so a value the owner set always wins, and switching back to
// guided or model_led restores the old default at once. Under guided and model_led each function returns exactly the
// default the caller passes in (or the setting's long-standing default), so those tiers do not change.
const (
	// AutonomousMaxReworkRounds is assistant.max_rework_rounds when unset (guided: the caller's default, 2).
	AutonomousMaxReworkRounds = 5
	DefaultRelayMaxHops       = 3
	// AutonomousRelayMaxHops is how far a cross-conversation relay may go from the owner's message (guided: 3). The
	// back-and-forth cap and per-pair, per-sender and once-per-message limits stay as they are.
	AutonomousRelayMaxHops = 5
	// AutonomousSnapshotBudget is the characters of context snapshot one message may carry (guided: 6000).
	AutonomousSnapshotBudget = 9000

	prEventsRouteToAgentKey = "assistant.pr_events_route_to_agent"

	// The stall policy and waiting kind under which a scheduled check's stall stays with the supervisor (the values of
	// schedule.StallPolicyKeepWaiting and db.WaitingKindExternal).
	stallPolicyKeepWaiting = "keep_waiting"
	waitingKindExternal    = "external"
)

// autonomousOn are the boolean settings that are off by default and on by default under autonomous. Prompt switches
// (package promptprofile) are independent of permission and orchestration tiers and never appear here.
var autonomousOn = map[string]bool{
	prEventsRouteToAgentKey: true,
}

func autonomous(policy string) bool { return permissions.IsAutonomousOrchestration(policy) }

// BoolSetting is the effective value of the off-by-default boolean setting key: the saved value when the owner set
// one, else on under autonomous for assistant.pr_events_route_to_agent, else off.
func BoolSetting(policy, key string, saved *bool) bool {
	if saved != nil {
		return *saved
	}
	return autonomous(policy) && autonomousOn[key]
}

// ReworkRounds is assistant.max_rework_rounds before the caller's range check: the saved value when set, else
// AutonomousMaxReworkRounds under autonomous, else 0, which the caller reads as its own default.
func ReworkRounds(policy string, saved *int) int {
	switch {
	case saved != nil:
		return *saved
	case autonomous(policy):
		return AutonomousMaxReworkRounds
	}
	return 0
}

// RelayMaxHops is the relay hop limit: AutonomousRelayMaxHops under autonomous, else base.
func RelayMaxHops(policy string, base int) int {
	if autonomous(policy) {
		return max(base, AutonomousRelayMaxHops)
	}
	return base
}

func EffectiveRelayMaxHops(policy string, saved int) int {
	if settings.ValidRelayMaxHops(saved) {
		return saved
	}
	return RelayMaxHops(policy, DefaultRelayMaxHops)
}

// SnapshotBudget is the context snapshot budget: AutonomousSnapshotBudget under autonomous, else base.
func SnapshotBudget(policy string, base int) int {
	if autonomous(policy) {
		return max(base, AutonomousSnapshotBudget)
	}
	return base
}

// StallStaysWithSupervisor reports whether a scheduled check's long no-progress streak stays with the supervisor
// instead of asking the owner: under autonomous, for a keep_waiting schedule whose to-do waits on something external
// (no owner decision or action is pending). The supervisor is still signalled and decides; a to-do waiting on the
// owner, or with no keep_waiting policy, asks the owner as before.
func StallStaysWithSupervisor(policy, stallPolicy, waiting string) bool {
	return autonomous(policy) && stallPolicy == stallPolicyKeepWaiting && waiting == waitingKindExternal
}

// ParkedStallStaysWithSupervisor reports whether a scheduled check's no-progress streak stays with the supervisor
// because it already parked the to-do on something external (parkedExternally): under autonomous, whatever the
// schedule's stall policy. Asking the owner would also replace that park, and so end the wait it reports on.
func ParkedStallStaysWithSupervisor(policy string, parkedExternally bool) bool {
	return autonomous(policy) && parkedExternally
}
