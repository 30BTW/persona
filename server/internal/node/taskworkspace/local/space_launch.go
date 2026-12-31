package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// SpaceLaunchSettings supplies the node's Claude settings documents and
// launcher discovery for a Space launch. The owner owns receipt validation,
// settings merge and permission policy; the node keeps the actual settings
// files and launcher discovery. Every document crosses the boundary as raw JSON.
// The fields are unexported; NewSpaceLaunchSettings is the assembly constructor.
type SpaceLaunchSettings struct {
	readSettingsFile     func(path string) ([]byte, error)
	writeSettings        func(dir, name string, data []byte) (string, error)
	readLauncherSettings func(arg, cwd, home string) ([]byte, error)
	launcherOwnSettings  func(ctx context.Context, launcher string) string
	managedLauncher      func(launcher string) (proto.ManagedLauncher, bool)
	mergeManagedSettings func(launcher string, launcherInfo proto.ManagedLauncher, ours string) (string, error)
	localLauncher        func(name string) bool
	launcherSettingsArg  func(ctx context.Context, launcher string) (string, error)
}

// NewSpaceLaunchSettings builds the node-supplied settings port.
func NewSpaceLaunchSettings(
	readSettingsFile func(path string) ([]byte, error),
	writeSettings func(dir, name string, data []byte) (string, error),
	readLauncherSettings func(arg, cwd, home string) ([]byte, error),
	launcherOwnSettings func(ctx context.Context, launcher string) string,
	managedLauncher func(launcher string) (proto.ManagedLauncher, bool),
	mergeManagedSettings func(launcher string, launcherInfo proto.ManagedLauncher, ours string) (string, error),
	localLauncher func(name string) bool,
	launcherSettingsArg func(ctx context.Context, launcher string) (string, error),
) SpaceLaunchSettings {
	return SpaceLaunchSettings{
		readSettingsFile:     readSettingsFile,
		writeSettings:        writeSettings,
		readLauncherSettings: readLauncherSettings,
		launcherOwnSettings:  launcherOwnSettings,
		managedLauncher:      managedLauncher,
		mergeManagedSettings: mergeManagedSettings,
		localLauncher:        localLauncher,
		launcherSettingsArg:  launcherSettingsArg,
	}
}

// categoriesEnv is the Assistant categories variable also defined by the
// node root (nodeassistant.CategoriesEnv); that package reaches this owner, so
// the literal stays local to avoid an import cycle.
const categoriesEnv = "PERSONA_CATEGORIES"

type spaceLaunch struct {
	todoID          string
	spaceDir        string
	categories      string
	categoriesKnown bool
}

// settingsObject is a JSON object whose values stay as raw JSON. It preserves
// every setting key the merge does not own without introducing an untyped map.
type settingsObject map[string]json.RawMessage

func decodeSettings(raw []byte) (settingsObject, error) {
	if len(strings.TrimSpace(string(raw))) == 0 {
		return settingsObject{}, nil
	}
	var object settingsObject
	if err := json.Unmarshal(raw, &object); err != nil {
		return nil, err
	}
	if object == nil {
		object = settingsObject{}
	}
	return object, nil
}

func (o settingsObject) strings(key string) []string {
	raw, ok := o[key]
	if !ok {
		return nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		var value string
		if err := json.Unmarshal(item, &value); err == nil {
			out = append(out, value)
		}
	}
	return out
}

func (o settingsObject) setStrings(key string, values []string) {
	raw, _ := json.Marshal(values)
	o[key] = raw
}

func (o settingsObject) object(key string) settingsObject {
	object := settingsObject{}
	if raw, ok := o[key]; ok {
		_ = json.Unmarshal(raw, &object)
	}
	// A JSON null decodes to a nil map; callers write into it, so keep it usable.
	if object == nil {
		object = settingsObject{}
	}
	return object
}

func (o settingsObject) setObject(key string, object settingsObject) {
	raw, _ := json.Marshal(object)
	o[key] = raw
}

func (o settingsObject) setString(key, value string) {
	raw, _ := json.Marshal(value)
	o[key] = raw
}

