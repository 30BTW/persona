package dispatchmatch

import (
	"cmp"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/dispatchcap"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func sameOrSubPath(dir, root string) bool {
	sep := "/"
	if proto.WindowsPath(root) {
		sep = `\`
	}
	return dir == root || strings.HasPrefix(dir, strings.TrimRight(root, sep)+sep)
}

func expandHomeDir(dir, home string) string {
	dir = strings.TrimSpace(dir)
	home = strings.TrimSpace(home)
	if home == "" || !proto.NodeAbs(home) {
		return dir
	}
	if rest, ok := strings.CutPrefix(dir, "~/"); ok {
		return path.Clean(strings.TrimRight(home, "/") + "/" + rest)
	}
	if rest, ok := strings.CutPrefix(dir, `~\`); ok {
		return strings.TrimRight(home, `\`) + `\` + rest
	}
	return dir
}

func normalizedRuntime(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "claude", "claude-code", "claude_code":
		return "claude"
	case "codex":
		return "codex"
	case "agy", "antigravity":
		return "agy"
	default:
		return strings.ToLower(strings.TrimSpace(name))
	}
}

// RecentWorkerTask captures the read-only constraints of one planned task for recent-worker matching.
type RecentWorkerTask struct {
	machine                string
	dir                    string
	workspaceMode          string
	reuseTodo              string
	continues              string
	role                   string
	taskType               string
	ownerStep              string
	pool                   string
	agyMode                string
	afterCount             int
	rolePipelineEnabled    bool
	hasDelegatedReadScopes bool
	boundary               *proto.BoundaryConstraints
	readonly               bool
	runtime                string
	launcher               string
	channel                string
	model                  string
	host                   string
	permission             string
	capability             string
	tierName               string
	tier                   *assistantwire.ModelTier
	hasManifestConstraints bool
	requireHub             bool
	candidateMachines      []string
}

// NewRecentWorkerTask builds a RecentWorkerTask with normalized basic identity and workspace fields.
func NewRecentWorkerTask(machine, dir, workspaceMode, reuseTodo, continues string) RecentWorkerTask {
	return RecentWorkerTask{
		machine:       strings.TrimSpace(machine),
		dir:           strings.TrimSpace(dir),
		workspaceMode: strings.TrimSpace(workspaceMode),
		reuseTodo:     strings.TrimSpace(reuseTodo),
		continues:     strings.TrimSpace(continues),
	}
}

func (t RecentWorkerTask) WithLifecycle(role, taskType, ownerStep, pool, agyMode string, afterCount int, rolePipelineEnabled, hasDelegatedReadScopes bool) RecentWorkerTask {
	t.role = strings.TrimSpace(role)
	t.taskType = strings.TrimSpace(taskType)
	t.ownerStep = strings.TrimSpace(ownerStep)
	t.pool = strings.TrimSpace(pool)
	t.agyMode = strings.TrimSpace(agyMode)
	t.afterCount = afterCount
	t.rolePipelineEnabled = rolePipelineEnabled
	t.hasDelegatedReadScopes = hasDelegatedReadScopes
	return t
}

func (t RecentWorkerTask) WithExecution(readonly bool, runtime, launcher, channel, model, host, permission, capability string, boundary *proto.BoundaryConstraints) RecentWorkerTask {
	t.readonly = readonly
	t.runtime = strings.TrimSpace(runtime)
	t.launcher = strings.TrimSpace(launcher)
	t.channel = strings.TrimSpace(channel)
	t.model = strings.TrimSpace(model)
	t.host = strings.TrimSpace(host)
	t.permission = strings.TrimSpace(permission)
	t.capability = strings.TrimSpace(capability)
	t.boundary = boundary
	return t
}

func (t RecentWorkerTask) WithPlacement(pc *assistantwire.PlacementConstraints) RecentWorkerTask {
	if pc == nil {
		return t
	}
	t.requireHub = pc.RequireHub
	t.candidateMachines = slices.Clone(pc.CandidateMachines)
	t.hasManifestConstraints = strings.TrimSpace(pc.OS) != "" || len(pc.Capabilities) > 0 ||
		len(pc.RequiredCLIs) > 0 || strings.TrimSpace(pc.RequiredRepoOrigin) != "" ||
		strings.TrimSpace(pc.RequiredEgressClass) != "" || strings.TrimSpace(pc.RequiredSkillFingerprint) != ""
	return t
}

func (t RecentWorkerTask) WithTier(name string, tier *assistantwire.ModelTier) RecentWorkerTask {
	t.tierName = strings.TrimSpace(name)
	t.tier = tier
	if tier != nil && tier.Readonly {
		t.readonly = true
	}
	return t
}

// EffectiveWorkspaceDir returns the workspace mode and concrete target directory for a planned task.
func EffectiveWorkspaceDir(cwd string, ws *assistantwire.TaskWorkspace) (mode, dir string) {
	dir = strings.TrimSpace(cwd)
	if ws != nil {
		mode = ws.Mode
		if mode == "existing" && strings.TrimSpace(ws.Existing) != "" {
			dir = strings.TrimSpace(ws.Existing)
		}
	}
	return mode, dir
}

// Eligible reports whether task may consider reusing a recently accepted idle worker.
func (t RecentWorkerTask) Eligible(isHost func(machine, dir string) bool) bool {
	if t.reuseTodo != "" || t.continues != "" || t.afterCount > 0 || t.ownerStep != "" ||
		strings.EqualFold(t.role, "leader") || strings.EqualFold(t.taskType, "review") ||
		t.rolePipelineEnabled || t.hasDelegatedReadScopes || t.agyMode != "" || t.pool != "" ||
		t.hasManifestConstraints {
		return false
	}
	switch t.workspaceMode {
	case "", "none", "existing":
	default:
		return false
	}
	return t.dir != "" && !isHost(t.machine, t.dir)
}

// RecentWorkerSource pairs a recently accepted to-do with its verified live session and device metadata.
type RecentWorkerSource struct {
	todoID           wireids.TodoID
	todoTitle        string
	acceptedAt       time.Time
	todoReadonly     bool
	machineID        string
	machineIsHub     bool
	machineHome      string
	session          proto.Session
	agentCwd         string
	boundary         *proto.BoundaryConstraints
	contextExhausted bool
	stopped          bool
	canSend          bool
}

// NewRecentWorkerSource builds a RecentWorkerSource for SelectRecentWorkers.
func NewRecentWorkerSource(todoID wireids.TodoID, todoTitle string, acceptedAt time.Time, todoReadonly bool,
	machineID string, machineIsHub bool, machineHome string,
	session proto.Session, agentCwd string, boundary *proto.BoundaryConstraints,
	contextExhausted, stopped, canSend bool) RecentWorkerSource {
	return RecentWorkerSource{
		todoID:           todoID,
		todoTitle:        todoTitle,
		acceptedAt:       acceptedAt,
		todoReadonly:     todoReadonly,
		machineID:        strings.TrimSpace(machineID),
		machineIsHub:     machineIsHub,
		machineHome:      strings.TrimSpace(machineHome),
		session:          session,
		agentCwd:         strings.TrimSpace(agentCwd),
		boundary:         boundary,
		contextExhausted: contextExhausted,
		stopped:          stopped,
		canSend:          canSend,
	}
}

// RecentAgentLink is one non-dismissed historical Agent link on a recently accepted to-do.
type RecentAgentLink struct {
	machineID string
	sessionID string
	cwd       string
	linkedAt  time.Time
}

// NewRecentAgentLink builds a RecentAgentLink.
func NewRecentAgentLink(machineID, sessionID, cwd string, linkedAt time.Time) RecentAgentLink {
	return RecentAgentLink{machineID: strings.TrimSpace(machineID), sessionID: strings.TrimSpace(sessionID), cwd: strings.TrimSpace(cwd), linkedAt: linkedAt}
}

// RecentTodoRecord is one owned, visible, recently accepted to-do with its non-dismissed agent links.
type RecentTodoRecord struct {
	id       wireids.TodoID
	title    string
	doneAt   time.Time
	readonly bool
	agents   []RecentAgentLink
}

// NewRecentTodoRecord builds a RecentTodoRecord.
func NewRecentTodoRecord(id wireids.TodoID, title string, doneAt time.Time, readonly bool, agents []RecentAgentLink) RecentTodoRecord {
	return RecentTodoRecord{id: id, title: title, doneAt: doneAt, readonly: readonly, agents: agents}
}

// RecentWorkerProbe holds the host callbacks used to validate live session availability and sendability.
type RecentWorkerProbe struct {
	openAgents  map[[2]string]bool
	latestDone  map[[2]string]time.Time
	lookupDev   func(machineID string) (assistantwire.Device, bool)
	isHub       func(assistantwire.Device) bool
	listSess    func(machineID string) []proto.Session
	sessionHit  func(proto.Session, string) bool
	canSend     func(assistantwire.Device, proto.Session) bool
	boundaryOf  func(machineID, sessionID string) *proto.BoundaryConstraints
	contextFull func(proto.Session) bool
	stopped     func(proto.Session) bool
	isHost      func(machine, dir string) bool
	sameMachine func(a, b string) bool
}

// NewRecentWorkerProbe constructs a RecentWorkerProbe.
func NewRecentWorkerProbe(
	openAgents map[[2]string]bool,
	latestDone map[[2]string]time.Time,
	lookupDev func(machineID string) (assistantwire.Device, bool),
	isHub func(assistantwire.Device) bool,
	listSess func(machineID string) []proto.Session,
	sessionHit func(proto.Session, string) bool,
	canSend func(assistantwire.Device, proto.Session) bool,
	boundaryOf func(machineID, sessionID string) *proto.BoundaryConstraints,
	contextFull func(proto.Session) bool,
	stopped func(proto.Session) bool,
	isHost func(machine, dir string) bool,
	sameMachine func(a, b string) bool,
) RecentWorkerProbe {
	return RecentWorkerProbe{
		openAgents: openAgents, latestDone: latestDone, lookupDev: lookupDev, isHub: isHub,
		listSess: listSess, sessionHit: sessionHit, canSend: canSend, boundaryOf: boundaryOf,
		contextFull: contextFull, stopped: stopped, isHost: isHost, sameMachine: sameMachine,
	}
}

// PopulateRecentWorkers resolves live sessions for records once and populates result[i].RecentWorkers for each task.
func PopulateRecentWorkers(now time.Time, window time.Duration, records []RecentTodoRecord, tasks []RecentWorkerTask, probe RecentWorkerProbe, result []assistantwire.ParentPreview) {
	if len(records) == 0 || len(tasks) == 0 {
		return
	}
	sessLists := map[string][]proto.Session{}
	var sources []RecentWorkerSource
	for _, rec := range records {
		agents := slices.Clone(rec.agents)
		slices.SortStableFunc(agents, func(a, b RecentAgentLink) int { return b.linkedAt.Compare(a.linkedAt) })
		for _, a := range agents {
			if a.machineID == "" || a.sessionID == "" {
				continue
			}
			dev, ok := probe.lookupDev(a.machineID)
			if !ok || !dev.Reachable || probe.openAgents[[2]string{a.machineID, a.sessionID}] || probe.openAgents[[2]string{dev.ID, a.sessionID}] ||
				probe.latestDone[[2]string{a.machineID, a.sessionID}].After(rec.doneAt) || probe.latestDone[[2]string{dev.ID, a.sessionID}].After(rec.doneAt) {
				continue
			}
			list, loaded := sessLists[dev.ID]
			if !loaded {
				list = probe.listSess(dev.ID)
				sessLists[dev.ID] = list
			}
			idx := slices.IndexFunc(list, func(c proto.Session) bool { return probe.sessionHit(c, a.sessionID) })
			if idx < 0 {
				continue
			}
			sess := list[idx]
			sources = append(sources, NewRecentWorkerSource(rec.id, rec.title, rec.doneAt, rec.readonly,
				dev.ID, probe.isHub(dev), dev.Home, sess, a.cwd, probe.boundaryOf(dev.ID, sess.SessionID),
				probe.contextFull(sess), probe.stopped(sess), probe.canSend(dev, sess)))
		}
	}
	if len(sources) == 0 {
		return
	}
	for i, task := range tasks {
		if i < len(result) {
			result[i].RecentWorkers = SelectRecentWorkers(now, window, task, sources, probe.isHost, probe.sameMachine)
		}
	}
}

// SelectRecentWorkers filters, ranks, and deduplicates eligible still-idle sessions from recently accepted tasks.
func SelectRecentWorkers(
	now time.Time,
	window time.Duration,
	task RecentWorkerTask,
	sources []RecentWorkerSource,
	isHost func(machine, dir string) bool,
	sameMachine func(a, b string) bool,
) []assistantwire.RecentWorkerCandidate {
	if !task.Eligible(isHost) || len(sources) == 0 {
		return nil
	}
	var matched []RecentWorkerSource
	for _, src := range sources {
		if recentWorkerSourceEligible(now, window, task, src, isHost, sameMachine) {
			matched = append(matched, src)
		}
	}
	if len(matched) == 0 {
		return nil
	}
	slices.SortStableFunc(matched, func(a, b RecentWorkerSource) int {
		if c := b.acceptedAt.Compare(a.acceptedAt); c != 0 {
			return c
		}
		if c := strings.Compare(string(a.todoID), string(b.todoID)); c != 0 {
			return c
		}
		if c := strings.Compare(a.machineID, b.machineID); c != 0 {
			return c
		}
		return strings.Compare(a.session.SessionID, b.session.SessionID)
	})
	seen := make(map[[2]string]bool, len(matched))
	out := make([]assistantwire.RecentWorkerCandidate, 0, min(4, len(matched)))
	for _, src := range matched {
		key := [2]string{src.machineID, src.session.SessionID}
		if seen[key] {
			continue
		}
		seen[key] = true
		cwd := cmp.Or(strings.TrimSpace(src.session.WorkspaceCwd), strings.TrimSpace(src.session.Cwd), src.agentCwd)
		model := strings.TrimSpace(src.session.Model)
		if model == "" && src.session.RequestedModel != nil {
			model = strings.TrimSpace(*src.session.RequestedModel)
		}
		out = append(out, assistantwire.RecentWorkerCandidate{
			TodoID:         src.todoID,
			TodoTitle:      src.todoTitle,
			MachineID:      wireids.MachineID(src.machineID),
			SessionID:      wireids.SessionID(src.session.SessionID),
			Agent:          normalizedRuntime(src.session.Agent),
			Launcher:       strings.TrimSpace(src.session.Launcher),
			Model:          model,
			Cwd:            cwd,
			PermissionMode: strings.TrimSpace(src.session.PermissionMode),
			AcceptedAt:     src.acceptedAt.UTC(),
		})
		if len(out) == 4 {
			break
		}
	}
	return out
}

func recentWorkerSourceEligible(
	now time.Time,
	window time.Duration,
	task RecentWorkerTask,
	src RecentWorkerSource,
	isHost func(machine, dir string) bool,
	sameMachine func(a, b string) bool,
) bool {
	if !src.canSend || src.acceptedAt.IsZero() || now.Sub(src.acceptedAt) > window {
		return false
	}
	sess := src.session
	if len(sess.SessionID) < 6 || sess.Assistant || sess.IsSubagent || sess.Archived || sess.IsDeleted() ||
		sess.HiddenByDirectory() || sess.Starting || src.stopped || src.contextExhausted || sess.ContextRestartRecommended {
		return false
	}
	if sess.Capabilities != nil {
		if !sess.Capabilities.Send {
			return false
		}
		if sess.Capabilities.StopCause != "" && !sess.Capabilities.StopCause.SupervisorMayResume() {
			return false
		}
	} else if sess.SourceKind != "" {
		return false
	}
	if sess.Status != proto.StatusIdle && sess.Status != proto.StatusDone {
		return false
	}
	if sess.State != "" && sess.State != proto.StateIdle && sess.State != proto.StateUnread {
		return false
	}
	if sess.BackgroundWorking || sess.PendingInteractions > 0 {
		return false
	}
	if task.machine != "" && !sameMachine(src.machineID, task.machine) {
		return false
	}
	if task.requireHub && !src.machineIsHub {
		return false
	}
	if len(task.candidateMachines) > 0 && !slices.ContainsFunc(task.candidateMachines, func(m string) bool {
		return sameMachine(src.machineID, m)
	}) {
		return false
	}
	targetDir := expandHomeDir(task.dir, src.machineHome)
	if !proto.NodeAbs(targetDir) || isHost(src.machineID, targetDir) {
		return false
	}
	if !sameOrSubCheckoutDir(targetDir, src.machineID, sess, src.agentCwd, isHost) {
		return false
	}
	return compatibleWorkerRuntimeAndAccess(task, src)
}

func sameOrSubCheckoutDir(targetDir, machineID string, sess proto.Session, fallbackCwd string, isHost func(machine, dir string) bool) bool {
	targetKey := proto.NodeKey(targetDir)
	worktree := strings.TrimSpace(sess.Worktree)
	if worktree != "" && isHost(machineID, worktree) {
		worktree = ""
	}
	if worktree != "" && proto.NodeAbs(worktree) {
		return sameOrSubPath(targetKey, proto.NodeKey(worktree))
	}
	liveCwd := cmp.Or(strings.TrimSpace(sess.WorkspaceCwd), strings.TrimSpace(sess.Cwd))
	if liveCwd == "" {
		liveCwd = strings.TrimSpace(fallbackCwd)
	}
	if !proto.NodeAbs(liveCwd) || isHost(machineID, liveCwd) {
		return false
	}
	return sameOrSubPath(targetKey, proto.NodeKey(liveCwd))
}

func compatibleWorkerRuntimeAndAccess(task RecentWorkerTask, src RecentWorkerSource) bool {
	sess := src.session
	perm := strings.TrimSpace(sess.PermissionMode)
	sessPlan := strings.EqualFold(perm, proto.ModePlan)
	taskPerm := task.permission
	if strings.EqualFold(taskPerm, proto.ModePlan) {
		taskPerm = proto.ModePlan
	}
	wantReadonly := dispatchcap.ReadonlyIntent(task.readonly, taskPerm, task.capability)
	wantPlan := dispatchcap.IsPlanCapability(task.capability) || strings.EqualFold(task.permission, proto.ModePlan)
	if wantReadonly {
		if !src.todoReadonly || !sessPlan {
			return false
		}
	} else {
		if src.todoReadonly {
			return false
		}
		if wantPlan {
			if !sessPlan {
				return false
			}
		} else if sessPlan {
			return false
		}
	}
	if !task.boundary.Equal(src.boundary) {
		return false
	}
	if task.permission != "" && !strings.EqualFold(perm, task.permission) {
		return false
	}
	if task.capability != "" {
		switch strings.ToLower(task.capability) {
		case "readonly":
			if !sessPlan || !src.todoReadonly {
				return false
			}
		case dispatchcap.PlanCapability:
			if !sessPlan {
				return false
			}
		case "workspace":
			if wantReadonly {
				return false
			}
			if sessPlan {
				if !wantPlan {
					return false
				}
			} else {
				level, source := dispatchcap.TrustedSessionCeiling(true, perm)
				if source != "session_mode" || level != "workspace" {
					return false
				}
			}
		case "full":
			if wantReadonly || sessPlan {
				return false
			}
			level, source := dispatchcap.TrustedSessionCeiling(true, perm)
			if source != "session_mode" || level != "full" || dispatchcap.ModeRequiredCeiling(perm) != "full" {
				return false
			}
		default:
			return false
		}
	}
	sessAgent := normalizedRuntime(sess.Agent)
	if task.runtime != "" && normalizedRuntime(task.runtime) != sessAgent {
		return false
	}
	if task.launcher != "" {
		if strings.TrimSpace(sess.Launcher) != "" {
			if !strings.EqualFold(strings.TrimSpace(sess.Launcher), task.launcher) {
				return false
			}
		} else if !strings.EqualFold(sessAgent, task.launcher) {
			return false
		}
	}
	if task.channel != "" && !strings.EqualFold(strings.TrimSpace(sess.Launcher), task.channel) {
		return false
	}
	if task.model != "" {
		requested := ""
		if sess.RequestedModel != nil {
			requested = strings.TrimSpace(*sess.RequestedModel)
		}
		if !strings.EqualFold(strings.TrimSpace(sess.Model), task.model) && !strings.EqualFold(requested, task.model) {
			return false
		}
	}
	if !compatibleWorkerHost(task.host, sess, sessAgent) {
		return false
	}
	if task.tierName != "" {
		if task.tier == nil {
			return false
		}
		if !compatibleWorkerTier(task, *task.tier, sess, sessAgent) {
			return false
		}
	}
	return true
}

func isCompanionHostSession(sess proto.Session, sessAgent string) bool {
	sessHost := strings.ToLower(strings.TrimSpace(sess.Host))
	if sessHost == proto.HostAgy || sessHost == "companion" {
		return true
	}
	if sessHost != "" {
		return false
	}
	if sess.SourceKind == proto.SourceRuntime && strings.EqualFold(strings.TrimSpace(sess.SourceInstanceID), proto.HostAgy) {
		return true
	}
	return sessAgent == proto.HostAgy && strings.TrimSpace(sess.PaneID) == ""
}

func compatibleWorkerHost(wantHost string, sess proto.Session, sessAgent string) bool {
	want := strings.ToLower(strings.TrimSpace(wantHost))
	if want == "" {
		return true
	}
	sessHost := strings.ToLower(strings.TrimSpace(sess.Host))
	companion := isCompanionHostSession(sess, sessAgent)
	switch {
	case want == proto.HostAgy || want == "companion":
		return companion
	case want == "engine":
		return !companion && proto.IsEngineHost(sessHost)
	case want == proto.EngineHerdrBoth:
		return !companion && slices.Contains(proto.EngineHostsOf(proto.EngineHerdrBoth).Hosts, sessHost)
	case proto.IsEngineHost(want):
		return !companion && sessHost == want
	default:
		return false
	}
}

func compatibleWorkerTier(task RecentWorkerTask, tier assistantwire.ModelTier, sess proto.Session, sessAgent string) bool {
	if tier.PermissionMode != "" && task.permission == "" && !strings.EqualFold(strings.TrimSpace(sess.PermissionMode), strings.TrimSpace(tier.PermissionMode)) {
		return false
	}
	if tier.Host != nil && strings.TrimSpace(*tier.Host) != "" && task.host == "" && !compatibleWorkerHost(*tier.Host, sess, sessAgent) {
		return false
	}
	if task.launcher != "" || task.runtime != "" || task.model != "" {
		return true
	}
	matchPair := func(launcher, runtime, model string) bool {
		if launcher = strings.TrimSpace(launcher); launcher != "" {
			if sl := strings.TrimSpace(sess.Launcher); sl != "" {
				if !strings.EqualFold(sl, launcher) {
					return false
				}
			} else if !strings.EqualFold(sessAgent, launcher) {
				return false
			}
		}
		if runtime = strings.TrimSpace(runtime); runtime != "" && normalizedRuntime(runtime) != sessAgent {
			return false
		}
		if model = strings.TrimSpace(model); model != "" {
			req := ""
			if sess.RequestedModel != nil {
				req = strings.TrimSpace(*sess.RequestedModel)
			}
			if !strings.EqualFold(strings.TrimSpace(sess.Model), model) && !strings.EqualFold(req, model) {
				return false
			}
		}
		return true
	}
	if len(tier.Candidates) > 0 {
		for _, c := range tier.Candidates {
			if matchPair(c.Launcher, "", c.Model) {
				return true
			}
		}
		return false
	}
	return matchPair(tier.Launcher, tier.Runtime, tier.Model)
}
