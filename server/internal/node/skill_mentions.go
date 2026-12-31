package node

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/node/localext"
)

type skillCatalogRequest struct {
	Owner     string `json:"skill_owner"`
	Machine   string `json:"machine_id"`
	SessionID string `json:"session_id"`
	Cwd       string `json:"cwd"`
	Launcher  string `json:"launcher"`
	ConfigDir string `json:"config_dir"`
	Scope     string `json:"-"` // additional node-derived ordinary session identity
	readOnly  bool   // inspection discovers the files already on disk
}

type skillOwnerKey struct{}

// launcherSkills is the source that discovers the skills of an assistant launcher's execution environment.
type launcherSkills interface {
	discoverSkills(ctx context.Context, in *skillCatalogRequest) ([]assistantskills.Entry, bool, error)
}

func withSkillOwner(ctx context.Context, owner string) context.Context {
	return context.WithValue(ctx, skillOwnerKey{}, owner)
}

// skillCatalog uses the same launcher/profile selection as admitAssistant. The manager supplies cwd,
// not a request's arbitrary filesystem path. External runtimes need their own inventory contract.
func (n *Node) skillCatalog(ctx context.Context, in skillCatalogRequest) (assistantskills.Catalog, error) {
	out := assistantskills.Catalog{Version: 1, Skills: []assistantskills.Entry{}}
	if in.Owner == "" || in.Cwd == "" || !filepath.IsAbs(in.Cwd) {
		return out, errors.New("skill catalog requires an assistant execution environment")
	}
	if isGuest, _, _, _, _ := n.guestSessionInfo(in.SessionID, in.Cwd); isGuest {
		return out, errors.New("skill selection is unavailable for this runtime")
	}
	var (
		entries []assistantskills.Entry
		err     error
	)
	if agyLauncher, isRuntime, rerr := n.agySkillRuntime(in); isRuntime {
		if rerr != nil {
			return out, rerr
		}
		if in.ConfigDir != "" {
			return out, errors.New(assistantwire.ConfigDirClaudeOnly)
		}
		in.Launcher = agyLauncher
		entries, _, err = agyCLI{plainCLI{n}}.discoverSkills(ctx, &in)
	} else {
		if in.Launcher == "" && in.SessionID != "" && n.state != nil {
			if st, ok := n.state.Get(in.SessionID); ok && st.Launcher() != "" &&
				n.assistantRuntime(st.Launcher()) == nil && n.runtimeOf(st.Launcher()) == nil {
				if m, ok := n.managed.Launcher(st.Launcher()); !ok || m.AgentType() != agyAgent {
					in.Launcher = st.Launcher()
				}
			}
		}
		if in.Launcher == "" {
			in.Launcher = "claude"
		}
		agent, agentErr := n.assistantAgent(ctx, in.Launcher)
		if agentErr != nil {
			return out, agentErr
		}
		provider, ok := n.cli(agent).(launcherSkills)
		if !ok {
			err = errors.New("skill selection is unavailable for this runtime")
		} else {
			entries, out.Complete, err = provider.discoverSkills(ctx, &in)
		}
	}
	if err != nil {
		return out, err
	}
	// The empty fifth word keeps a CLI conversation's scope, and so each skill's id, what an older node gave: a skill
	// picked from its catalog still resolves here.
	identity := []string{in.Owner, in.Machine, in.Cwd, in.Launcher, "", in.ConfigDir,
		n.catalogFingerprint(in.Launcher)}
	if in.Scope != "" {
		identity = append(identity, in.Scope)
	}
	scope, _ := json.Marshal(identity)
	out.Skills = assistantskills.Bind(string(scope), entries)
	return out, nil
}

// claudeLinuxManagedSettings and claudeLinuxManagedSettingsDirs are claudeManagedSettings and claudeManagedSettingsDirs
// on Linux and WSL.
var (
	claudeLinuxManagedSettings     = []string{"/etc/claude-code/managed-settings.json"}
	claudeLinuxManagedSettingsDirs = []string{"/etc/claude-code/managed-settings.d"}
)

// readClaudeManagedSettings reads the administrator's settings files for Claude Code on every system, each system's in
// the order Claude Code merges them: managed-settings.json, then the *.json files in managed-settings.d alphabetically,
// hidden ones left out. A missing file or directory holds no policy; one that cannot be read, or holds no JSON object, is
// an error. The pure merge/read core lives in node/localext; the root owns the platform path variables and their tests.
func readClaudeManagedSettings() ([]map[string]any, error) {
	return localext.ReadClaudeManagedSettings(claudeManagedSettings, claudeManagedSettingsDirs,
		claudeLinuxManagedSettings, claudeLinuxManagedSettingsDirs, os.Getenv("ProgramFiles"), readSettingsFile)
}

