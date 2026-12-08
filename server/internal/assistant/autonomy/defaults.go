package autonomy

import (
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/assistant/settings"
	"github.com/nwverse/persona/server/internal/proto"
)

// Effective defaults: what a setting the owner never set means under the autonomous orchestration tier. They are read
// on every use and never written into the saved settings, so a value the owner set always wins, and switching back to
// guided or model_led restores the old default at once. Under guided and model_led each function returns exactly the
// default the caller passes in (or the setting's long-standing default), so those tiers do not change.
const (
	// AutonomousMaxReworkRounds is assistant.max_rework_rounds when unset (guided: the caller's default, 2).
	AutonomousMaxReworkRounds = 5
	// AutonomousRelayMaxHops is how far a cross-conversation relay may go from the owner's message (guided: 3). The
	// back-and-forth cap and per-pair, per-sender and once-per-message limits stay as they are.
	AutonomousRelayMaxHops = 5
	// AutonomousSnapshotBudget is the characters of context snapshot one message may carry (guided: 6000).
	AutonomousSnapshotBudget = 9000

	prEventsRouteToAgentKey = "assistant.pr_events_route_to_agent"
	promptRuntimeSlimKey    = "assistant.prompt_runtime_slim"

	// The stall policy and waiting kind under which a scheduled check's stall stays with the supervisor (the values of
	// schedule.StallPolicyKeepWaiting and db.WaitingKindExternal).
	stallPolicyKeepWaiting = "keep_waiting"
	waitingKindExternal    = "external"
)

// autonomousOn are the boolean settings that are off by default and on by default under autonomous.
var autonomousOn = map[string]bool{
	prEventsRouteToAgentKey:      true,
	promptRuntimeSlimKey:         true,
	settings.PromptWorkerSlimKey: true,
}

func autonomous(policy string) bool { return settings.IsAutonomousOrchestration(policy) }

// BoolSetting is the effective value of the off-by-default boolean setting key: the saved value when the owner set
// one, else on under autonomous for assistant.pr_events_route_to_agent, assistant.prompt_runtime_slim and
// assistant.prompt_worker_slim, else off.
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

// SnapshotBudget is the context snapshot budget: AutonomousSnapshotBudget under autonomous, else base.
func SnapshotBudget(policy string, base int) int {
	if autonomous(policy) {
		return max(base, AutonomousSnapshotBudget)
	}
	return base
}

// LimitFallbacksAuto reports whether assistant.limit_fallbacks takes its autonomous default, the machine's other
// launchers (LimitFallbackOrder): only under autonomous, only while the owner has neither named launchers nor turned
// the setting off by saving an empty list (off).
func LimitFallbacksAuto(policy string, off bool, saved []string) bool {
	if off || !autonomous(policy) {
		return false
	}
	for _, name := range saved {
		if strings.TrimSpace(name) != "" {
			return false
		}
	}
	return true
}

// LimitFallbacksOn reports whether a conversation a usage limit stopped may go on with another launcher: the owner
// named some in assistant.limit_fallbacks, or LimitFallbacksAuto.
func LimitFallbacksOn(policy string, off bool, saved []string) bool {
	return LimitFallbacksAuto(policy, off, saved) || slices.ContainsFunc(saved, func(n string) bool { return strings.TrimSpace(n) != "" })
}

// LimitFallbackOrder is the autonomous default of assistant.limit_fallbacks: the launchers available, in the order the
// machine lists them, without current (the launcher that stopped), external adapters, blanks and repeats, at most limit.
func LimitFallbackOrder(available []proto.Launcher, current string, limit int) []string {
	var out []string
	seen := map[string]bool{strings.TrimSpace(current): true}
	for _, l := range available {
		name := strings.TrimSpace(l.Name)
		if name == "" || seen[name] || proto.IsExternalLauncher(name) || len(out) >= limit {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out
}

// StallStaysWithSupervisor reports whether a scheduled check's long no-progress streak stays with the supervisor
// instead of asking the owner: under autonomous, for a keep_waiting schedule whose to-do waits on something external
// (no owner decision or action is pending). The supervisor is still signalled and decides; a to-do waiting on the
// owner, or with no keep_waiting policy, asks the owner as before.
func StallStaysWithSupervisor(policy, stallPolicy, waiting string) bool {
	return autonomous(policy) && stallPolicy == stallPolicyKeepWaiting && waiting == waitingKindExternal
}
