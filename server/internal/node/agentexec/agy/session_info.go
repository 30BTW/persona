package agy

import (
	"cmp"
	"os"
	"path/filepath"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy/panebind"
	agytranscript "github.com/nwverse/persona/server/internal/node/agentexec/agy/transcript"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/proto"
)

// SessionInfoSink receives typed Antigravity session.info field updates without passing untyped maps into the execution domain.
type SessionInfoSink interface {
	Has(key string) bool
	String(key string) string
	SetString(key, value string)
	SetInt(key string, value int)
	SetBool(key string, value bool)
	SetTime(key string, value time.Time)
	SetBreakdown(key string, value *proto.ContextBreakdown)
	Delete(key string)
}

// ApplyListedSessionInfo populates Antigravity-specific listed-row metadata on session.info.
func ApplyListedSessionInfo(row *proto.Session, isAssistant bool, shownMode string, info SessionInfoSink) {
	if row == nil || info == nil {
		return
	}
	if !isAssistant {
		info.SetString("permission_mode", shownMode)
	}
	info.SetTime("last_activity", row.UpdatedAt) // a row without one just got its conversation's
	if row.ContextTokens > 0 || row.OutputTokensValue() > 0 {
		info.SetInt("context_tokens", int(row.ContextTokens))
		info.SetInt("output_tokens", int(row.OutputTokensValue()))
		info.Delete("usage_unknown")
	}
	if bd := row.ContextBreakdown(); bd != nil {
		info.SetBreakdown("context_breakdown", bd)
	}
}

// ApplyPaneState applies persisted session state defaults to an Antigravity pane session.info payload.
func ApplyPaneState(info SessionInfoSink, st record.View, hasState bool) {
	if info == nil || !hasState {
		return
	}
	if st.Launcher() != "" {
		info.SetString("launcher", st.Launcher())
	}
	if st.Model() != "" {
		info.SetString("model", st.Model())
	}
	if st.AppMode() != "" {
		info.SetString("permission_mode", st.AppMode())
	}
}

// ApplyPaneRuntimeRow copies live Antigravity runtime row fields onto a pane session.info payload.
func ApplyPaneRuntimeRow(info SessionInfoSink, row proto.Session, breakdown *proto.ContextBreakdown) {
	if info == nil {
		return
	}
	if row.Model != "" {
		info.SetString("model", row.Model)
	}
	if !info.Has("title") && row.Title != "" {
		info.SetString("title", row.Title)
	}
	if row.Status != "" {
		info.SetString("status", row.Status)
	}
	if row.State != "" {
		info.SetString("state", row.State)
	}
	if !info.Has("permission_mode") && row.PermissionMode != "" {
		info.SetString("permission_mode", row.PermissionMode)
	}
	if row.Effort != "" {
		info.SetString("effort", row.Effort)
	}
	if row.ContextTokens > 0 || row.OutputTokensValue() > 0 {
		info.SetInt("context_tokens", int(row.ContextTokens))
		info.SetInt("output_tokens", int(row.OutputTokensValue()))
		info.Delete("usage_unknown")
	}
	if breakdown != nil {
		info.SetBreakdown("context_breakdown", breakdown)
	}
}

// ApplyPaneTranscriptMeta copies parsed transcript usage and breakdown onto an Antigravity pane session.info payload.
func ApplyPaneTranscriptMeta(info SessionInfoSink, model string, compactions, turns, ctxTokens, outTokens int, hasUsage bool, breakdown *proto.ContextBreakdown) {
	if info == nil {
		return
	}
	if model != "" {
		info.SetString("model", model)
	}
	info.SetInt("compactions", compactions)
	info.SetInt("turns", turns)
	if hasUsage {
		info.SetInt("context_tokens", ctxTokens)
		info.SetInt("output_tokens", outTokens)
		info.Delete("usage_unknown")
	}
	if breakdown != nil {
		info.SetBreakdown("context_breakdown", breakdown)
	}
}