// PrepareSpaceRPC decodes the space-work request at the RPC boundary and runs
// the owner preparation with the node path host.
func (s *Service) PrepareSpaceRPC(ctx context.Context, paths ManagedPathHost, raw json.RawMessage) (any, error) {
	var req nodeproto.SpaceWorkspaceRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, refusalError("invalid_space_request",
				fmt.Sprintf("invalid space workspace request: %v", err),
				refusalData{Delivered: "none"})
		}
	}
	return s.PrepareSpace(ctx, paths, req)
}

// PrepareScratchRPC decodes the scratch request at the RPC boundary.
func (s *Service) PrepareScratchRPC(ctx context.Context, paths ManagedPathHost, raw json.RawMessage) (any, error) {
	var req nodeproto.ScratchWorkspaceRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, refusalError("invalid_scratch_request",
				fmt.Sprintf("invalid scratch workspace request: %v", err),
				refusalData{Delivered: "none"})
		}
	}
	return s.PrepareScratch(ctx, paths, req)
}

// ResolveWorkspaceRPC decodes workspace.resolve and resolves the directory.
func (s *Service) ResolveWorkspaceRPC(paths WorkspacePathHost, raw json.RawMessage) (any, error) {
	var in struct {
		Path string `json:"path"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &in); err != nil {
			return nil, err
		}
	}
	var terminal struct {
		Terminal bool `json:"terminal"` // cwd as a terminal here opens it (workspaces.go)
	}
	_ = json.Unmarshal(raw, &terminal)
	return s.ResolveWorkspace(paths, in.Path, terminal.Terminal)
}

// CreateWorkspaceProjectRPC decodes workspace.create and creates the project.
func (s *Service) CreateWorkspaceProjectRPC(ctx context.Context, paths WorkspacePathHost, raw json.RawMessage) (any, error) {
	var p struct {
		Path             string   `json:"path"`
		Name             string   `json:"name"`
		DesktopApp       string   `json:"desktop_app"`
		IdempotencyKey   string   `json:"idempotency_key"`
		CreateDirectory  bool     `json:"create_directory"`
		BoundDirectories []string `json:"bound_directories"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &p); err != nil {
			return nil, err
		}
	}
	return s.CreateWorkspaceProject(ctx, paths, p.Path, p.Name, p.DesktopApp, p.IdempotencyKey, p.CreateDirectory, p.BoundDirectories)
}

