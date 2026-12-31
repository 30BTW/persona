package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

// Test-only credential name sets mirrored from
// node/machineops/local/machinefile/sensitive.go. The execution-domain guard
// forbids this package importing that node subtree, so the small subset the
// migrated workspace tests exercise is kept local.
var (
	a2KeyNames = map[string]bool{
		"id_rsa": true, "id_dsa": true, "id_ecdsa": true, "id_ed25519": true,
		"id_ecdsa_sk": true, "id_ed25519_sk": true,
	}
	a2SecretHomeDirs = []string{
		".ssh", ".gnupg", ".aws", ".azure", ".kube", ".docker", ".password-store",
		"Library/Keychains", ".local/share/keyrings", ".config/gcloud", ".config/gh",
	}
	a2SecretHomeFiles = []string{
		".netrc", ".git-credentials", ".npmrc", ".pypirc", ".pgpass",
		".claude/.credentials.json", ".codex/auth.json", ".claude.json",
		".claude-custom-oauth.json",
		".gemini/antigravity-cli/antigravity-oauth-token",
	}
)

// a2Host is the node path/settings policy double for the workspace tests
// migrated from the node root package (A2). It embeds the default testHost for
// the Host methods the preparation paths do not call, and supplies the
// ManagedPathHost/WorkspacePathHost/SpaceLaunchHost capabilities with the
// node's home-spelling and link-following semantics.
type a2Host struct {
	testHost

	home     string
	dir      string
	scopeDir string

	// launcherOwn maps a launcher name to the path of its own settings file.
	launcherOwn map[string]string
	// managedLaunchers and localLaunchers inject launcher discovery answers.
	managedLaunchers map[string]proto.ManagedLauncher
	localLaunchers   map[string]bool
	settingsArg      string
}

var _ ManagedPathHost = a2Host{}
var _ WorkspacePathHost = a2Host{}

func newA2Host(home, dir string) a2Host {
	return a2Host{home: home, dir: dir}
}

// RealPath mirrors the node root's link walk: an existing symlink is followed
// even when its target is missing, returning the missing tail together with
// fs.ErrNotExist (see Node.realPath in pathguard.go).
func (h a2Host) RealPath(path string) (string, error) {
	return a2RealPath(path)
}

// OffLimits/OffLimitsResolved reproduce the home credential-folder policy the
// naming guard relies on for ~/.ssh and missing credential paths. The broader
// data-directory and agent-secret policy is not exercised by the migrated
// workspace tests.
func (h a2Host) OffLimits(p string) error         { return h.a2OffLimits(p) }
func (h a2Host) OffLimitsResolved(p string) error { return h.a2OffLimits(p) }

func (h a2Host) a2OffLimits(p string) error {
	if base := filepath.Base(filepath.Clean(p)); a2KeyNames[base] {
		return localpath.ErrOffLimits
	}
	if h.home == "" || !filepath.IsAbs(p) {
		return nil
	}
	rel, ok := a2HomeRel(p, h.home)
	if !ok {
		return nil
	}
	for _, dir := range a2SecretHomeDirs {
		if rel == dir || strings.HasPrefix(rel, dir+"/") {
			return localpath.ErrOffLimits
		}
	}
	for _, file := range a2SecretHomeFiles {
		if rel == file {
			return localpath.ErrOffLimits
		}
	}
	return nil
}

// a2HomeRel mirrors the node root homeRel: the home may itself be a symlink,
// so the physical spelling is tried as well as the spelling given to the node.
func a2HomeRel(p, home string) (string, bool) {
	home = filepath.Clean(home)
	p = filepath.Clean(p)
	if rel, ok := strings.CutPrefix(p, home+string(filepath.Separator)); ok {
		return filepath.ToSlash(rel), true
	}
	if real, err := localpath.EvalPathLinks(home); err == nil && real != home {
		if rel, ok := strings.CutPrefix(p, filepath.Clean(real)+string(filepath.Separator)); ok {
			return filepath.ToSlash(rel), true
		}
	}
	return "", false
}

func (h a2Host) VisiblePath(p string) string {
	return localpath.VisiblePath(p, h.home)
}

func (h a2Host) HomeSpelling(p string) string {
	return localpath.HomeSpelling(p, h.home)
}

