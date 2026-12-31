package record

import (
	"time"

	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// modeFields is the permission mode, effort and plan of the session. Only this file changes a field of it.
type modeFields struct {
	appMode              string
	appModeExplicit      bool
	appModeAt            int64
	autoDegraded         bool
	appEffort            string
	planThen             string
	planSelfEntered      bool
	desktopImportPlan    bool
	desktopPendingModel  string
	desktopPendingEffort string
	desktopSeedRetry     *bool
}

// clone returns f with its own copy of everything it points to.
func (f modeFields) clone() modeFields {
	f.desktopSeedRetry = CloneDeep(f.desktopSeedRetry)
	return f
}

func decodeMode(w wireRow) modeFields {
	return modeFields{
		appMode:              w.AppMode,
		appModeExplicit:      w.AppModeExplicit,
		appModeAt:            w.AppModeAt,
		autoDegraded:         w.AutoDegraded,
		appEffort:            w.AppEffort,
		planThen:             w.PlanThen,
		planSelfEntered:      w.PlanSelfEntered,
		desktopImportPlan:    w.DesktopImportPlan,
		desktopPendingModel:  w.DesktopPendingModel,
		desktopPendingEffort: w.DesktopPendingEffort,
		desktopSeedRetry:     w.DesktopSeedRetry,
	}
}

func (f modeFields) encode(w *wireRow) {
	w.AppMode = f.appMode
	w.AppModeExplicit = f.appModeExplicit
	w.AppModeAt = f.appModeAt
	w.AutoDegraded = f.autoDegraded
	w.AppEffort = f.appEffort
	w.PlanThen = f.planThen
	w.PlanSelfEntered = f.planSelfEntered
	w.DesktopImportPlan = f.desktopImportPlan
	w.DesktopPendingModel = f.desktopPendingModel
	w.DesktopPendingEffort = f.desktopPendingEffort
	w.DesktopSeedRetry = f.desktopSeedRetry
}

func startedMode(mode, planThen string) modeFields {
	return modeFields{appMode: mode, planThen: planThen}
}

func claudeMode(c recordwire.ClaudeStart) modeFields {
	return modeFields{appMode: c.Mode, appModeExplicit: c.ExplicitMode, planThen: c.PlanThen}
}

func degradedMode(mode string, degraded bool) modeFields {
	return modeFields{appMode: mode, autoDegraded: degraded}
}

func explicitMode(mode string, explicit bool, effort string) modeFields {
	return modeFields{appMode: mode, appModeExplicit: explicit, appEffort: effort}
}

func importedMode(plan bool, planThen string) modeFields {
	return modeFields{desktopImportPlan: plan, planThen: planThen}
}

func seededMode(model, effort string, retry *bool) modeFields {
	return modeFields{desktopPendingModel: model, desktopPendingEffort: effort, desktopSeedRetry: CloneDeep(retry)}
}

func (f *modeFields) takeSwitch(from modeFields) { f.planThen = from.planThen }

func (f *modeFields) restore(r *LaunchRestore) { f.planThen = r.planThen }

func (f *modeFields) resumeIn(mode string) { f.appMode = mode }

// accept records the mode an accepted Antigravity start runs in; degraded counts only when it was asked for one.
func (f *modeFields) accept(mode string, asked, degraded bool) bool {
	changed := setIf(&f.appMode, mode, mode != "")
	return setIf(&f.autoDegraded, degraded, asked) || changed
}

func (f *modeFields) degrade(degraded bool) { f.autoDegraded = f.autoDegraded || degraded }

// choose records a mode somebody picked for this conversation.
func (f *modeFields) choose(mode string) { f.appMode, f.appModeExplicit = mode, true }

func (f *modeFields) preservePlan(fallbackPrev, newMode string, readonly, keepSelf bool) bool {
	return ApplyPlanThen(&f.appMode, &f.planThen, &f.planSelfEntered, fallbackPrev, newMode, readonly, keepSelf)
}

// PreservePlanThen records the plan transition for a mode change without setting
// the explicit mode flag.
func (s *Store) PreservePlanThen(id, prevMode, newMode string) {
	if s == nil || id == "" || newMode == "" {
		return
	}
	s.update(id, func(v *row) bool {
		return v.mode.preservePlan(prevMode, newMode, v.access.dispatchReadonly, false)
	})
}

// EnterPlanMode records the EnterPlanMode transition, creating an empty row only
// when the session has none.
func (s *Store) EnterPlanMode(id, prevMode string) {
	if s == nil || id == "" {
		return
	}
	s.updateOrCreate(id, row{}, func(v *row) bool {
		f := &v.mode
		then, self, changed := EnterPlanState(f.appMode, f.planThen, prevMode, f.planSelfEntered, v.access.dispatchReadonly)
		if changed {
			f.planThen, f.planSelfEntered = then, self
		}
		return changed
	})
}

// ClearPlanSelfEntered clears the self-entered plan mark, writing only when it was set.
func (s *Store) ClearPlanSelfEntered(id string) {
	if s == nil || id == "" {
		return
	}
	s.update(id, func(v *row) bool { return setIf(&v.mode.planSelfEntered, false, true) })
}

// FollowStoredMode follows a Claude resume's mode: a row without a launcher is not
// Persona's and stays untouched. Plan state transitions before the mode is synced.
func (s *Store) FollowStoredMode(id, storedMode string) {
	if s == nil || id == "" {
		return
	}
	s.update(id, func(v *row) bool {
		if v.launch.launcher == "" {
			return false
		}
		changed := v.mode.preservePlan("", storedMode, v.access.dispatchReadonly, storedMode == proto.ModePlan)
		if v.mode.appMode != storedMode || !v.mode.appModeExplicit {
			v.mode.choose(storedMode)
			changed = true
		}
		return changed
	})
}

// SaveStoppedChoice commits the one stopped-Claude settings write. An existing
// row is updated only while it still exists (false when it vanished); a missing
// row is created with ExternalResume and the requested cwd, and returns true so
// the caller's follow-up continues even when revocation blocked the create.
func (s *Store) SaveStoppedChoice(id, cwd string, had bool, c recordwire.StoppedChoice) bool {
	apply := func(v *row) bool {
		if c.Mode != "" {
			v.mode.preservePlan(c.PrevMode, c.Mode, v.access.dispatchReadonly, false)
			v.mode.choose(c.Mode)
			v.mode.appModeAt = c.ModeAt
		}
		if c.Effort != "" {
			v.mode.appEffort = c.Effort
		}
		v.model.chooseStopped(c)
		return true
	}
	if had {
		return s.update(id, apply)
	}
	s.updateOrCreate(id, row{launch: resumedLaunch("", cwd, true, time.Time{})}, apply)
	return true
}

// ConfirmCodexDefault applies a confirmed Codex default permission after the
// settings update, but only while the record still carries the bypass mode the
// confirmation started from: a newer mode wins, and a late confirmation writes nothing.
func (s *Store) ConfirmCodexDefault(id string) {
	if s == nil || id == "" {
		return
	}
	s.update(id, func(v *row) bool {
		return setIf(&v.mode.appMode, proto.ModeDefault, v.mode.appMode == proto.ModeBypass)
	})
}

// LeaveReadonly records the mode a turn took after leaving read-only, judged by readonly
// against the current stored mode rather than the request-time mode.
func (s *Store) LeaveReadonly(id, after string, readonly func(mode string) bool) {
	if s == nil || id == "" {
		return
	}
	s.update(id, func(v *row) bool {
		if !readonly(v.mode.appMode) {
			return false
		}
		v.mode.appMode = after
		return true
	})
}

// SetAutoDegraded records the auto mode's degradation flag, writing only on change.
func (s *Store) SetAutoDegraded(id string, degraded bool) {
	if s == nil || id == "" {
		return
	}
	s.update(id, func(v *row) bool { return setIf(&v.mode.autoDegraded, degraded, true) })
}

// ConfirmRuntimeMode commits the mode and degradation a runtime reply confirmed.
// Either read-only flag blocks the write; a missing record stays unblocked.
func (s *Store) ConfirmRuntimeMode(id, mode string, degraded bool) (blocked bool) {
	if s == nil || id == "" {
		return false
	}
	s.update(id, func(v *row) bool {
		if blocked = v.access.readonly(); blocked {
			return false
		}
		changed := setIf(&v.mode.appMode, mode, true)
		return setIf(&v.mode.autoDegraded, degraded, true) || changed
	})
	return blocked
}

// SaveModes records a requested mode/effort pair on the row, creating it with cwd
// when missing. The read-only filter and plan transition are evaluated on the
// current row inside the write; the explicit flag is set only for a non-empty mode.
func (s *Store) SaveModes(id, cwd, mode, effort, prevMode string, explicit, modelEffort bool) {
	if s == nil || id == "" || (mode == "" && effort == "") {
		return
	}
	s.updateOrCreate(id, row{launch: launchedAt("", cwd, time.Time{})}, func(v *row) bool {
		f := &v.mode
		mode := ReadonlyWriteMode(v.access.dispatchReadonly, v.access.enforceReadonlyRuntime != "", mode)
		changed := f.preservePlan(prevMode, mode, v.access.dispatchReadonly, false)
		changed = setIf(&f.appMode, mode, mode != "") || changed
		changed = setIf(&f.appModeExplicit, true, explicit && mode != "") || changed
		changed = setIf(&f.appEffort, effort, effort != "") || changed
		if modelEffort && effort != "" {
			changed = v.model.confirmEffort(effort) || changed
		}
		return v.launch.setCwd(cwd, v.launch.cwd == "") || changed
	})
}

// ConfirmModelEffort writes a terminal-confirmed effort, syncing AppEffort only when it was set.
func (s *Store) ConfirmModelEffort(id, effort string) {
	s.update(id, func(v *row) bool {
		model, app, changed := ConfirmModelEffort(v.model.modelEffort, v.mode.appEffort, effort)
		v.mode.appEffort = app
		v.model.confirmEffort(model)
		return changed
	})
}

// RecordDesktopStart records a new Claude Desktop chat's startup facts.
func (s *Store) RecordDesktopStart(id, launcher, cwd string, started time.Time, importPlan bool, planThen string) {
	s.put(id, row{launch: launchedAt(launcher, cwd, started), mode: importedMode(importPlan, planThen)})
}

// ConfirmDesktopPlan applies a resume import-plan confirmation under the lock.
func (s *Store) ConfirmDesktopPlan(id, askedThen string) {
	s.update(id, func(v *row) bool {
		plan, then, changed := DesktopPlanTransition(v.mode.desktopImportPlan, v.mode.planThen, askedThen)
		v.mode.desktopImportPlan, v.mode.planThen = plan, then
		return changed
	})
}

// RecordCodexAppStart records a new Codex App chat's startup facts; seedRetry keeps nil/false/true as three states.
func (s *Store) RecordCodexAppStart(id, launcher, cwd string, startedAt time.Time, model, effort string, seedRetry *bool) {
	s.put(id, row{launch: launchedAt(launcher, cwd, startedAt), mode: seededMode(model, effort, seedRetry)})
}

func (f *modeFields) seededWith(model, effort string) bool {
	return f.desktopPendingModel == model && f.desktopPendingEffort == effort
}

func (f *modeFields) settleSeed() { f.desktopPendingModel, f.desktopPendingEffort = "", "" }

// ConfirmDesktopPending clears the Codex App pending pair only while it matches the pair read before settings applied.
func (s *Store) ConfirmDesktopPending(id, model, effort string) {
	s.update(id, func(v *row) bool {
		if !v.mode.seededWith(model, effort) {
			return false
		}
		v.mode.settleSeed()
		return true
	})
}

// NoteDesktopSeed records a seed acknowledgement (false retry flag) or verified readback (clear flag and pair).
func (s *Store) NoteDesktopSeed(id, model, effort string, confirmed bool) {
	s.update(id, func(v *row) bool {
		if !v.mode.seededWith(model, effort) {
			return false
		}
		v.mode.desktopSeedRetry = new(bool)
		if confirmed {
			v.mode.desktopSeedRetry = nil
			v.mode.settleSeed()
		}
		return true
	})
}
