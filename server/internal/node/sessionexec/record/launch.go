package record

import (
	"cmp"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record/recordwire"
	"github.com/nwverse/persona/server/internal/proto"
)

// launchFields is what the session was started with. Only this file changes a field of it.
type launchFields struct {
	launcher         string
	cwd              string
	configDir        string
	startedAt        time.Time
	startOpID        string
	creationID       string
	incarnation      string
	todoCreationID   string
	externalResume   bool
	launchTranscript string
	engineRuntime    string
	codexStartTier   string
	startTitle       string
	inheritedTitle   string
	skipLiveReplies  bool
	mcpPolicy        *recordwire.MCPPolicy
}

// clone returns f with its own copy of everything it points to.
func (f launchFields) clone() launchFields {
	f.mcpPolicy = CloneDeep(f.mcpPolicy)
	return f
}

func decodeLaunch(w wireRow) launchFields {
	return launchFields{
		launcher:         w.Launcher,
		cwd:              w.Cwd,
		configDir:        w.ConfigDir,
		startedAt:        w.StartedAt,
		startOpID:        w.StartOpID,
		creationID:       w.CreationID,
		incarnation:      w.Incarnation,
		todoCreationID:   w.TodoCreationID,
		externalResume:   w.ExternalResume,
		launchTranscript: w.LaunchTranscript,
		engineRuntime:    w.EngineRuntime,
		codexStartTier:   w.CodexStartTier,
		startTitle:       w.StartTitle,
		inheritedTitle:   w.InheritedTitle,
		skipLiveReplies:  w.SkipLiveReplies,
		mcpPolicy:        w.MCPPolicy,
	}
}

func (f launchFields) encode(w *wireRow) {
	w.Launcher = f.launcher
	w.Cwd = f.cwd
	w.ConfigDir = f.configDir
	w.StartedAt = f.startedAt
	w.StartOpID = f.startOpID
	w.CreationID = f.creationID
	w.Incarnation = f.incarnation
	w.TodoCreationID = f.todoCreationID
	w.ExternalResume = f.externalResume
	w.LaunchTranscript = f.launchTranscript
	w.EngineRuntime = f.engineRuntime
	w.CodexStartTier = f.codexStartTier
	w.StartTitle = f.startTitle
	w.InheritedTitle = f.inheritedTitle
	w.SkipLiveReplies = f.skipLiveReplies
	w.MCPPolicy = f.mcpPolicy
}

func launchedAt(launcher, cwd string, at time.Time) launchFields {
	return launchFields{launcher: launcher, cwd: cwd, startedAt: at}
}

// fill completes a launcher and a directory the record lacks.
func (f *launchFields) fill(launcher, cwd string) bool {
	return cmp.Or(setIf(&f.launcher, launcher, f.launcher == ""), setIf(&f.cwd, cwd, f.cwd == ""))
}

// fillStart is fill for a consumed start token: now stands in for a start time the record lacks.
func (f *launchFields) fillStart(launcher, cwd string, now time.Time) bool {
	return cmp.Or(f.fill(launcher, cwd), f.stampStart(now))
}

func (f *launchFields) stampStart(now time.Time) bool {
	return setIf(&f.startedAt, now, f.startedAt.IsZero())
}

// runOn records the launcher and directory the conversation runs with.
func (f *launchFields) runOn(launcher, cwd string) { f.launcher, f.cwd = launcher, cwd }

func (f *launchFields) setLauncher(launcher string, may bool) bool {
	return setIf(&f.launcher, launcher, may)
}

func (f *launchFields) setCwd(cwd string, may bool) bool { return setIf(&f.cwd, cwd, may) }

func (f *launchFields) setConfigDir(dir string) bool { return setIf(&f.configDir, dir, true) }