// FinalizePaneSessionInfo resolves the displayed model, permission mode, and effort on an Antigravity pane session.info payload.
func FinalizePaneSessionInfo(
	info SessionInfoSink,
	shownModel func(fromTranscript string) string,
	sameModel func(a, b string) bool,
	hasSettings bool,
	settingsMode string,
	switchEffort func(shown, fromTranscript string) string,
	modelEffort func(shown string) string,
) {
	if info == nil {
		return
	}
	fromTranscript := info.String("model")
	if shown := shownModel(fromTranscript); shown != "" {
		info.SetString("model", shown)
	}
	shown := info.String("model")
	if shown != "" && !sameModel(shown, fromTranscript) {
		info.Delete("effort")
	}
	if hasSettings {
		if settingsMode != "" {
			info.SetString("permission_mode", settingsMode)
		}
		if e := switchEffort(shown, fromTranscript); e != "" {
			info.SetString("effort", e)
		}
	}
	if !info.Has("effort") && shown != "" {
		if e := modelEffort(shown); e != "" {
			info.SetString("effort", e)
		}
	}
}

// UnlistedMeta holds parsed transcript metadata needed to enrich an unlisted Antigravity session.info response.
type UnlistedMeta struct {
	modTime          time.Time
	cwd              string
	first            string
	model            string
	compactions      int
	turns            int
	contextTokens    int
	outputTokens     int
	hasUsage         bool
	contextBreakdown *proto.ContextBreakdown
}

// NewUnlistedMeta builds parsed transcript metadata for unlisted Antigravity session.info enrichment.
func NewUnlistedMeta(
	modTime time.Time,
	cwd, first, model string,
	compactions, turns, contextTokens, outputTokens int,
	hasUsage bool,
	breakdown *proto.ContextBreakdown,
) UnlistedMeta {
	return UnlistedMeta{
		modTime: modTime, cwd: cwd, first: first, model: model,
		compactions: compactions, turns: turns, contextTokens: contextTokens,
		outputTokens: outputTokens, hasUsage: hasUsage, contextBreakdown: breakdown,
	}
}

// UnlistedInfoDeps injects node state, presence probes, and transcript readers for unlisted Antigravity session.info.
type UnlistedInfoDeps struct {
	sessionScoped      bool
	runtimeHasDataDir  bool
	runtimeListed      bool
	startWait          time.Duration
	now                func() time.Time
	isUUID             func(string) bool
	isDesktopSession   func(string) bool
	hasConversation    func(rootDir, conv string) bool
	desktopRootFor     func(conv string) string
	sessionActive      func(id, conv string) bool
	state              func(id string) (record.View, bool)
	lockProbe          func(path string) panebind.LockState
	companionOwnsWrite func(conv string, writtenAt, now time.Time) bool
	readMeta           func(rootDir, conv, rel, id, stateModel, stateLauncher string) (UnlistedMeta, bool)
	promptTitle        func(string) string
	isAssistant        func(id string) bool
	shownMode          func(id string) string
}

// NewUnlistedInfoDeps constructs node dependencies for unlisted Antigravity session.info enrichment.
func NewUnlistedInfoDeps(
	sessionScoped, runtimeHasDataDir, runtimeListed bool,
	startWait time.Duration,
	now func() time.Time,
	isUUID func(string) bool,
	isDesktopSession func(string) bool,
	hasConversation func(rootDir, conv string) bool,
	desktopRootFor func(conv string) string,
	sessionActive func(id, conv string) bool,
	state func(id string) (record.View, bool),
	lockProbe func(path string) panebind.LockState,
	companionOwnsWrite func(conv string, writtenAt, now time.Time) bool,
	readMeta func(rootDir, conv, rel, id, stateModel, stateLauncher string) (UnlistedMeta, bool),
	promptTitle func(string) string,
	isAssistant func(id string) bool,
	shownMode func(id string) string,
) UnlistedInfoDeps {
	return UnlistedInfoDeps{
		sessionScoped: sessionScoped, runtimeHasDataDir: runtimeHasDataDir, runtimeListed: runtimeListed,
		startWait: startWait, now: now, isUUID: isUUID, isDesktopSession: isDesktopSession,
		hasConversation: hasConversation, desktopRootFor: desktopRootFor, sessionActive: sessionActive,
		state: state, lockProbe: lockProbe, companionOwnsWrite: companionOwnsWrite, readMeta: readMeta,
		promptTitle: promptTitle, isAssistant: isAssistant, shownMode: shownMode,
	}
}

