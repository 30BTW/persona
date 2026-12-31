package record

import (
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/compaction"
	"github.com/nwverse/persona/server/internal/modelhttp"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// View is a session's record as it was when it was read. Each answer is a copy, so whoever has one cannot change the View,
// the store's record or a credential made of the View. The zero View says nothing.
type View struct {
	id  string
	row row
}

// What the session was started with.
func (v View) Launcher() string                 { return v.row.launch.launcher }
func (v View) Cwd() string                      { return v.row.launch.cwd }
func (v View) ConfigDir() string                { return v.row.launch.configDir }
func (v View) StartedAt() time.Time             { return v.row.launch.startedAt }
func (v View) StartOpID() string                { return v.row.launch.startOpID }
func (v View) CreationID() string               { return v.row.launch.creationID }
func (v View) Incarnation() string              { return v.row.launch.incarnation }
func (v View) TodoCreationID() string           { return v.row.launch.todoCreationID }
func (v View) ExternalResume() bool             { return v.row.launch.externalResume }
func (v View) EngineRuntime() string            { return v.row.launch.engineRuntime }
func (v View) CodexStartTier() string           { return v.row.launch.codexStartTier }
func (v View) StartTitle() string               { return v.row.launch.startTitle }
func (v View) InheritedTitle() string           { return v.row.launch.inheritedTitle }
func (v View) SkipLiveReplies() bool            { return v.row.launch.skipLiveReplies }
func (v View) MCPPolicy() *recordwire.MCPPolicy { return CloneDeep(v.row.launch.mcpPolicy) }

// The task the session works on and the sessions it comes from.
func (v View) TaskID() string                 { return v.row.lineage.taskID }
func (v View) WorkspaceID() string            { return v.row.lineage.workspaceID }
func (v View) WorkspaceHost() string          { return v.row.lineage.workspaceHost }
func (v View) WorkspaceLabel() string         { return v.row.lineage.workspaceLabel }
func (v View) TaskInstructions() string       { return v.row.lineage.taskInstructions }
func (v View) TaskInstructionFile() string    { return v.row.lineage.taskInstructionFile }
func (v View) TaskInstructionChannel() string { return v.row.lineage.taskInstructionChannel }
func (v View) SideOf() string                 { return v.row.lineage.sideOf }
func (v View) SidePromoted() bool             { return v.row.lineage.sidePromoted }
func (v View) IsSubagent() bool               { return v.row.lineage.isSubagent }
func (v View) ParentSessionID() string        { return v.row.lineage.parentSessionID }
func (v View) ParentMachineID() string        { return v.row.lineage.parentMachineID }
func (v View) SubagentOrigin() string         { return v.row.lineage.subagentOrigin }
func (v View) FreshFork() bool                { return v.row.lineage.freshFork }
func (v View) RoundForkOf() string            { return v.row.lineage.roundForkOf }

// The terminal the session is recorded in.
func (v View) Pane() string                           { return v.row.pane.pane }
func (v View) ReclaimedHerdr() bool                   { return v.row.pane.reclaimedHerdr }
func (v View) PersonaTab() bool                       { return v.row.pane.personaTab }
func (v View) OrcaTerminal() *recordwire.OrcaTerminal { return CloneDeep(v.row.pane.orcaTerminal) }
func (v View) OrcaBackendWorkspace() bool             { return v.row.pane.orcaBackendWorkspace }

// When the session was last seen running, why it stopped and what was observed of its process.
func (v View) StopCause() proto.StopCause            { return v.row.run.stopCause }
func (v View) StopCauseAt() int64                    { return v.row.run.stopCauseAt }
func (v View) RanAt() int64                          { return v.row.run.ranAt }
func (v View) CodexGoalPause() *recordwire.GoalPause { return CloneDeep(v.row.run.codexGoalPause) }

// What the session is restricted to.
func (v View) DispatchReadonly() bool         { return v.row.access.dispatchReadonly }
func (v View) EnforceReadonlyRuntime() string { return v.row.access.enforceReadonlyRuntime }
func (v View) EnforceReadonlyOSSandbox() bool { return v.row.access.enforceReadonlyOSSandbox }
func (v View) RemoteAgent() bool              { return v.row.access.remoteAgent }
func (v View) Visitor() bool                  { return v.row.access.visitor }
func (v View) VisitorProcess() string         { return v.row.access.visitorProcess }
func (v View) Guest() []string                { return CloneSlice(v.row.access.guest) }
func (v View) GuestKind() string              { return v.row.access.guestKind }
func (v View) GuestWebRead() *bool            { return CloneDeep(v.row.access.guestWebRead) }
func (v View) GuestRoomID() string            { return v.row.access.guestRoomID }
func (v View) RevokedGuestRoomID() string     { return v.row.access.revokedGuestRoomID }
func (v View) BoundaryConstraints() *proto.BoundaryConstraints {
	return CloneDeep(v.row.access.boundaryConstraints)
}

// The model the session runs with, the picks waiting for its next message and the stretches it continues.
func (v View) Model() string                         { return v.row.model.model }
func (v View) ModelFingerprint() string              { return v.row.model.modelFingerprint }
func (v View) ModelEffort() string                   { return v.row.model.modelEffort }
func (v View) ModelSource() modelhttp.Source         { return v.row.model.modelSource }
func (v View) ModelFromRecovery() bool               { return v.row.model.modelFromRecovery }
func (v View) ModelRecovery() *proto.ModelRecovery   { return CloneDeep(v.row.model.modelRecovery) }
func (v View) PendingSwitch() *proto.PendingSwitch   { return CloneDeep(v.row.model.pendingSwitch) }
func (v View) PendingModel() *recordwire.QueuedModel { return CloneDeep(v.row.model.pendingModel) }
func (v View) EngineHistory() []proto.EngineLeg      { return CloneSlice(v.row.model.engineHistory) }
func (v View) PendingHandoff() *recordwire.Handoff   { return CloneDeep(v.row.model.pendingHandoff) }

// The permission mode, effort and plan of the session.
func (v View) AppMode() string              { return v.row.mode.appMode }
func (v View) AppModeExplicit() bool        { return v.row.mode.appModeExplicit }
func (v View) AppModeAt() int64             { return v.row.mode.appModeAt }
func (v View) AutoDegraded() bool           { return v.row.mode.autoDegraded }
func (v View) AppEffort() string            { return v.row.mode.appEffort }
func (v View) PlanThen() string             { return v.row.mode.planThen }
func (v View) PlanSelfEntered() bool        { return v.row.mode.planSelfEntered }
func (v View) DesktopImportPlan() bool      { return v.row.mode.desktopImportPlan }
func (v View) DesktopPendingModel() string  { return v.row.mode.desktopPendingModel }
func (v View) DesktopPendingEffort() string { return v.row.mode.desktopPendingEffort }
func (v View) DesktopSeedRetry() *bool      { return CloneDeep(v.row.mode.desktopSeedRetry) }

// Who an assistant conversation is and what it is told with every message.
func (v View) RuntimeAssistant() bool                         { return v.row.send.runtimeAssistant }
func (v View) Origin() string                                 { return v.row.send.origin }
func (v View) OriginKnown() bool                              { return v.row.send.originKnown }
func (v View) IsMain() bool                                   { return v.row.send.isMain }
func (v View) IsLeader() bool                                 { return v.row.send.isLeader }
func (v View) MainCompactWindow() int                         { return v.row.send.mainCompactWindow }
func (v View) SupervisionInstructions() string                { return v.row.send.supervisionInstructions }
func (v View) SupervisionRole() assistantwire.SupervisionRole { return v.row.send.supervisionRole }
func (v View) StyleInstructions() string                      { return v.row.send.styleInstructions }
func (v View) SystemPrompt() string                           { return v.row.send.systemPrompt }
func (v View) SessionProfile() string                         { return v.row.send.sessionProfile }
func (v View) RouterPreassignedID() string                    { return v.row.send.routerPreassignedID }
func (v View) FollowsSetting() bool                           { return v.row.send.followsSetting }
func (v View) TaskExecution() bool                            { return v.row.send.taskExecution }
func (v View) AwaitingFirstMessage() bool                     { return v.row.send.awaitingFirstMessage }
func (v View) Opening() *OpeningRecord                        { return v.row.send.opening.Clone() }

// The segment the conversation runs in and its background tasks.
func (v View) SegmentOperation() string { return v.row.segment.segmentOperation }
func (v View) SegmentRetired() bool     { return v.row.segment.segmentRetired }
func (v View) SegmentInputs() []string  { return CloneSlice(v.row.segment.segmentInputs) }
func (v View) Tasks() []string          { return CloneSlice(v.row.segment.tasks) }

// The rewind the next message goes on from and the messages it took back.
func (v View) PendingRewindAnchor() string  { return v.row.rewind.pendingRewindAnchor }
func (v View) PendingRewindCutUUID() string { return v.row.rewind.pendingRewindCutUUID }
func (v View) PendingRewindReset() bool     { return v.row.rewind.pendingRewindReset }
func (v View) PendingRewindCut() *assistantwire.RewindCut {
	return CloneDeep(v.row.rewind.pendingRewindCut)
}
func (v View) RewindCuts() []assistantwire.RewindCut { return CloneSlice(v.row.rewind.rewindCuts) }
func (v View) RewindHeld() []assistantwire.RewindHeld {
	return CloneHeldMessages(v.row.rewind.rewindHeld)
}

// The compactions of the conversation and what it is to be told after one.
func (v View) RecoveryPending() string                      { return v.row.compact.recoveryPending }
func (v View) RecoveryHookPending() bool                    { return v.row.compact.recoveryHookPending }
func (v View) DiscussionLedger() string                     { return v.row.compact.discussionLedger }
func (v View) CompactProfile() compaction.CompactionProfile { return v.row.compact.compactProfile }
func (v View) CompactInstructions() string                  { return v.row.compact.compactInstructions }
func (v View) Compaction() *proto.Compaction                { return CloneDeep(v.row.compact.compaction) }
func (v View) AutomaticCompacts() []recordwire.AutomaticCompact {
	return CloneSlice(v.row.compact.automaticCompacts)
}
func (v View) IdleCompaction() *recordwire.IdleCompactionState {
	return CloneDeep(v.row.compact.idleCompaction)
}
func (v View) AgyIdleUncompactable() *recordwire.AgyIdleMarker {
	return CloneDeep(v.row.compact.agyIdleUncompactable)
}
func (v View) AgyIdleCompacted() *recordwire.AgyIdleMarker {
	return CloneDeep(v.row.compact.agyIdleCompacted)
}

// CanRestoreCodexAssistant reports whether the record may be an offline Codex assistant's, whose directory is still to
// be found.
func (v View) CanRestoreCodexAssistant() bool { return v.row.canRestoreCodexAssistant() }

func (v *row) canRestoreCodexAssistant() bool {
	return v.pane.pane == "" && !v.pane.personaTab && v.pane.orcaTerminal == nil && !v.pane.orcaBackendWorkspace &&
		!v.send.runtimeAssistant && v.launch.engineRuntime == "" && v.launch.launchTranscript == "" && !v.access.remoteAgent &&
		!v.launch.externalResume && !v.lineage.isSubagent && !v.segment.segmentRetired && v.lineage.sideOf == "" &&
		v.lineage.roundForkOf == "" && !proto.IsExternalLauncher(v.launch.launcher)
}