// keep takes over from prev, the record a start or a switch replaces, what f leaves open.
func (f *launchFields) keep(prev launchFields) {
	f.cwd, f.launcher = cmp.Or(f.cwd, prev.cwd), cmp.Or(f.launcher, prev.launcher)
	f.inheritedTitle = cmp.Or(f.inheritedTitle, prev.inheritedTitle)
	f.startOpID = cmp.Or(f.startOpID, prev.startOpID)
	if f.startedAt.IsZero() {
		f.startedAt = prev.startedAt
	}
	if f.mcpPolicy == nil {
		f.mcpPolicy = recordwire.CloneMCPPolicy(prev.mcpPolicy)
	}
}

// keepExisting is what a whole new record never takes from old, the one it replaces.
func (f *launchFields) keepExisting(old launchFields) {
	f.externalResume = old.externalResume
	f.launchTranscript = cmp.Or(old.launchTranscript, f.launchTranscript)
	if old.creationID != "" {
		f.creationID, f.incarnation = old.creationID, old.incarnation
	}
	f.todoCreationID = cmp.Or(old.todoCreationID, f.todoCreationID)
}

// keepLoaded completes f with the hub's copy of the record.
func (f *launchFields) keepLoaded(stored launchFields) {
	f.launchTranscript = cmp.Or(f.launchTranscript, stored.launchTranscript)
	f.todoCreationID = cmp.Or(f.todoCreationID, stored.todoCreationID)
}

// resumeFrom keeps, for a resume, the start time and the space of the record as it is now.
func (f *launchFields) resumeFrom(prev launchFields) {
	if !prev.startedAt.IsZero() {
		// A branch (fork.go) has no start time and starts now, so an empty previous time keeps the new time.
		f.startedAt = prev.startedAt
	}
	f.cwd = KeepSpaceCwd(prev.cwd, f.cwd)
}

// KeepSpaceCwd keeps a session record's folder inside its space when a resume names a directory outside that space (#12216).
func KeepSpaceCwd(prevCwd, cwd string) string {
	if space := identity.SpaceAt(prevCwd); space != "" && identity.SpaceAt(cwd) != space {
		return prevCwd
	}
	return cwd
}

// inheritCleared keeps the title and the live replies choice of the conversation Clear Context replaces.
func (f *launchFields) inheritCleared(title string, old launchFields) {
	f.inheritedTitle, f.skipLiveReplies = title, f.skipLiveReplies || old.skipLiveReplies
}

// takeSwitch takes what a launcher switch owns of from.
func (f *launchFields) takeSwitch(from launchFields) {
	f.launcher, f.cwd, f.startedAt, f.engineRuntime = from.launcher, from.cwd, from.startedAt, from.engineRuntime
	f.mcpPolicy = recordwire.CloneMCPPolicy(from.mcpPolicy)
}

// restore puts back what a failed switch wrote over; an empty value of r keeps the record's.
func (f *launchFields) restore(r *LaunchRestore) {
	f.launcher, f.cwd = cmp.Or(r.launcher, f.launcher), cmp.Or(r.cwd, f.cwd)
	if !r.startedAt.IsZero() {
		f.startedAt = r.startedAt
	}
	f.engineRuntime = r.engineRuntime
	if r.mcpPolicy != nil {
		f.mcpPolicy = recordwire.CloneMCPPolicy(r.mcpPolicy)
	}
}

func reservedLaunch(r recordwire.Reservation, at time.Time, policy recordwire.MCPPolicy) launchFields {
	f := launchedAt(r.Launcher, r.Cwd, at)
	f.mcpPolicy = &policy
	return f
}

func acceptedLaunch(engine, transcript string, at time.Time) launchFields {
	return launchFields{startedAt: at, engineRuntime: engine, launchTranscript: transcript}
}

func claudeLaunch(launcher, cwd string, e recordwire.TerminalExecution, c recordwire.ClaudeStart, external bool, at time.Time) launchFields {
	f := launchedAt(launcher, cwd, at)
	f.configDir, f.mcpPolicy = e.ConfigDir, recordwire.CloneMCPPolicy(c.Policy)
	f.externalResume, f.skipLiveReplies = external, c.SkipLiveReplies
	return f
}

func codexLaunch(launcher, cwd, tier string, began time.Time) launchFields {
	f := launchedAt(launcher, cwd, began.UTC())
	f.codexStartTier = tier
	return f
}