func (h a2Host) SessionScopeAllows(p string) bool {
	if h.scopeDir == "" {
		return true
	}
	rel, err := filepath.Rel(filepath.Clean(h.scopeDir), filepath.Clean(p))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

func (h a2Host) GuardAgentDirectory(_ context.Context, p string) error {
	resolved, _ := a2RealPath(p)
	if identity.IsAssistantDir(resolved) {
		return &rpc.Error{Code: "agent_assistant_workspace", Message: "assistant workspace is protected"}
	}
	if h.dir != "" {
		state, _ := a2RealPath(h.dir)
		assistant := filepath.Join(state, "assistant")
		if resolved == assistant || strings.HasPrefix(resolved, assistant+string(filepath.Separator)) {
			return &rpc.Error{Code: "agent_assistant_workspace", Message: "assistant workspace is protected"}
		}
	}
	return nil
}

func (h a2Host) ResolvePath(p string) string {
	p = proto.ExpandHome(strings.TrimSpace(p), h.home)
	if p == "" || !filepath.IsAbs(p) {
		return ""
	}
	resolved, err := a2RealPath(p)
	if err != nil {
		return filepath.Clean(p)
	}
	return resolved
}

func (h a2Host) FolderKey(p string) string {
	return filepath.Clean(p)
}

// spaceSettings adapts the host's launcher/settings fakes to the owner's
// function-valued settings boundary.
func (h a2Host) spaceSettings() SpaceLaunchSettings {
	return SpaceLaunchSettings{
		readSettingsFile:     os.ReadFile,
		writeSettings:        h.writeSettings,
		readLauncherSettings: func(arg, _, _ string) ([]byte, error) { return os.ReadFile(arg) },
		launcherOwnSettings: func(_ context.Context, launcher string) string {
			return h.launcherOwn[launcher]
		},
		managedLauncher: func(launcher string) (proto.ManagedLauncher, bool) {
			info, ok := h.managedLaunchers[launcher]
			return info, ok
		},
		mergeManagedSettings: func(_ string, _ proto.ManagedLauncher, ours string) (string, error) {
			return ours, nil
		},
		localLauncher: func(name string) bool { return h.localLaunchers[name] },
		launcherSettingsArg: func(_ context.Context, _ string) (string, error) {
			return h.settingsArg, nil
		},
	}
}

func (h a2Host) writeSettings(dir, name string, data []byte) (string, error) {
	d := filepath.Join(dir, "launcher-settings")
	if err := os.MkdirAll(d, 0o700); err != nil {
		return "", err
	}
	path := filepath.Join(d, name)
	tmp, err := os.CreateTemp(d, "."+name+"-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Chmod(tmp.Name(), 0o600); err != nil {
		return "", err
	}
	return path, os.Rename(tmp.Name(), path)
}

// Safe no-op defaults for the remaining Host surface used by the prepare,
// inspect and cleanup flows.

func (a2Host) GuardRepoPath(string, string) error { return nil }
func (a2Host) GitIdentity(context.Context, string) (proto.RepositoryIdentity, error) {
	return proto.RepositoryIdentity{}, nil
}
func (a2Host) ProcessBusy(context.Context, string) (bool, error) { return false, nil }
func (a2Host) CheckoutOwner(string) string                       { return "" }
func (a2Host) Refresh(context.Context) error                     { return nil }
func (a2Host) RuntimeSessions() []proto.Session                  { return nil }
func (a2Host) Sessions(context.Context) []proto.Session          { return nil }
func (a2Host) AgentCwd(context.Context, string, string) (string, bool) {
	return "", false
}
func (a2Host) DesktopLauncher(string) bool { return false }
func (a2Host) StartFailed(error) bool      { return false }
func (a2Host) LaunchStopped(context.Context, string, string, bool, bool) bool {
	return false
}
func (a2Host) StartSession(context.Context, json.RawMessage) (*proto.Session, any, error) {
	return nil, nil, nil
}
func (a2Host) GitCall(context.Context, string, json.RawMessage) (any, error) {
	return nil, nil
}
func (a2Host) LocalStatus(context.Context, string) (proto.WorktreeStatus, error) {
	return proto.WorktreeStatus{}, nil
}
func (a2Host) RemoveWorktree(context.Context, string) (proto.WorktreeRemoved, error) {
	return proto.WorktreeRemoved{}, nil
}
func (a2Host) WorktreeOpened(context.Context, host.Host, *host.Created) {}
func (a2Host) Unsupported(host.Host) error                              { return nil }
func (a2Host) PaneID(string) string                                     { return "" }

func a2ReadSettingsFile(path string) (map[string]any, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var settings map[string]any
	if err := json.Unmarshal(raw, &settings); err != nil {
		return nil, err
	}
	if settings == nil {
		settings = map[string]any{}
	}
	return settings, nil
}

func a2ReadJSONFile(t *testing.T, path string) map[string]any {
	t.Helper()
	settings, err := a2ReadSettingsFile(path)
	if err != nil {
		t.Fatalf("read settings %s: %v", path, err)
	}
	return settings
}

// a2RealPath follows symlinks component by component like the node root
// Node.realPath, but without the secret/off-limits policy. A missing tail is
// returned lexically together with its fs.ErrNotExist, so tests that assert the
// physical spelling behind a dangling link keep their observations.
func a2RealPath(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("path is not absolute: %s", path)
	}
	vol := filepath.VolumeName(path)
	done := vol + string(filepath.Separator)
	pending := localpath.SplitPath(path[len(vol):])
	links := 0
	for len(pending) > 0 {
		c := pending[0]
		pending = pending[1:]
		switch c {
		case "", ".":
			continue
		case "..":
			done = filepath.Dir(done)
			continue
		}
		next := filepath.Join(done, c)
		st, err := os.Lstat(next)
		if err != nil {
			if slices.Contains(pending, "..") {
				return "", errors.New("the path climbs (..) out of a folder that is not there")
			}
			rest := filepath.Join(append([]string{next}, pending...)...)
			return rest, err
		}
		target, isLink, err := localpath.ReadPathLink(next, st, len(pending) == 0)
		if err != nil {
			return "", err
		}
		if !isLink {
			done = next
			continue
		}
		links++
		if links > localpath.MaxLinks {
			return "", fmt.Errorf("%w: %s", localpath.ErrTooManyLinks, path)
		}
		if filepath.IsAbs(target) {
			v := filepath.VolumeName(target)
			done, target = v+string(filepath.Separator), target[len(v):]
		}
		pending = append(localpath.SplitPath(target), pending...)
	}
	return done, nil
}

// a2PermissionIs reports fi's permission bits like the root permIs helper:
// only on platforms where the filesystem reports real Unix modes.
func a2PermissionIs(fi os.FileInfo, want os.FileMode) bool {
	return !osproc.PosixFileMode || fi.Mode().Perm() == want
}
