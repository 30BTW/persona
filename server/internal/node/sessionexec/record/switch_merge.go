package record

import (
	"cmp"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// RestoreLaunchFields merges a captured launch credential onto the current row's fields, in place while the caller holds
// the record lock. When the switch had a row (had), empty credential fields keep the row as it is now; the model facts
// are replaced outright. Without a row the launcher family resets to the launcher the restart runs on and the model
// facts clear. A pending switch never survives the rollback.
func RestoreLaunchFields(r *LaunchRestore, had bool, launcher string,
	launcherPtr, cwdPtr *string, startedAtPtr *time.Time,
	modelPtr, fingerprintPtr, effortPtr, planThenPtr, engineRuntimePtr *string,
	mcpPolicyPtr **recordwire.MCPPolicy, dispatchReadonlyPtr *bool, boundariesPtr **proto.BoundaryConstraints,
	readonlyRuntimePtr *string, readonlySandboxPtr *bool, pendingSwitchPtr **proto.PendingSwitch,
) {
	if had {
		*launcherPtr = cmp.Or(r.Launcher(), *launcherPtr)
		*cwdPtr = cmp.Or(r.Cwd(), *cwdPtr)
		if !r.StartedAt().IsZero() {
			*startedAtPtr = r.StartedAt()
		}
		*modelPtr = r.Model()
		*fingerprintPtr = r.ModelFingerprint()
		*effortPtr = r.ModelEffort()
		*planThenPtr = r.PlanThen()
		*engineRuntimePtr = r.EngineRuntime()
		if r.MCPPolicy() != nil {
			*mcpPolicyPtr = recordwire.CloneMCPPolicy(r.MCPPolicy())
		}
		*dispatchReadonlyPtr = *dispatchReadonlyPtr || r.DispatchReadonly()
		*boundariesPtr = proto.MergeBoundaryConstraints(*boundariesPtr, r.BoundaryConstraints())
		MergeReadonlyBinding(readonlyRuntimePtr, readonlySandboxPtr, r.ReadonlyRuntime(), r.ReadonlyOSSandbox())
	} else {
		*launcherPtr = launcher
		*modelPtr = ""
		*fingerprintPtr = ""
		*effortPtr = ""
	}
	*pendingSwitchPtr = nil
}

// SwitchFieldSet is the switch-owned field pointers of one record. The fields are unexported so only the record package
// reads them; the root package passes its own field addresses through NewSwitchFieldSet.
type SwitchFieldSet struct {
	modelSource         *modelhttp.Source
	launcher            *string
	model               *string
	modelFingerprint    *string
	modelEffort         *string
	cwd                 *string
	startedAt           *time.Time
	planThen            *string
	pane                *string
	pendingSwitch       **proto.PendingSwitch
	dispatchReadonly    *bool
	boundaries          **proto.BoundaryConstraints
	readonlyRuntime     *string
	readonlySandbox     *bool
	pendingModel        **recordwire.QueuedModel
	engineHistory       *[]proto.EngineLeg
	pendingHandoff      **recordwire.Handoff
	mcpPolicy           **recordwire.MCPPolicy
	engineRuntime       *string
	remoteAgent         *bool
	visitor             *bool
	contentTaint        **proto.ContentTaint
	contentTaintCleared *bool
}

// NewSwitchFieldSet binds the switch-owned field pointers of one record.
func NewSwitchFieldSet(modelSource *modelhttp.Source, launcher, model, fingerprint, effort, cwd, planThen, pane, engineRuntime *string,
	startedAt *time.Time, pendingSwitch **proto.PendingSwitch, dispatchReadonly *bool, boundaries **proto.BoundaryConstraints,
	readonlyRuntime *string, readonlySandbox *bool, pendingModel **recordwire.QueuedModel,
	engineHistory *[]proto.EngineLeg, pendingHandoff **recordwire.Handoff, mcpPolicy **recordwire.MCPPolicy,
	remoteAgent, visitor *bool, contentTaint **proto.ContentTaint, contentTaintCleared *bool,
) *SwitchFieldSet {
	return &SwitchFieldSet{
		modelSource: modelSource, launcher: launcher, model: model, modelFingerprint: fingerprint, modelEffort: effort,
		cwd: cwd, startedAt: startedAt, planThen: planThen, pane: pane, pendingSwitch: pendingSwitch,
		dispatchReadonly: dispatchReadonly, boundaries: boundaries, readonlyRuntime: readonlyRuntime,
		readonlySandbox: readonlySandbox, pendingModel: pendingModel, engineHistory: engineHistory,
		pendingHandoff: pendingHandoff, mcpPolicy: mcpPolicy, engineRuntime: engineRuntime,
		remoteAgent: remoteAgent, visitor: visitor, contentTaint: contentTaint, contentTaintCleared: contentTaintCleared,
	}
}

// MergeSwitchFields writes the switch-owned fields of incoming onto current, in place. Fields the switch does not own
// stay as current has them; read-only evidence is merged and the MCP policy copied. Callers hold the record lock.
func MergeSwitchFields(current, incoming *SwitchFieldSet) {
	*current.modelSource = *incoming.modelSource
	*current.launcher = *incoming.launcher
	*current.model = *incoming.model
	*current.modelFingerprint = *incoming.modelFingerprint
	*current.modelEffort = *incoming.modelEffort
	*current.cwd = *incoming.cwd
	*current.startedAt = *incoming.startedAt
	*current.planThen = *incoming.planThen
	*current.pane = *incoming.pane
	*current.pendingSwitch = *incoming.pendingSwitch
	*current.dispatchReadonly = *current.dispatchReadonly || *incoming.dispatchReadonly
	*current.boundaries = proto.MergeBoundaryConstraints(*current.boundaries, *incoming.boundaries)
	MergeReadonlyBinding(current.readonlyRuntime, current.readonlySandbox, *incoming.readonlyRuntime, *incoming.readonlySandbox)
	*current.pendingModel = *incoming.pendingModel
	*current.engineHistory = *incoming.engineHistory
	*current.pendingHandoff = *incoming.pendingHandoff
	*current.mcpPolicy = recordwire.CloneMCPPolicy(*incoming.mcpPolicy)
	*current.engineRuntime = *incoming.engineRuntime
	*current.remoteAgent = *current.remoteAgent || *incoming.remoteAgent
	*current.visitor = *current.visitor || *incoming.visitor
	if (*incoming.contentTaint).Active() {
		*current.contentTaint = proto.MergeContentTaint(*current.contentTaint, *incoming.contentTaint)
		*current.contentTaintCleared = false
	}
}

// ResumeFieldSet binds the later-writer fields of a start row and the previous row.
type ResumeFieldSet struct {
	startedAt      *time.Time
	cwd            *string
	pendingSwitch  **proto.PendingSwitch
	pendingHandoff **recordwire.Handoff
	engineHistory  *[]proto.EngineLeg
	freshFork      *bool
	pendingModel   **recordwire.QueuedModel
}

// NewResumeFieldSet binds the inherited field pointers of one row.
func NewResumeFieldSet(startedAt *time.Time, cwd *string, pendingSwitch **proto.PendingSwitch,
	pendingHandoff **recordwire.Handoff, engineHistory *[]proto.EngineLeg, freshFork *bool,
	pendingModel **recordwire.QueuedModel,
) ResumeFieldSet {
	return ResumeFieldSet{
		startedAt: startedAt, cwd: cwd, pendingSwitch: pendingSwitch, pendingHandoff: pendingHandoff,
		engineHistory: engineHistory, freshFork: freshFork, pendingModel: pendingModel,
	}
}

// ResumeInherit copies the current row's later-writer values onto the new start row. When the captured pick is still the
// instance the row currently holds (or, for a memory-only pick, the shared book still holds it with no switch), the
// captured pick is replaced by a failed marker and returned; otherwise the newer instance stays.
//
// memoryPick says the captured pick came from the switch book rather than the record; memoryCurrent is the book's
// re-check result, evaluated by the caller while the record lock is held. gone is the failure reason.
func ResumeInherit(v, prev ResumeFieldSet, captured *recordwire.QueuedModel, memoryPick, memoryCurrent bool, gone string) *recordwire.QueuedModel {
	if !prev.startedAt.IsZero() {
		// A branch (fork.go) has no start time and starts now, so an empty previous time keeps the new time.
		*v.startedAt = *prev.startedAt
	}
	*v.cwd = KeepSpaceCwd(*prev.cwd, *v.cwd)
	// A switch to another launcher still waits for the next message (launcher_switch.go): a Resume on the launcher the
	// agent ran on keeps the pending switch; the switch's own start leaves it for the switch to clear.
	*v.pendingSwitch = *prev.pendingSwitch
	*v.pendingHandoff = *prev.pendingHandoff
	*v.engineHistory = *prev.engineHistory
	// A branch stays one until it has actually run (forkStarted); a failed start counts as not run.
	*v.freshFork = *prev.freshFork
	*v.pendingModel = *prev.pendingModel // a newer pick wins; only the same captured instance is failed

	samePick := captured != nil
	if memoryPick {
		samePick = samePick && *prev.pendingModel == nil && *prev.pendingSwitch == nil && memoryCurrent
	} else {
		samePick = samePick && *prev.pendingModel == captured
	}
	if samePick {
		failed := captured.Failed(gone)
		*v.pendingModel = failed
		return failed
	}
	return nil
}

// KeepSpaceCwd keeps a session record's folder inside its space when a resume names a directory outside that space (#12216).
func KeepSpaceCwd(prevCwd, cwd string) string {
	if space := identity.SpaceAt(prevCwd); space != "" && identity.SpaceAt(cwd) != space {
		return prevCwd
	}
	return cwd
}

// MetadataFieldSet binds the launch-metadata fields an adopted record keeps from the row it already has.
type MetadataFieldSet struct {
	compactProfile      *assistantwire.CompactionProfile
	compactInstructions *string
	retiredAtEpoch      *int64
	minSegmentEpoch     *int64
	cwd                 *string
	launcher            *string
	visitor             *bool
	visitorProcess      *string
	inheritedTitle      *string
	startedAt           *time.Time
	mcpPolicy           **recordwire.MCPPolicy
	contentTaint        **proto.ContentTaint
	contentTaintCleared *bool
	guest               *[]string
	opening             **OpeningRecord
	sessionProfile      *string
	systemPrompt        *string
	routerPreassignedID *string
	startOpID           *string
}

// NewMetadataFieldSet binds the metadata field pointers of one record.
func NewMetadataFieldSet(compactProfile *assistantwire.CompactionProfile, compactInstructions *string,
	retiredAtEpoch, minSegmentEpoch *int64, cwd, launcher, visitorProcess, inheritedTitle *string,
	visitor *bool, startedAt *time.Time, mcpPolicy **recordwire.MCPPolicy,
	contentTaint **proto.ContentTaint, contentTaintCleared *bool, guest *[]string, opening **OpeningRecord,
	sessionProfile, systemPrompt, routerPreassignedID, startOpID *string,
) *MetadataFieldSet {
	return &MetadataFieldSet{
		compactProfile: compactProfile, compactInstructions: compactInstructions,
		retiredAtEpoch: retiredAtEpoch, minSegmentEpoch: minSegmentEpoch, cwd: cwd, launcher: launcher,
		visitorProcess: visitorProcess, inheritedTitle: inheritedTitle, visitor: visitor, startedAt: startedAt,
		mcpPolicy: mcpPolicy, contentTaint: contentTaint, contentTaintCleared: contentTaintCleared, guest: guest,
		opening: opening, sessionProfile: sessionProfile, systemPrompt: systemPrompt,
		routerPreassignedID: routerPreassignedID, startOpID: startOpID,
	}
}

// KeepLaunchMetadata merges the metadata fields an incoming switch record does not own from the current row.
func KeepLaunchMetadata(dst, src *MetadataFieldSet) {
	if !dst.compactProfile.Known() {
		*dst.compactProfile = *src.compactProfile
		*dst.compactInstructions = *src.compactInstructions
	}
	*dst.retiredAtEpoch = max(*dst.retiredAtEpoch, *src.retiredAtEpoch)
	*dst.minSegmentEpoch = max(*dst.minSegmentEpoch, *src.minSegmentEpoch)
	*dst.cwd = cmp.Or(*dst.cwd, *src.cwd)
	*dst.launcher = cmp.Or(*dst.launcher, *src.launcher)
	*dst.visitor = *dst.visitor || *src.visitor
	*dst.visitorProcess = cmp.Or(*dst.visitorProcess, *src.visitorProcess)
	*dst.inheritedTitle = cmp.Or(*dst.inheritedTitle, *src.inheritedTitle)
	if dst.startedAt.IsZero() {
		*dst.startedAt = *src.startedAt
	}
	if *dst.mcpPolicy == nil {
		*dst.mcpPolicy = recordwire.CloneMCPPolicy(*src.mcpPolicy)
	}
	if !*dst.contentTaintCleared {
		*dst.contentTaint = proto.MergeContentTaint(*dst.contentTaint, *src.contentTaint)
	}
	if *dst.guest == nil && !*dst.visitor {
		*dst.opening = MergeOpening(*src.opening, *dst.opening)
	} else {
		*dst.opening = nil
	}
	PreserveRouterState(dst.sessionProfile, dst.systemPrompt, dst.routerPreassignedID, dst.startOpID,
		*src.sessionProfile, *src.systemPrompt, *src.routerPreassignedID, *src.startOpID)
}

// ClearEngineSwitchHistory clears the history and pending switch of a session a switch leaves. It reports whether a
// change was made.
func ClearEngineSwitchHistory(history *[]proto.EngineLeg, pendingSwitch **proto.PendingSwitch) bool {
	if *history == nil && *pendingSwitch == nil {
		return false
	}
	*history = nil
	*pendingSwitch = nil
	return true
}

// ReleaseEngineSession clears the history, switch and handoff, and drops the pane only while it still names the
// switch pane.
func ReleaseEngineSession(history *[]proto.EngineLeg, pendingSwitch **proto.PendingSwitch, handoff **recordwire.Handoff,
	pane *string, switchPane string,
) {
	*history = nil
	*pendingSwitch = nil
	*handoff = nil
	if *pane == switchPane {
		*pane = ""
	}
}

// SettleEngineSwitchTarget writes the switch outcome onto an existing target row. to is the engine the switch targets;
// model and effort are the codex facts used when the target has none.
func SettleEngineSwitchTarget(history *[]proto.EngineLeg, pendingSwitch **proto.PendingSwitch,
	dispatchReadonly *bool, boundaries **proto.BoundaryConstraints,
	legs []proto.EngineLeg, incomingReadonly bool, incomingBoundaries *proto.BoundaryConstraints,
) {
	*history = slices.Clone(legs)
	*pendingSwitch = nil
	*dispatchReadonly = *dispatchReadonly || incomingReadonly
	*boundaries = proto.MergeBoundaryConstraints(*boundaries, incomingBoundaries)
}

// SetEngineHistory replaces the engine history unless it already equals legs; it reports whether the row changed.
func SetEngineHistory(history *[]proto.EngineLeg, legs []proto.EngineLeg) bool {
	if proto.SameEngineHistory(*history, legs) {
		return false
	}
	*history = slices.Clone(legs)
	return true
}

// SwitchStartStartedAt keeps the previous start time of the same conversation, else starts now.
func SwitchStartStartedAt(previous time.Time, hadPrevious bool, now time.Time) time.Time {
	if hadPrevious && !previous.IsZero() {
		return previous
	}
	return now
}

// SwitchStartAppMode names the explicit plan/bypass mode a switch start records; other modes leave it unset.
func SwitchStartAppMode(mode string) (string, bool) {
	if mode == proto.ModePlan || mode == proto.ModeBypass {
		return mode, true
	}
	return "", false
}

// ConsumeHandoff clears the handoff only when it is the exact stored instance claim names; a nil claim clears whichever
// handoff is current. It reports whether one was cleared.
func ConsumeHandoff(current **recordwire.Handoff, claim *recordwire.Handoff) bool {
	if *current == nil {
		return false
	}
	if claim != nil && *current != claim {
		return false
	}
	*current = nil
	return true
}

// ResumePickIsCurrent reports whether the switch-book slot still holds the captured memory pick (or is empty).
func ResumePickIsCurrent(current, captured *recordwire.QueuedModel) bool {
	return current == nil || current == captured
}
