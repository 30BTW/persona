package record

import (
	"cmp"

	"github.com/nwverse/persona/server/internal/proto"
)

// ReadonlyWriteMode filters the mode a read-only-bound session may persist: default/plan are allowed (plan then
// clears itself elsewhere), while any non-default/non-plan mode write is ignored so a concurrent read-only bind
// cannot be overwritten by a stale mode ack.
func ReadonlyWriteMode(dispatch, enforced bool, mode string) string {
	if (dispatch || enforced) && mode != "" && mode != proto.ModeDefault && mode != proto.ModePlan {
		return ""
	}
	return mode
}

// EnterPlanState computes updated PlanThen and PlanSelfEntered state for an agent EnterPlanMode transition.
// Entering from an existing plan mode leaves PlanSelfEntered false so owner/launch plan mode stays gated.
func EnterPlanState(appMode, planThen, prevMode string, selfEntered, readonly bool) (nextThen string, nextSelf, changed bool) {
	nextSelf = selfEntered
	if appMode != proto.ModePlan && prevMode != proto.ModePlan && !selfEntered {
		nextSelf, changed = true, true
	}
	nextThen, thenChanged := PreserveOrClearPlanThen(appMode, planThen, prevMode, proto.ModePlan, readonly)
	return nextThen, nextSelf, changed || thenChanged
}

// PreserveOrClearPlanThen captures the session's pre-plan non-plan permission mode when entering
// plan mode, and clears stale PlanThen when an explicit non-plan mode takes over.
func PreserveOrClearPlanThen(appMode, planThen, fallbackPrev, newMode string, readonly bool) (string, bool) {
	if readonly || newMode == "" {
		return planThen, false
	}
	if newMode == proto.ModePlan {
		if after := proto.PlanAfterMode(cmp.Or(appMode, fallbackPrev)); after != "" && planThen == "" {
			return after, true
		}
		return planThen, false
	}
	if (appMode != "" || fallbackPrev != "") && proto.PlanAfterMode(newMode) != "" && planThen != "" {
		return "", true
	}
	return planThen, false
}

// ClaudeStartMode returns the Claude CLI permission mode for a start or restore.
// Enforced read-only dispatches must not launch Claude in plan mode (which requires writing a plan
// file and calling ExitPlanMode) or bypassPermissions (which drops Claude's PermissionRequest second
// gate). Launching in default (ask) mode avoids plan mode while keeping both PreToolUse readonlyguard
// and PermissionRequest / hub capability rules active.
func ClaudeStartMode(mode string, enforceReadonly bool) string {
	if enforceReadonly {
		return proto.ModeDefault
	}
	return mode
}

// StoredClaudeMode returns the AppMode persisted in session state: enforced read-only Claude
// dispatches keep "plan" in state so rolling back to an older node restores plan mode.
func StoredClaudeMode(mode string, enforceReadonly bool) string {
	if enforceReadonly {
		return proto.ModePlan
	}
	return mode
}

// BackfillClaudeMode returns the permission mode to restore into a Claude pane's resume command
// after a node restart, translating enforced read-only sessions to default mode while preserving
// rollback-safe "plan" in persisted state.
func BackfillClaudeMode(appMode string, explicit, readonly, valid bool) string {
	if !explicit && !readonly || appMode != "" && !valid {
		return ""
	}
	return ClaudeStartMode(appMode, readonly)
}

// ApplyModeWrite applies the filtered mode/effort request to the row fields the store passes by address, combining
// the plan-then transition on the current (pre-write) AppMode. It reports whether anything changed; the caller holds
// the store lock and commits the row.
func ApplyModeWrite(appMode *string, explicit *bool, appEffort, modelEffort, planThen *string, selfEntered *bool,
	dispatchReadonly bool, enforceRuntime string, cwd *string,
	mode, effort, prevMode, reqCwd string, explicitReq, modelEffortReq bool) bool {
	filtered := ReadonlyWriteMode(dispatchReadonly, enforceRuntime != "", mode)
	changed := ApplyPlanThen(appMode, planThen, selfEntered, prevMode, filtered, dispatchReadonly, false)
	if filtered != "" && *appMode != filtered {
		*appMode = filtered
		changed = true
	}
	if explicitReq && filtered != "" && !*explicit {
		*explicit = true
		changed = true
	}
	if effort != "" && *appEffort != effort {
		*appEffort = effort
		changed = true
	}
	if modelEffortReq && effort != "" && *modelEffort != effort {
		*modelEffort = effort
		changed = true
	}
	if *cwd == "" && reqCwd != "" {
		*cwd = reqCwd
		changed = true
	}
	return changed
}

// ApplyPlanThen updates PlanThen and PlanSelfEntered for a mode write and reports a change. It mutates the fields in
// place; the caller holds the store lock.
func ApplyPlanThen(appMode, planThen *string, selfEntered *bool, fallbackPrev, newMode string, readonly, keepSelf bool) bool {
	next, changed := PreserveOrClearPlanThen(*appMode, *planThen, fallbackPrev, newMode, readonly)
	if changed {
		*planThen = next
	}
	if newMode != "" && !keepSelf && *selfEntered {
		*selfEntered = false
		return true
	}
	return changed
}

// AdvanceStop returns the next monotonic stop revision for cause at now: never before the stored revision.
func AdvanceStop(cause string, nowNano, oldAt int64) (nextCause string, nextAt int64) {
	return cause, max(nowNano, oldAt+1)
}

// GatewayRunAllowed is the pure state/time comparison for a gateway run observation on pane.
func GatewayRunAllowed(currentCause, pane, expectedPane string, stopAt, ranAt, updatedUnixNano, updatedUnix int64) bool {
	return currentCause == "" && pane != "" && pane == expectedPane &&
		updatedUnixNano > stopAt && ranAt < updatedUnix
}

// GatewayStopAllowed is the pure comparison for a gateway stop on pane after the error.
func GatewayStopAllowed(currentCause, pane, expectedPane string, stopAt, ranAt, updatedUnixNano, updatedUnix int64) bool {
	return currentCause == "" && updatedUnixNano > stopAt && pane == expectedPane &&
		ranAt > 0 && ranAt >= updatedUnix
}
