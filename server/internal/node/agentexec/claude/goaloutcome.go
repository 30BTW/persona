package claude

import (
	"strings"

	"github.com/nwverse/persona/server/internal/screen"
)

// What Claude Code said to a start's /goal when it did not take, for the node's log.
const (
	goalUntrusted    = "the workspace is not trusted"
	goalHooksOff     = "hooks are restricted (disableAllHooks or allowManagedHooksOnly)"
	goalPolicyUnread = "the organization's settings were not read yet"
	goalOverLong     = "the condition is too long"
	goalEmpty        = "the condition is empty"
	goalUnknown      = "this Claude Code has no /goal"
)

// GoalOutcome reads what Claude Code said to a /goal typed at a screen that showed before: set, or why not; both
// zero while it has said nothing yet. Only what is new since before counts, never an earlier goal's line above it.
// Lines are joined first: a long condition wraps, and "Goal set:" may be split across two lines.
func GoalOutcome(before, shown string) (set bool, note string) {
	flat := strings.Join(strings.Fields(screen.Plain(shown)), " ")
	prev := strings.Join(strings.Fields(screen.Plain(before)), " ")
	newer := func(s string) bool { return strings.Count(flat, s) > strings.Count(prev, s) }
	switch {
	case newer("Goal set: "):
		return true, ""
	case newer("/goal is only available in trusted workspaces"):
		return false, goalUntrusted
	case newer("/goal can't run while hooks are restricted"):
		return false, goalHooksOff
	case newer("/goal can't run yet"):
		return false, goalPolicyUnread
	case newer("Goal condition is limited to"), newer("The goal condition exceeds"):
		return false, goalOverLong
	case newer("The goal condition is empty"):
		return false, goalEmpty
	case newer("Unknown command: /goal"):
		return false, goalUnknown
	}
	return false, ""
}
