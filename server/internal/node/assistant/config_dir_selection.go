package assistant

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/proto"
)

// ProfileDeps is the node state and helper surface config-dir resolution
// reads and mutates: managed launchers, transcripts and the node lock.
type ProfileDeps interface {
	Home() string
	Dir() string
	SessionScopeClaude() (string, bool)
	ManagedLauncher(name string) (proto.ManagedLauncher, bool)
	GatewayManaged(name string) bool
	ReadyLocalLauncher(ctx context.Context, name string) error
	ReadySessionLauncher(ctx context.Context, id string) error
	ProviderEnv(l proto.ManagedLauncher, model, effort string, mainConversation bool) map[string]string
	LauncherProfileEnv(ctx context.Context, launcher string) (map[string]string, error)
	KeptProbeShell(ctx context.Context, launcher string) (map[string]string, error)
	ClaudeStartDir() (string, bool)
	StateConfigDir(id string) string
	NodeLock()
	NodeUnlock()
	SessionProcess(id string) *Process
	HasRunningSubagent(id string) bool
	TranscriptPath(id string) string
	AssistantConfigPath(selected string) string
	AssistantProfilesRoot() string
	PrivateProfile(profile string) bool
	ManagedCatalog(owner string) (proto.ManagedLauncher, bool)
	SignedInResume(ctx context.Context, id, launcher, selected string) string
	IsOtherShellLauncherProfile(ctx context.Context, id, launcher, selected string, probeFunctions func() bool) bool
	IsClaudeTranscript(path, id string) bool
	SameScopePath(a, b string) bool
	FileExists(p string) bool
	RefusalProfileSwitch(ctx context.Context) error
	ReadFirstEntrypoint() EntrypointReader
	FirstEntrypointReach() int64
}

