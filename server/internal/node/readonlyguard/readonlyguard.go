// Package readonlyguard holds the node's pre-execution read-only tool classifier,
// project-local Claude plan settings helpers, and plan-then mode validation.
//
//persona:layer library
package readonlyguard

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/readonlycmd"
)

// ToolMatcher registers the built-ins that a readonly dispatch must not execute, plus PowerShell.
const ToolMatcher = "PowerShell|Write|Edit|MultiEdit|NotebookEdit|ExitPlanMode"

// ProjectPlansDirectory keeps a plan-mode Agent's plan files inside the project it works in instead of the user's
// global ~/.claude/plans directory. Claude Code resolves plansDirectory relative to the project root and accepts it
// from --settings; a path outside the root is rejected by Claude Code.
const ProjectPlansDirectory = ".persona/plans"

// ShouldDeny reports whether a tool call must be refused before execution on a readonly dispatch.
// Only provably read-only Bash inspection passes; every mutating built-in and PowerShell fails closed.
func ShouldDeny(toolName string, toolInput json.RawMessage, cwd string, stateDirs ...string) bool {
	return !Evaluate(toolName, toolInput, cwd, nil, stateDirs...).Allowed
}

func Evaluate(toolName string, toolInput json.RawMessage, cwd string, external readonlycmd.ExternalClassifier, stateDirs ...string) readonlycmd.Verdict {
	switch toolName {
	case "Bash":
		return readonlycmd.EvaluateForDispatch(toolInput, cwd, external, stateDirs...)
	case "PowerShell", "Write", "Edit", "MultiEdit", "NotebookEdit", "ExitPlanMode":
		return readonlycmd.Verdict{Code: "write_denied", Subject: toolName}
	}
	return readonlycmd.Verdict{Allowed: true}
}

// PrepareProjectPlansDirectory creates the session-local plan directory and ignores its contents in Git, so moving
// plan files out of the user's global home directory does not leave untracked files in the project's status.
func PrepareProjectPlansDirectory(cwd string, logf func(string, ...any)) {
	if cwd == "" {
		return
	}
	dir := filepath.Join(cwd, filepath.FromSlash(ProjectPlansDirectory))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		if logf != nil {
			logf("plan settings: create %s in %s: %v", ProjectPlansDirectory, cwd, err)
		}
		return
	}
	ignore := filepath.Join(dir, ".gitignore")
	if _, err := os.Stat(ignore); os.IsNotExist(err) {
		if err := os.WriteFile(ignore, []byte("*\n"), 0o600); err != nil && logf != nil {
			logf("plan settings: ignore %s: %v", ignore, err)
		}
	}
}

// MergeProjectPlansSettings returns the existing settings (a path or inline JSON) with plansDirectory added, as inline
// JSON so the user's own settings file is never modified. If the existing value cannot be read or parsed it is
// returned unchanged rather than dropping hooks or gateway configuration.
func MergeProjectPlansSettings(settings string, logf func(string, ...any)) string {
	values := map[string]any{}
	trimmed := strings.TrimSpace(settings)
	switch {
	case trimmed == "":
	case strings.HasPrefix(trimmed, "{"):
		if json.Unmarshal([]byte(trimmed), &values) != nil {
			return settings
		}
	default:
		raw, err := os.ReadFile(settings)
		if err != nil || json.Unmarshal(raw, &values) != nil {
			if logf != nil {
				logf("plan settings: cannot merge %s, leaving it unchanged", settings)
			}
			return settings
		}
	}
	if values == nil {
		values = map[string]any{}
	}
	values["plansDirectory"] = ProjectPlansDirectory
	raw, err := json.Marshal(values)
	if err != nil {
		return settings
	}
	return string(raw)
}

// PlanThenOf returns the post-approval mode to record for a plan-mode start when then is a known non-plan mode.
func PlanThenOf(mode, then string, allowed []string) string {
	if mode != "plan" || then == "" || then == "plan" || !slices.Contains(allowed, then) {
		return ""
	}
	return then
}

// PlanThenFlags returns the extra Claude flag required when a plan-mode start continues in bypassPermissions.
func PlanThenFlags(mode, then string, allowed []string) string {
	if PlanThenOf(mode, then, allowed) == proto.ModeBypass {
		return " --allow-dangerously-skip-permissions"
	}
	return ""
}

// GateUsageAllowed trusts a known local query or the usage wrapper in the
// original launch directory. Never use a hook-supplied working directory.
func GateUsageAllowed(valid, local bool, launch, fallback string, hasWrapper func(string) bool) bool {
	if !valid {
		return false
	}
	if local {
		return true
	}
	if launch == "" {
		launch = fallback
	}
	return launch != "" && hasWrapper(launch)
}
