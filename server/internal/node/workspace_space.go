package node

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
	"github.com/nwverse/persona/server/internal/node/runtimeextras"
	localws "github.com/nwverse/persona/server/internal/node/taskworkspace/local"
	"github.com/nwverse/persona/server/internal/nodeproto"
)

func init() {
	nodeRPC(nodeproto.MethodWorkspaceSpacePrepare, (*Node).prepareSpaceWorkspaceRPC)
}

func (n *Node) prepareSpaceWorkspaceRPC(ctx context.Context, raw json.RawMessage) (any, error) {
	var req nodeproto.SpaceWorkspaceRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, refusal("invalid_space_request", fmt.Sprintf("invalid space workspace request: %v", err), nil)
		}
	}
	return n.localWorkspace().PrepareSpace(ctx, localWorkspaceHost{n}, req)
}

type spaceLaunch struct {
	todoID          string
	spaceDir        string
	categories      string
	categoriesKnown bool
}

// spaceLaunchContext reads a receipt only for a cwd strictly below <state>/space-work/<slug>/<todo>. A malformed or
// tampered receipt under that tree fails the launch; an ordinary Agent cwd has no Space context and stays unchanged.
func (n *Node) spaceLaunchContext(cwd string) (spaceLaunch, bool, error) {
	target := filepath.Clean(cwd)
	baseDir := strings.TrimSpace(n.dir)
	if baseDir == "" {
		baseDir = identity.DataDir(n.home)
	}
	if target == "" || !filepath.IsAbs(target) || baseDir == "" {
		return spaceLaunch{}, false, nil
	}
	cleanBase := filepath.Clean(baseDir)
	lexRel, lexErr := filepath.Rel(cleanBase, target)
	underLex := lexErr == nil && localws.FirstPathSegment(lexRel) == localws.SpaceWorkDirName
	realTarget, err := n.realPath(target)
	if err != nil {
		if underLex {
			return spaceLaunch{}, false, fmt.Errorf("resolve Space cwd: %w", err)
		}
		return spaceLaunch{}, false, nil
	}
	state, err := n.realPath(cleanBase)
	if err != nil {
		if !underLex && errors.Is(err, fs.ErrNotExist) {
			return spaceLaunch{}, false, nil
		}
		return spaceLaunch{}, false, err
	}
	stateLexRel, stateLexErr := filepath.Rel(state, target)
	underStateLex := stateLexErr == nil && localws.FirstPathSegment(stateLexRel) == localws.SpaceWorkDirName
	rel, err := filepath.Rel(state, realTarget)
	underReal := err == nil && localws.FirstPathSegment(rel) == localws.SpaceWorkDirName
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
	if err := localws.NoLinksBelow(checkBase, checkRel); err != nil {
		return spaceLaunch{}, false, fmt.Errorf("Space cwd contains a symbolic link: %w", err)
	}
	if !underReal {
		return spaceLaunch{}, false, fmt.Errorf("Space cwd resolves outside managed space-work")
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if len(parts) != 3 || parts[0] != localws.SpaceWorkDirName || !nodeproto.ValidScratchID(parts[1]) || !nodeproto.ValidScratchID(parts[2]) {
		return spaceLaunch{}, false, fmt.Errorf("Space cwd is not <state>/space-work/<slug>/<todo_id>")
	}
	slug, todoID := parts[1], parts[2]
	root := filepath.Join(state, localws.SpaceWorkDirName)
	scope := filepath.Join(root, slug)
	metaDir := filepath.Join(scope, localws.ScratchMetaDirName)
	for _, container := range []struct{ path, label string }{
		{root, "managed Space-work root"},
		{scope, "managed Space scope directory"},
		{metaDir, "managed Space metadata directory"},
	} {
		if err := localws.CheckManagedContainer(container.path, container.label, "space_path_unsafe"); err != nil {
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
	spaceDir, categories, categoriesKnown, err := localws.ReadSpaceReceipt(receiptPath, todoID, slug, realTarget)
	if err != nil {
		return spaceLaunch{}, false, err
	}
	verifiedSpace, err := n.localWorkspace().VerifySpaceDataDir(state, slug, spaceDir, localWorkspaceHost{n})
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

// applySpaceClaudeLaunch gives a Claude Code worker access to its Space data directory while excluding the Space's
// assistant instructions and control tree. The receipt, not the model, supplies the Space path and categories.
func (n *Node) applySpaceClaudeLaunch(ctx context.Context, launcher, cwd, settingsPath string, dirs []string) (string, []string, error) {
	receipt, ok, err := n.spaceLaunchContext(cwd)
	if err != nil {
		return settingsPath, dirs, err
	}
	if !ok {
		return settingsPath, dirs, nil
	}
	dirs = appendUniqueStrings(dirs, receipt.spaceDir)
	settings := map[string]any{}
	mergedOwn := false
	if settingsPath != "" {
		current, err := readSettingsFile(settingsPath)
		if err != nil {
			return settingsPath, dirs, fmt.Errorf("read Claude settings for Space workspace: %w", err)
		}
		if current != nil {
			settings = current
		}
	} else if own := n.launcherOwnSettings(ctx, launcher); own != "" {
		current, err := readLauncherSettings(own, cwd, n.home)
		if err != nil {
			return settingsPath, dirs, fmt.Errorf("read the launcher's own settings for Space workspace: %w", err)
		}
		settings = current
		mergedOwn = true
	}
	excludes := []string{
		filepath.Join(receipt.spaceDir, "CLAUDE.md"),
		filepath.Join(receipt.spaceDir, "AGENTS.md"),
		filepath.Join(receipt.spaceDir, "SPACE.md"),
		filepath.Join(receipt.spaceDir, ".claude", "**"),
		filepath.Join(receipt.spaceDir, ".agents", "**"),
	}
	settings["claudeMdExcludes"] = runtimeextras.MergeUniqueStrings(stringSlice(settings["claudeMdExcludes"]), excludes)
	permissions, _ := settings["permissions"].(map[string]any)
	if permissions == nil {
		permissions = map[string]any{}
	}
	permissions["additionalDirectories"] = runtimeextras.MergeUniqueStrings(stringSlice(permissions["additionalDirectories"]), []string{receipt.spaceDir})
	deny := stringSlice(permissions["deny"])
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
	permissions["deny"] = deny
	settings["permissions"] = permissions
	if receipt.categoriesKnown {
		env, _ := settings["env"].(map[string]any)
		if env == nil {
			env = map[string]any{}
		}
		env[categoriesEnv] = receipt.categories
		settings["env"] = env
	}
	rawSettings, err := json.Marshal(settings)
	if err != nil {
		return settingsPath, dirs, fmt.Errorf("encode Claude settings for Space workspace: %w", err)
	}
	settingsName := "space-" + receipt.todoID + "-settings.json"
	if mergedOwn {
		settingsName = launcher + "-" + settingsName
	}
	oursPath, err := writeSettings(n.dir, settingsName, rawSettings)
	if err != nil {
		return settingsPath, dirs, fmt.Errorf("write Claude settings for Space workspace: %w", err)
	}
	if settingsPath != "" || mergedOwn {
		return oursPath, dirs, nil
	}
	if managed, ok := n.managed.Launcher(launcher); ok && !managed.Local {
		merged, err := n.mergeManagedSettings(launcher, managed, oursPath)
		if err != nil {
			return settingsPath, dirs, fmt.Errorf("merge managed launcher settings for Space workspace: %w", err)
		}
		return merged, dirs, nil
	}
	if launcher != "" && launcher != "claude" && !n.localLauncher(launcher) {
		probe, err := n.launcherProbe(ctx, launcher)
		if err != nil {
			return settingsPath, dirs, fmt.Errorf("inspect launcher settings for Space workspace: %w", err)
		}
		if settingsArg(probe.Args) != "" {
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