func titledLaunch(launcher, cwd, title string, at time.Time) launchFields {
	f := launchedAt(launcher, cwd, at)
	f.startTitle = title
	return f
}

// resumedLaunch is a start the host found by itself: external says Persona resumed a session the user had started.
func resumedLaunch(launcher, cwd string, external bool, at time.Time) launchFields {
	f := launchedAt(launcher, cwd, at)
	f.externalResume = external
	return f
}

func visitorLaunch(launcher, cwd, engine string, began time.Time) launchFields {
	f := launchedAt(launcher, cwd, began)
	f.engineRuntime = engine
	return f
}

func forkedLaunch(launcher, cwd, config string, policy *recordwire.MCPPolicy, at time.Time) launchFields {
	f := launchedAt(launcher, cwd, at)
	f.configDir, f.mcpPolicy = config, policy
	return f
}

// name keeps the first transcript a runtime names.
func (f *launchFields) name(transcript string) bool {
	return setIf(&f.launchTranscript, transcript, f.launchTranscript == "")
}

// identify keeps the first op_id of a start.
func (f *launchFields) identify(opID string) bool {
	return setIf(&f.startOpID, opID, f.startOpID == "")
}

// IdentifyStart keeps the first op_id of a start, so start.status finds it after a node restart (#10674).
func (s *Store) IdentifyStart(started *proto.Session, current func(string) string, opID string) {
	if started == nil || started.SessionID == "" {
		return
	}
	panes.WriteCurrent(started.SessionID, current, func(id string) {
		s.updateOrCreate(id, startedRow(started), func(v *row) bool { return v.launch.identify(opID) })
	})
}

// ConfirmCreation records a sharing receipt, when it is whole, and the first to-do in one write. A receipt other than the
// recorded one changes nothing: agreed is false. shown is the creation id to list, sent whether there was a way to send it.
func (s *Store) ConfirmCreation(started *proto.Session, current func(string) string, creation, incarnation, todo string) (shown string, sent, agreed bool) {
	if creation == "" || incarnation == "" {
		creation, incarnation = "", ""
	}
	shown = cmp.Or(todo, LegacyTodoCreationID(creation))
	panes.WriteCurrent(started.SessionID, current, func(id string) {
		agreed = true
		s.updateOrCreate(id, startedRow(started), func(v *row) bool {
			f := &v.launch
			if creation != "" {
				if agreed = f.creationID == "" || f.creationID == creation && f.incarnation == incarnation; !agreed {
					return false
				}
				f.creationID, f.incarnation = creation, incarnation
			}
			f.todoCreationID = cmp.Or(f.todoCreationID, todo)
			shown, sent = cmp.Or(f.todoCreationID, LegacyTodoCreationID(f.creationID)), s.persist != nil
			return true
		})
	})
	return shown, sent, agreed
}

// FollowRename has a title carried over by Clear Context follow a rename the Agent took; one that has none gets none.
func (s *Store) FollowRename(id, title string) {
	s.update(id, func(v *row) bool { return setIf(&v.launch.inheritedTitle, title, v.launch.inheritedTitle != "") })
}

// ReuseCodexDirectory fills an empty Codex assistant directory only while the
// row still carries the identity the offline evidence was gathered for. The
// manager pointer is compared by identity, so a new pointer holding the same
// text still counts as a manager change; the three creation/incarnation ids
// must match as well. Any conflict leaves the row untouched and returns "".
// A directory already equal to cwd is returned without a write.
func (s *Store) ReuseCodexDirectory(id, cwd, creation, incarnation, todo string, manager *string, current func() *string) (resolved string) {
	s.update(id, func(v *row) bool {
		f := &v.launch
		if current() != manager || !v.canRestoreCodexAssistant() ||
			f.creationID != creation || f.incarnation != incarnation || f.todoCreationID != todo {
			return false
		}
		if f.cwd != "" {
			if f.cwd == cwd {
				resolved = cwd
			}
			return false
		}
		f.cwd = cwd
		resolved = cwd
		return true
	})
	return resolved
}