// spaceLaunchContext reads a receipt only for a cwd strictly below
// <state>/space-work/<slug>/<todo>. A malformed or tampered receipt under that
// tree fails the launch; an ordinary Agent cwd has no Space context and stays
// unchanged.
func (s *Service) spaceLaunchContext(paths ManagedPathHost, cwd string) (spaceLaunch, bool, error) {
	target := filepath.Clean(cwd)
	baseDir := strings.TrimSpace(s.dir)
	if baseDir == "" {
		baseDir = identity.DataDir(s.home)
	}
	if target == "" || !filepath.IsAbs(target) || baseDir == "" {
		return spaceLaunch{}, false, nil
	}
	cleanBase := filepath.Clean(baseDir)
	lexRel, lexErr := filepath.Rel(cleanBase, target)
	underLex := lexErr == nil && FirstPathSegment(lexRel) == SpaceWorkDirName
	realTarget, err := paths.RealPath(target)
	if err != nil {
		if underLex {
			return spaceLaunch{}, false, fmt.Errorf("resolve Space cwd: %w", err)
		}
		return spaceLaunch{}, false, nil
	}
	state, err := paths.RealPath(cleanBase)
	if err != nil {
		if !underLex && errors.Is(err, fs.ErrNotExist) {
			return spaceLaunch{}, false, nil
		}
		return spaceLaunch{}, false, err
	}
	stateLexRel, stateLexErr := filepath.Rel(state, target)
	underStateLex := stateLexErr == nil && FirstPathSegment(stateLexRel) == SpaceWorkDirName
	rel, err := filepath.Rel(state, realTarget)
	underReal := err == nil && FirstPathSegment(rel) == SpaceWorkDirName
	if !underLex && !underStateLex && !underReal {
		return spaceLaunch{}, false, nil
	}
	if !underLex && !underStateLex {
		return spaceLaunch{}, false, fmt.Errorf("Space cwd resolves into managed space-work through an external symbolic link")
	}
	checkBase, checkRel := cleanBase, lexRel
	if !underLex {
		checkBase, checkRel = state, stateLexRel
	}
	if err := NoLinksBelow(checkBase, checkRel); err != nil {
		return spaceLaunch{}, false, fmt.Errorf("Space cwd contains a symbolic link: %w", err)
	}
	if !underReal {
		return spaceLaunch{}, false, fmt.Errorf("Space cwd resolves outside managed space-work")
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) != 3 || parts[0] != SpaceWorkDirName || !nodeproto.ValidScratchID(parts[1]) || !nodeproto.ValidScratchID(parts[2]) {
		return spaceLaunch{}, false, fmt.Errorf("Space cwd is not <state>/space-work/<slug>/<todo_id>")
	}
	slug, todoID := parts[1], parts[2]
	root := filepath.Join(state, SpaceWorkDirName)
	scope := filepath.Join(root, slug)
	metaDir := filepath.Join(scope, ScratchMetaDirName)
	for _, container := range []struct{ path, label string }{
		{root, "managed Space-work root"},
		{scope, "managed Space scope directory"},
		{metaDir, "managed Space metadata directory"},
	} {
		if err := CheckManagedContainer(container.path, container.label, "space_path_unsafe"); err != nil {
			return spaceLaunch{}, false, err
		}
	}
	expectedTarget := filepath.Join(scope, todoID)
	if realTarget != expectedTarget {
		return spaceLaunch{}, false, fmt.Errorf("Space cwd does not match managed target path")
	}
	if targetStat, err := os.Lstat(realTarget); err != nil {
		return spaceLaunch{}, false, fmt.Errorf("inspect Space cwd: %w", err)
	} else if targetStat.Mode()&os.ModeSymlink != 0 || !targetStat.IsDir() {
		return spaceLaunch{}, false, fmt.Errorf("Space cwd is not a real directory")
	}
	receiptPath := filepath.Join(metaDir, todoID+".json")
	st, err := os.Lstat(receiptPath)
	if err != nil {
		return spaceLaunch{}, false, fmt.Errorf("read Space ownership receipt: %w", err)
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
		return spaceLaunch{}, false, fmt.Errorf("Space ownership receipt is not a regular file")
	}
	spaceDir, categories, categoriesKnown, err := ReadSpaceReceipt(receiptPath, todoID, slug, realTarget)
	if err != nil {
		return spaceLaunch{}, false, err
	}
	verifiedSpace, err := s.VerifySpaceDataDir(state, slug, spaceDir, paths)
	if err != nil {
		return spaceLaunch{}, false, fmt.Errorf("verify receipt Space directory: %w", err)
	}
	return spaceLaunch{
		todoID:          todoID,
		spaceDir:        verifiedSpace,
		categories:      categories,
		categoriesKnown: categoriesKnown,
	}, true, nil
}