// VerifiedTranscriptPath checks that rootDir/brain/<conv> contains a regular (non-symlink)
// Antigravity transcript file and returns its host path and brain-relative path.
func VerifiedTranscriptPath(rootDir, conv string, isUUID func(string) bool) (path, rel string, ok bool) {
	if rootDir == "" || isUUID == nil || !isUUID(conv) {
		return "", "", false
	}
	root, err := agytranscript.Brain(rootDir, conv)
	if err != nil {
		return "", "", false
	}
	defer root.Close()
	for _, candidate := range []string{panebind.TranscriptPath, panebind.FullTranscriptPath} {
		info, err := root.Lstat(candidate)
		if err == nil && info.Mode().IsRegular() {
			return filepath.Join(rootDir, "brain", conv, filepath.FromSlash(candidate)), candidate, true
		}
	}
	return "", "", false
}

func unlistedNow(deps UnlistedInfoDeps) time.Time {
	if deps.now != nil {
		return deps.now()
	}
	return time.Now()
}

func nativeTitleInRoot(rootDir, conv string) string {
	if rootDir == "" || conv == "" {
		return ""
	}
	return panebind.AgyResolveNativeTitle(
		filepath.Join(rootDir, filepath.FromSlash(panebind.MetadataRelPath)),
		conv, panebind.MetadataMaxBytes, nil,
		func(string) *panebind.AgyTitleBook { return nil },
		func(string, *panebind.AgyTitleBook) {},
		func(a, b os.FileInfo) bool { return false },
	)
}

func unlistedConversationLive(deps UnlistedInfoDeps, id, conv, rootDir string, summary *proto.SwarmSummary) bool {
	if !deps.runtimeListed {
		return true
	}
	if deps.sessionActive != nil && deps.sessionActive(id, conv) {
		return true
	}
	now := unlistedNow(deps)
	if deps.state != nil {
		if st, ok := deps.state(id); ok && (st.AwaitingFirstMessage() || !st.StartedAt().IsZero() && now.Sub(st.StartedAt()) < deps.startWait) {
			return true
		}
	}
	if summary != nil && summary.WorkingCount > 0 {
		return true
	}
	if rootDir != "" && conv != "" && deps.lockProbe != nil {
		var companionOwns func(writtenAt, now time.Time) bool
		if deps.companionOwnsWrite != nil {
			companionOwns = func(writtenAt, t time.Time) bool {
				return deps.companionOwnsWrite(conv, writtenAt, t)
			}
		}
		if panebind.HeldWith(rootDir, conv, panebind.TranscriptPath, panebind.FullTranscriptPath, now, deps.lockProbe, companionOwns) {
			return true
		}
		switch deps.lockProbe(filepath.Join(rootDir, "presence", conv+".lock")) {
		case panebind.LockHeld, panebind.LockUnknown:
			return true
		}
	}
	return false
}