// AssistantProfileSelection resolves the config dir a conversation should use
// for an ask on launcher, normalizing legacy/default/absolute values.
func AssistantProfileSelection(d ProfileDeps, ctx context.Context, id, launcher, asked string, resume bool) (string, error) {
	normalize := func(dir string) (string, error) {
		if dir == "legacy" {
			var err error
			dir, err = LegacyAssistantProfile(d, ctx, launcher)
			if err != nil {
				return "", err
			}
		}
		if dir == "default" {
			return dir, nil
		}
		dir = proto.ExpandHome(dir, d.Home())
		if !filepath.IsAbs(dir) {
			return "", errors.New("config_dir must be absolute, start with ~/, or be default or legacy")
		}
		return filepath.Clean(dir), nil
	}
	if scope, scoped := d.SessionScopeClaude(); scoped {
		if asked == "legacy" {
			var err error
			asked, err = LegacyAssistantProfile(d, ctx, launcher) // the dedicated node's own existing profile
			if err != nil {
				return "", err
			}
		}
		if asked != "" && asked != scope {
			return "", errors.New("config_dir must stay in the node's session scope")
		}
		return scope, nil
	}
	itself := resume && ClaudeItself(d, id, launcher) // the Agent SDK started it: no launcher's profile applies
	// The launcher's own profile when it sets one (a wrapper), normalized; "" when any profile goes.
	ownProfile := func() (string, error) {
		if _, managed := d.ManagedLauncher(launcher); managed || itself {
			return "", nil
		}
		own, err := AssistantLauncherProfile(d, ctx, launcher)
		if err != nil {
			return "", err
		}
		if own != "" {
			return normalize(own)
		}
		return "", nil
	}
	selected := ""
	held := false // a live process has the conversation: runs it on this launcher, or works in it (signedInResume)
	if resume {
		if err := d.ReadySessionLauncher(ctx, id); err != nil {
			return "", err
		}
		selected = d.StateConfigDir(id)
		d.NodeLock()
		p := d.SessionProcess(id)
		d.NodeUnlock()
		running := false
		if p != nil {
			subagentBusy := p.start.Agent == "claude" && p.Alive() && d.HasRunningSubagent(id)
			p.mu.Lock()
			if selected == "" {
				selected = p.model.ConfigDir
			}
			running = p.Alive() && p.start.Launcher == launcher && SameAssistantProfile(p.model.ConfigDir, selected, d.SameScopePath)
			held = nodekit.AssistantProfileHeld(running, p.Alive(), p.workingLocked(), p.releaseCompaction, subagentBusy)
			p.mu.Unlock()
		}
		// When one id has several copies, the newest is the conversation (transcriptPath).
		// A recorded profile holding no copy (a launcher switch) would make Claude answer
		// "No conversation found": resume where the newest copy is. One holding only an
		// older copy (a rollback continued the conversation elsewhere) would resume from
		// the old point and drop the later turns, so it moves too, unless:
		//   - a live process of the conversation runs in it: the next message goes to
		//     that process, and the record keeps naming the profile it writes to;
		//   - the launcher sets its own profile and would refuse the newest copy's: an
		//     older copy in that profile resumes, whichever profile was recorded, as a
		//     conflict would refuse every message. With no copy there, nothing this
		//     launcher can open holds the conversation and the conflict stays.
		// A profile whose copy is the newest, its projects/ shared through a symlink
		// included, keeps the conversation. Copies with the same modification time are
		// a tie the recorded profile keeps.
		if path := d.TranscriptPath(id); path != "" {
			project := filepath.Dir(path)
			projects := filepath.Dir(project)
			mine := filepath.Join(d.AssistantConfigPath(selected), "projects", filepath.Base(project), filepath.Base(path))
			copied := selected != "" && d.FileExists(mine)
			if filepath.Base(projects) == "projects" && (!copied || !running && !HoldsNewestCopy(mine, path)) {
				newest := filepath.Dir(projects)
				// The pre-change resolution keeps the conversation when its
				// projects/ holds the transcript by real path. The path found
				// need not name it: ~/.claude/projects (or ~/.claude) may be
				// a symlink to a wrapper's profile, which is the one in use.
				legacy, err := LegacyAssistantProfile(d, ctx, launcher)
				if err != nil {
					return "", err
				}
				if d.SameScopePath(projects, filepath.Join(d.AssistantConfigPath(legacy), "projects")) {
					newest = legacy
				} else if d.SameScopePath(newest, filepath.Join(d.Home(), ".claude")) {
					// Preserve the old unset-profile global config.
					newest = "default"
				}
				own, err := ownProfile()
				if err != nil {
					return "", err
				}
				selected = newest
				if to, err := normalize(newest); own != "" && (err != nil || !SameAssistantProfile(to, own, d.SameScopePath)) &&
					d.FileExists(filepath.Join(d.AssistantConfigPath(own), "projects", filepath.Base(project), filepath.Base(path))) {
					// The wrapper's own profile holds an older copy: the only one it can resume. With no copy
					// there, every copy is where the wrapper cannot go, and the conflict below says so (#4310).
					selected = own
				}
			}
		}
		if selected == "" {
			var err error
			selected, err = LegacyAssistantProfile(d, ctx, launcher)
			if err != nil {
				return "", err
			}
		}
	} else if asked != "" {
		selected = asked
	} else {
		var err error
		selected, err = AssistantLauncherProfile(d, ctx, launcher)
		if err != nil {
			return "", err
		}
		if selected == "" {
			root := d.Dir()
			if root == "" {
				root = identity.DataDir(d.Home())
			}
			selected = filepath.Join(root, "profiles", launcher)
		}
	}
	selected, err := normalize(selected)
	if err != nil {
		return "", err
	}
	// Another non-managed shell launcher's private or external profile this one is signed out of: resume where it is
	// signed in (#11694). Not for a start that names this very profile (a spawn after the send resolved it), nor for a
	// launcher with a profile of its own.
	if resume && !itself && !held {
		if pinned, err := normalize(asked); asked == "" || err == nil && !SameAssistantProfile(pinned, selected, d.SameScopePath) {
			if own, err := ownProfile(); err == nil && own == "" {
				selected = d.SignedInResume(ctx, id, launcher, selected)
			}
		}
	}
	if resume {
		profile := d.AssistantConfigPath(selected)
		owner := filepath.Base(profile)
		// A managed connection's private profile is not another launcher's sign-in. Refuse before stopping the old
		// process or delivering input, including a provider-only model -- except when both the profile owner and the
		// target launcher are managed API-key Claude gateways whose credentials travel purely in providerEnv and do not
		// rely on OAuth sign-in state in the profile directory. Reusing the transcript's configDir then lets
		// `claude --resume` continue the full conversation across same-protocol managed channels with zero compaction
		// or handoff while `personad launch` injects only the target channel's base URL and key in memory.
		// When the owning launcher was deleted from the managed catalog, keep isolating any profile holding OAuth
		// sign-in state on disk while allowing API-key transcripts to resume on the newly selected launcher.
		if owner != launcher && d.PrivateProfile(profile) && d.SameScopePath(profile, filepath.Join(d.AssistantProfilesRoot(), owner)) {
			if l, managed := d.ManagedCatalog(owner); managed && !l.Local {
				if !CanResumeAcrossManagedClaudeProfile(d, owner, launcher, profile) {
					return "", d.RefusalProfileSwitch(ctx)
				}
			} else if ProfileHasOAuthLogin(profile, d.FileExists) {
				return "", d.RefusalProfileSwitch(ctx)
			}
		}
	}
	if resume && asked != "" {
		explicit, err := normalize(asked)
		if err != nil {
			return "", err
		}
		if !SameAssistantProfile(selected, explicit, d.SameScopePath) {
			return "", errors.New("config_dir cannot move an existing conversation; start a new conversation instead")
		}
	}
	// A wrapper can override a prefix assignment. Refuse a conflicting wrapper
	// rather than claim to resume one profile while actually opening another.
	own, err := ownProfile()
	if err != nil {
		return "", err
	}
	if own != "" && !SameAssistantProfile(selected, own, d.SameScopePath) {
		return "", errors.New("config_dir conflicts with the launcher's own profile; restore that profile or use a compatible launcher")
	}
	return selected, nil
}