// ApplySpaceClaudeLaunch gives a Claude Code worker access to its Space data
// directory while excluding the Space's assistant instructions and control
// tree. The receipt, not the model, supplies the Space path and categories.
func (s *Service) ApplySpaceClaudeLaunch(ctx context.Context, paths ManagedPathHost, host SpaceLaunchSettings, launcher, cwd, settingsPath string, dirs []string) (string, []string, error) {
	receipt, ok, err := s.spaceLaunchContext(paths, cwd)
	if err != nil {
		return settingsPath, dirs, err
	}
	if !ok {
		return settingsPath, dirs, nil
	}
	dirs = appendUniqueStrings(dirs, receipt.spaceDir)
	settings := settingsObject{}
	mergedOwn := false
	if settingsPath != "" {
		raw, err := host.readSettingsFile(settingsPath)
		if err != nil {
			return settingsPath, dirs, fmt.Errorf("read Claude settings for Space workspace: %w", err)
		}
		settings, err = decodeSettings(raw)
		if err != nil {
			return settingsPath, dirs, fmt.Errorf("read Claude settings for Space workspace: %w", err)
		}
	} else if own := host.launcherOwnSettings(ctx, launcher); own != "" {
		raw, err := host.readLauncherSettings(own, cwd, s.home)
		if err != nil {
			return settingsPath, dirs, fmt.Errorf("read the launcher's own settings for Space workspace: %w", err)
		}
		settings, err = decodeSettings(raw)
		if err != nil {
			return settingsPath, dirs, fmt.Errorf("read the launcher's own settings for Space workspace: %w", err)
		}
		mergedOwn = true
	}
	excludes := []string{
		filepath.Join(receipt.spaceDir, "CLAUDE.md"),
		filepath.Join(receipt.spaceDir, "AGENTS.md"),
		filepath.Join(receipt.spaceDir, "SPACE.md"),
		filepath.Join(receipt.spaceDir, ".claude", "**"),
		filepath.Join(receipt.spaceDir, ".agents", "**"),
	}
	settings.setStrings("claudeMdExcludes", mergeUniqueStrings(settings.strings("claudeMdExcludes"), excludes))
	permissions := settings.object("permissions")
	permissions.setStrings("additionalDirectories", mergeUniqueStrings(permissions.strings("additionalDirectories"), []string{receipt.spaceDir}))
	deny := permissions.strings("deny")
	for _, file := range []string{"CLAUDE.md", "AGENTS.md", "SPACE.md"} {
		for _, tool := range []string{"Edit", "Write", "MultiEdit"} {
			deny = appendUniqueStrings(deny, tool+"("+filepath.Join(receipt.spaceDir, file)+")")
		}
	}
	for _, tree := range []string{".space", ".claude", ".agents"} {
		for _, tool := range []string{"Edit", "Write", "MultiEdit"} {
			deny = appendUniqueStrings(deny, tool+"("+filepath.Join(receipt.spaceDir, tree, "**")+")")
		}
	}
	permissions.setStrings("deny", deny)
	settings.setObject("permissions", permissions)
	if receipt.categoriesKnown {
		env := settings.object("env")
		env.setString(categoriesEnv, receipt.categories)
		settings.setObject("env", env)
	}
	rawSettings, err := json.Marshal(settings)
	if err != nil {
		return settingsPath, dirs, fmt.Errorf("encode Claude settings for Space workspace: %w", err)
	}
	settingsName := "space-" + receipt.todoID + "-settings.json"
	if mergedOwn {
		settingsName = launcher + "-" + settingsName
	}
	oursPath, err := host.writeSettings(s.dir, settingsName, rawSettings)
	if err != nil {
		return settingsPath, dirs, fmt.Errorf("write Claude settings for Space workspace: %w", err)
	}
	if settingsPath != "" || mergedOwn {
		return oursPath, dirs, nil
	}
	if managed, ok := host.managedLauncher(launcher); ok && !managed.Local {
		merged, err := host.mergeManagedSettings(launcher, managed, oursPath)
		if err != nil {
			return settingsPath, dirs, fmt.Errorf("merge managed launcher settings for Space workspace: %w", err)
		}
		return merged, dirs, nil
	}
	if launcher != "" && launcher != "claude" && !host.localLauncher(launcher) {
		arg, err := host.launcherSettingsArg(ctx, launcher)
		if err != nil {
			return settingsPath, dirs, fmt.Errorf("inspect launcher settings for Space workspace: %w", err)
		}
		if arg != "" {
			return settingsPath, dirs, fmt.Errorf("launcher %q has --settings that cannot be merged for a Space workspace", launcher)
		}
	}
	return oursPath, dirs, nil
}

func stringSlice(v any) []string {
	switch list := v.(type) {
	case []string:
		return slices.Clone(list)
	case []any:
		out := make([]string, 0, len(list))
		for _, item := range list {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func appendUniqueStrings(list []string, values ...string) []string {
	for _, value := range values {
		if value != "" && !slices.Contains(list, value) {
			list = append(list, value)
		}
	}
	return list
}

// mergeUniqueStrings concatenates a and b in order, dropping empty and repeated
// values. It mirrors node/runtimeextras.MergeUniqueStrings without importing that
// package (which reaches this owner and closes an import cycle).
func mergeUniqueStrings(a, b []string) []string {
	out := make([]string, 0, len(a)+len(b))
	seen := make(map[string]struct{}, len(a)+len(b))
	for _, list := range [][]string{a, b} {
		for _, s := range list {
			if s == "" {
				continue
			}
			if _, ok := seen[s]; ok {
				continue
			}
			seen[s] = struct{}{}
			out = append(out, s)
		}
	}
	return out
}