// ApplyUnlistedSessionInfo populates verified local transcript metadata for an aged-out, non-live Antigravity
// runtime session so the hub can synthesize a read-only offline row without granting send/write capabilities.
func ApplyUnlistedSessionInfo(deps UnlistedInfoDeps, id, conv, rootDir string, summary *proto.SwarmSummary, info SessionInfoSink) {
	if info == nil || deps.isUUID == nil || !deps.isUUID(conv) || deps.readMeta == nil {
		return
	}
	if deps.sessionScoped && !deps.runtimeHasDataDir {
		return
	}
	if deps.isDesktopSession != nil && deps.isDesktopSession(id) && deps.hasConversation != nil && !deps.hasConversation(rootDir, conv) && deps.desktopRootFor != nil {
		rootDir = deps.desktopRootFor(conv)
	}
	if unlistedConversationLive(deps, id, conv, rootDir, summary) {
		return
	}
	path, rel, ok := VerifiedTranscriptPath(rootDir, conv, deps.isUUID)
	if !ok {
		return
	}
	var stCwd, stModel, stLauncher, stStartTitle, stAppMode, stTaskID, stWorkspaceID, stWorkspaceLabel string
	if deps.state != nil {
		if st, hasState := deps.state(id); hasState {
			stCwd = st.Cwd()
			stModel = st.Model()
			stLauncher = st.Launcher()
			stStartTitle = st.StartTitle()
			stAppMode = st.AppMode()
			stTaskID = st.TaskID()
			stWorkspaceID = st.WorkspaceID()
			stWorkspaceLabel = st.WorkspaceLabel()
		}
	}
	u, ok := deps.readMeta(rootDir, conv, rel, id, stModel, stLauncher)
	if !ok {
		return
	}
	info.SetString("transcript_path", path)
	info.SetBool("history_unavailable", false)
	if !u.modTime.IsZero() {
		info.SetTime("last_activity", u.modTime.UTC())
	}
	if cwd := cmp.Or(stCwd, u.cwd); cwd != "" {
		info.SetString("cwd", cwd)
	}
	if stLauncher != "" {
		info.SetString("launcher", stLauncher)
	}
	promptFallback := ""
	if deps.promptTitle != nil {
		promptFallback = deps.promptTitle(u.first)
	}
	if title := cmp.Or(nativeTitleInRoot(rootDir, conv), promptFallback, stStartTitle); title != "" {
		info.SetString("title", title)
	}
	model := cmp.Or(u.model, stModel)
	if model != "" {
		info.SetString("model", model)
	}
	if deps.isAssistant != nil && deps.isAssistant(id) {
		info.SetBool("assistant", true)
	} else {
		shown := ""
		if deps.shownMode != nil {
			shown = deps.shownMode(id)
		}
		if mode := cmp.Or(shown, stAppMode); mode != "" {
			info.SetString("permission_mode", mode)
		}
	}
	if stTaskID != "" {
		info.SetString("task_id", stTaskID)
	}
	if stWorkspaceID != "" {
		info.SetString("task_workspace_id", stWorkspaceID)
	}
	if stWorkspaceLabel != "" {
		info.SetString("workspace_label", stWorkspaceLabel)
	}
	info.SetInt("compactions", u.compactions)
	info.SetInt("turns", u.turns)
	if u.hasUsage {
		info.SetInt("context_tokens", u.contextTokens)
		info.SetInt("output_tokens", u.outputTokens)
		info.Delete("usage_unknown")
	}
	if u.contextBreakdown != nil {
		info.SetBreakdown("context_breakdown", u.contextBreakdown)
	}
}

// ApplyUnlistedSubagentSessionInfo populates verified local transcript metadata for an unlisted Antigravity
// subagent whose parent is also not live or listed.
func ApplyUnlistedSubagentSessionInfo(parentDeps, subDeps UnlistedInfoDeps, parentLive bool, id, parent, parentConv, parentRoot, sub, subRoot string, info SessionInfoSink) {
	if info == nil || subDeps.isUUID == nil || !subDeps.isUUID(sub) || subDeps.readMeta == nil {
		return
	}
	u, ok := subDeps.readMeta(subRoot, sub, panebind.TranscriptPath, id, "", "")
	if !ok {
		return
	}
	if u.model != "" {
		info.SetString("model", u.model)
	}
	info.SetInt("compactions", u.compactions)
	info.SetInt("turns", u.turns)
	info.SetInt("context_tokens", u.contextTokens)
	info.SetInt("output_tokens", u.outputTokens)
	if subDeps.sessionScoped {
		return
	}
	if parentLive || unlistedConversationLive(parentDeps, parent, parentConv, parentRoot, nil) || unlistedConversationLive(subDeps, id, sub, subRoot, nil) {
		return
	}
	path, _, verified := VerifiedTranscriptPath(subRoot, sub, subDeps.isUUID)
	if !verified {
		return
	}
	info.SetString("transcript_path", path)
	info.SetBool("history_unavailable", false)
	if !u.modTime.IsZero() {
		info.SetTime("last_activity", u.modTime.UTC())
	}
	promptFallback := ""
	if subDeps.promptTitle != nil {
		promptFallback = subDeps.promptTitle(u.first)
	}
	if title := cmp.Or(nativeTitleInRoot(subRoot, sub), promptFallback); title != "" {
		info.SetString("title", title)
	}
}