// AssistantAuthProfile resolves the Claude profile claude.auth_status checks
// without creating directories or mutating state.
func AssistantAuthProfile(d ProfileDeps, ctx context.Context, launcher, conversation, asked string) (string, bool, error) {
	normalize := func(dir string) (string, error) {
		if dir == "legacy" {
			var err error
			dir, err = LegacyAssistantProfile(d, ctx, launcher)
			if err != nil {
				return "", err
			}
		}
		if dir == "default" {
			return dir, nil
		}
		dir = proto.ExpandHome(dir, d.Home())
		if !filepath.IsAbs(dir) {
			return "", errors.New("config_dir must be absolute, start with ~/, or be default or legacy")
		}
		return filepath.Clean(dir), nil
	}
	if scope, scoped := d.SessionScopeClaude(); scoped {
		if asked == "" || asked == "legacy" {
			return scope, false, nil
		}
		dir, err := normalize(asked)
		if err != nil {
			return "", false, err
		}
		if dir == "default" || !d.SameScopePath(dir, scope) {
			return "", false, errors.New("config_dir must stay in the node's session scope")
		}
		return scope, false, nil
	}
	itself := conversation != "" && ClaudeItself(d, conversation, launcher)
	own := ""
	if _, managed := d.ManagedLauncher(launcher); !managed && !itself {
		raw, err := AssistantLauncherProfile(d, ctx, launcher)
		if err != nil {
			return "", false, err
		}
		if raw != "" {
			var err error
			own, err = normalize(raw)
			if err != nil {
				return "", false, err
			}
		}
	}
	newProfile := func() (string, error) {
		sel := asked
		if sel == "" {
			if own != "" {
				return own, nil
			}
			var err error
			sel, err = AssistantLauncherProfile(d, ctx, launcher)
			if err != nil {
				return "", err
			}
			if sel == "" {
				sel = filepath.Join(d.AssistantProfilesRoot(), launcher)
			}
		}
		sel, err := normalize(sel)
		if err != nil {
			return "", err
		}
		if own != "" && !SameAssistantProfile(sel, own, d.SameScopePath) {
			return "", errors.New("config_dir conflicts with the launcher's own profile; restore that profile or use a compatible launcher")
		}
		return sel, nil
	}
	if own != "" {
		sel, err := newProfile()
		return sel, false, err
	}
	selected := ""
	if conversation != "" {
		selected = d.StateConfigDir(conversation)
		d.NodeLock()
		p := d.SessionProcess(conversation)
		d.NodeUnlock()
		running := false
		if p != nil {
			p.mu.Lock()
			if selected == "" {
				selected = p.model.ConfigDir
			}
			running = p.Alive() && p.start.Launcher == launcher && SameAssistantProfile(p.model.ConfigDir, selected, d.SameScopePath)
			p.mu.Unlock()
		}
		if path := d.TranscriptPath(conversation); path != "" && d.IsClaudeTranscript(path, conversation) {
			project := filepath.Dir(path)
			projects := filepath.Dir(project)
			mine := filepath.Join(d.AssistantConfigPath(selected), "projects", filepath.Base(project), filepath.Base(path))
			copied := selected != "" && d.FileExists(mine)
			if filepath.Base(projects) == "projects" && (!copied || !running && !HoldsNewestCopy(mine, path)) {
				newest := filepath.Dir(projects)
				st, lerr := os.Lstat(projects)
				if !d.PrivateProfile(newest) || (lerr == nil && st.Mode()&os.ModeSymlink != 0) {
					legacy, err := LegacyAssistantProfile(d, ctx, launcher)
					if err != nil {
						return "", false, err
					}
					if d.SameScopePath(projects, filepath.Join(d.AssistantConfigPath(legacy), "projects")) {
						newest = legacy
					} else if d.SameScopePath(newest, filepath.Join(d.Home(), ".claude")) {
						newest = "default"
					}
				}
				selected = newest
			}
		}
	}
	if selected == "" {
		sel, err := newProfile()
		return sel, false, err
	}
	selected, err := normalize(selected)
	if err != nil {
		return "", false, err
	}
	if selected != "default" {
		profile := d.AssistantConfigPath(selected)
		owner := filepath.Base(profile)
		if owner != launcher && d.PrivateProfile(profile) && d.SameScopePath(profile, filepath.Join(d.AssistantProfilesRoot(), owner)) {
			sel, err := newProfile()
			return sel, false, err
		}
		if !d.GatewayManaged(launcher) && d.IsOtherShellLauncherProfile(ctx, conversation, launcher, selected, nil) {
			sel, err := newProfile()
			return sel, false, err
		}
	}
	return selected, itself, nil
}