func (c claudeCLI) discoverSkills(ctx context.Context, in *skillCatalogRequest) ([]assistantskills.Entry, bool, error) {
	n := c.n
	var err error
	in.ConfigDir, err = n.assistantProfileSelection(ctx, in.SessionID, in.Launcher, in.ConfigDir, in.SessionID != "")
	if err != nil {
		return nil, false, err
	}
	profile := n.assistantConfigDir(in.Launcher, in.ConfigDir)
	if profile == "" {
		profile = filepath.Join(n.home, ".claude")
	}
	roots := []assistantskills.Root{{Path: filepath.Join(profile, "skills"), Source: "user"}}
	for dir, depth := filepath.Clean(in.Cwd), 0; depth < 64; depth++ {
		rel, _ := filepath.Rel(in.Cwd, dir)
		roots = append(roots, assistantskills.Root{Path: filepath.Join(dir, ".claude", "skills"), Source: "project · " + rel})
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	// Bounded local roots, not a claim to enumerate bundled, remote or plugin-only commands.
	entries, err := assistantskills.LocalCatalog(roots)
	if err != nil {
		return nil, false, err
	}
	var own map[string]any
	if settings := n.launcherOwnSettings(ctx, in.Launcher); settings != "" {
		own, err = readLauncherSettings(settings, in.Cwd, n.home)
		if err != nil {
			return nil, false, errors.New("cannot establish the launcher's skill settings")
		}
	}
	// The user's skill switches a private profile carries (assistant_user_setup.go) come before the launcher's.
	entries, err = localext.VisibleClaudeSkills(entries, profile, in.Cwd, readSettingsFile, readClaudeManagedSettings, map[string]any{"skillOverrides": n.userSkillsOff(profile, in.Cwd)}, own)
	return entries, false, err
}

func (n *Node) selectedSkills(ctx context.Context, id, cwd, launcher, text string, execution modelExecution) ([]assistantskills.Entry, error) {
	refs, err := assistantskills.References(text)
	if err != nil {
		return nil, skillSelectionError(err)
	}
	if len(refs) == 0 {
		return nil, nil
	}
	owner, _ := ctx.Value(skillOwnerKey{}).(string)
	n.mu.Lock()
	machine := n.machineID
	n.mu.Unlock()
	catalog, err := n.skillCatalog(ctx, skillCatalogRequest{Owner: owner, Machine: machine, SessionID: id, Cwd: cwd,
		Launcher: launcher, ConfigDir: execution.ConfigDir})
	if err != nil {
		return nil, skillSelectionError(err)
	}
	selected, err := assistantskills.Resolve(text, catalog.Skills)
	if err != nil {
		return nil, skillSelectionError(err)
	}
	return selected, nil
}

func skillSelectionError(err error) error {
	return refusal("skill_unavailable", err.Error(), nil)
}

type skillsListParams struct {
	Cwd string `json:"cwd"`
}

func (n *Node) skillsList(ctx context.Context, params json.RawMessage) (any, error) {
	var p skillsListParams
	if len(params) > 0 {
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
	}
	var catalog struct {
		skillCatalogRequest
		Catalog bool `json:"catalog"`
	}
	if err := json.Unmarshal(params, &catalog); err != nil {
		return nil, err
	}
	if catalog.Catalog {
		return n.skillCatalog(ctx, catalog.skillCatalogRequest)
	}
	cwd := p.Cwd
	if cwd == "" {
		cwd = n.assistantDirOf(".persona/assistant")
		key := assistantPrepareDir(cwd)
		n.mu.Lock()
		// Older callers omit cwd; keep discovery for a sole non-default assistant.
		if _, prepared := n.assistantPrepared[key]; !prepared && len(n.assistantPrepared) == 1 {
			for dir := range n.assistantPrepared {
				cwd = dir
			}
		}
		n.mu.Unlock()
	}
	return map[string]any{"skills": assistantskills.List(assistantskills.UserDir(), n.skillSelection(cwd))}, nil
}

func init() {
	nodeRequest("skills.import", (*Node).importSkill)
	nodeRequest("skills.list", (*Node).skillsList)
}