// AssistantLauncherProfile resolves the CLAUDE_CONFIG_DIR a launcher itself
// sets, as seen from its managed provider env or the probe.
func AssistantLauncherProfile(d ProfileDeps, ctx context.Context, launcher string) (string, error) {
	if proto.IsExternalLauncher(launcher) {
		return "", nil // the adapter owns startup; no local shell launcher runs
	}
	if err := d.ReadyLocalLauncher(ctx, launcher); err != nil {
		return "", err
	}
	var env map[string]string
	if l, managed := d.ManagedLauncher(launcher); managed {
		env = d.ProviderEnv(l, "", "", true)
	} else {
		var err error
		env, err = d.LauncherProfileEnv(ctx, launcher)
		if err != nil {
			return "", nodekit.PreparationFailed(err) // a probe that ran out of time: nothing was spawned or written
		}
	}
	if dir, set := env["CLAUDE_CONFIG_DIR"]; set {
		if launcher == "claude" {
			if start, ok := d.ClaudeStartDir(); ok && proto.ExpandHome(start, d.Home()) == dir {
				return "", nil // the probe's machine assignment is not a launcher-owned profile
			}
		}
		if dir == "" {
			return "default", nil
		}
		return dir, nil
	}
	return "", nil
}

// LegacyAssistantProfile resolves the pre-change profile for an unrecorded
// session or an explicit "legacy" request.
func LegacyAssistantProfile(d ProfileDeps, ctx context.Context, launcher string) (string, error) {
	if own, err := AssistantLauncherProfile(d, ctx, launcher); err != nil || own != "" {
		return own, err
	}
	if launcher == "claude" {
		if start, ok := d.ClaudeStartDir(); ok && start != "" {
			return proto.ExpandHome(start, d.Home()), nil
		}
	}
	// Neither names one: the login shell's, as this start's launcher probe saw it, else the kept shell probe's.
	var started map[string]string
	if _, managed := d.ManagedLauncher(launcher); !managed && !proto.IsExternalLauncher(launcher) {
		started, _ = d.KeptProbeShell(ctx, launcher) // the probe assistantLauncherProfile just read; on a failure no Shell
	}
	dir, err := nodekit.LegacyShellConfigDir(ctx, started, func(ctx context.Context) (map[string]string, error) {
		return d.KeptProbeShell(ctx, "")
	}, os.Getenv("CLAUDE_CONFIG_DIR"))
	if err != nil {
		return "", err
	}
	if dir == "" {
		return "default", nil
	}
	return proto.ExpandHome(dir, d.Home()), nil
}

// ClaudeItself reports whether conversation id, resumed on launcher, runs
// Claude Code's executable itself rather than a launcher alias or function.
func ClaudeItself(d ProfileDeps, id, launcher string) bool {
	if id == "" || launcher != "claude" {
		return false
	}
	if _, scoped := d.SessionScopeClaude(); scoped {
		return false
	}
	if _, managed := d.ManagedLauncher(launcher); managed {
		return false
	}
	return StartedOnAgentSDK(d.TranscriptPath(id), d.ReadFirstEntrypoint(), d.FirstEntrypointReach())
}

// CanResumeAcrossManagedClaudeProfile reports whether target launcher may
// resume a conversation whose transcript lives in owner's private profile.
func CanResumeAcrossManagedClaudeProfile(d ProfileDeps, owner, launcher, profile string) bool {
	target, ok := d.ManagedLauncher(launcher)
	if !ok || target.Withheld || !IsManagedAPIKeyClaude(target, d.ProviderEnv) {
		return false
	}
	if ownerFull, ok := d.ManagedLauncher(owner); ok && !ownerFull.Withheld {
		return IsManagedAPIKeyClaude(ownerFull, d.ProviderEnv) && !ProfileHasOAuthLogin(profile, d.FileExists)
	}
	ownerCat, ok := d.ManagedCatalog(owner)
	if !ok || ownerCat.AgentType() != "claude" || !ownerCat.MessagesBase() || strings.TrimSpace(ownerCat.BaseURL) == "" {
		return false
	}
	return !ProfileHasOAuthLogin(profile, d.FileExists)
}
