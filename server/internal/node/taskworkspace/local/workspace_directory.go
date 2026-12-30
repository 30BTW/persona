package local

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/proto"
)

// ErrWorkspaceNotDirectory is returned when a resolved workspace path exists but is not a directory.
var ErrWorkspaceNotDirectory = errors.New("workspace path is not a directory")

// workspaceDirectoryFromHandle is the Windows junction fallback; tests replace it.
var workspaceDirectoryFromHandle = openWorkspaceDirectory

// OpenWorkspaceDirectory resolves a directory through the platform handle fallback.
func OpenWorkspaceDirectory(path string) string {
	return workspaceDirectoryFromHandle(path)
}

// WorkspacePathHost supplies the node's path policy for directory resolution and project creation.
type WorkspacePathHost interface {
	ResolvePath(string) string
	SessionScopeAllows(string) bool
	FolderKey(string) string
	VisiblePath(string) string
}

// ResolveWorkspace validates a directory binding on the machine that owns it.
// It performs no host, terminal, agent, or Git operations. The id is the physical path; so is the cwd, unless terminal
// asks for the spelling an Agent is started in: the home's own spelling of that directory when the home is a link
// (VisiblePath), since a terminal in a container that mounts the home at $HOME has no directory under the home's real
// path (#10365). The hub compares task folders with the home's two spellings folded (node.info home_real), so either
// names the same folder there. For a terminal it also makes the git links of the linked worktree the directory is in
// portable (PortableWorktreeLinks: files only, no git run), as a checkout made before, or by git on the host, still
// names the real path.
func (s *Service) ResolveWorkspace(paths WorkspacePathHost, asked string, terminal bool) (proto.Workspace, error) {
	path := paths.ResolvePath(asked)
	if path == "" {
		return proto.Workspace{}, fmt.Errorf("workspace path must be an absolute directory or ~/ path")
	}
	if identity.InICloud(path) {
		return proto.Workspace{}, fmt.Errorf("iCloud Drive files are not readable remotely")
	}
	real, err := filepath.EvalSymlinks(path)
	if err != nil {
		real = workspaceDirectoryFromHandle(path)
		if real == "" {
			return proto.Workspace{}, fmt.Errorf("resolve workspace directory: %w", err)
		}
	}
	if identity.InICloud(real) {
		return proto.Workspace{}, fmt.Errorf("iCloud Drive files are not readable remotely")
	}
	st, err := os.Stat(real)
	if err != nil {
		return proto.Workspace{}, fmt.Errorf("stat workspace directory: %w", err)
	}
	if !st.IsDir() {
		return proto.Workspace{}, ErrWorkspaceNotDirectory
	}
	cwd := real
	if terminal {
		cwd = paths.VisiblePath(real)
		if top := WorktreeTop(real); top != "" {
			s.PortableWorktreeLinks(top)
		}
	}
	return proto.Workspace{ID: real, Source: "directory", SourceID: real, Title: filepath.Base(real),
		Cwd: cwd, Online: true, Available: true}, nil
}

// CreateWorkspaceProject is an explicit directory/project operation. It starts no
// conversation and never replaces an existing file. Retrying an interrupted request
// reuses the directory. Native project writes require a verified sidebar adapter.
func (s *Service) CreateWorkspaceProject(ctx context.Context, paths WorkspacePathHost, path, name, app, key string, createDirectory bool, boundDirectories []string) (proto.Workspace, error) {
	var empty proto.Workspace
	if err := ctx.Err(); err != nil {
		return empty, err
	}
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 200 || !utf8.ValidString(name) || strings.ContainsFunc(name, unicode.IsControl) {
		return empty, errors.New("project name must contain 1 to 200 printable characters")
	}
	if app != "" && app != "codex_app" && app != "claude_desktop" {
		return empty, errors.New("unsupported desktop application")
	}
	if app != "" && s.sessionScoped {
		return empty, errors.New("desktop projects are unavailable in a scoped node")
	}
	if app == "codex_app" && (key == "" || len(key) > 200 || strings.ContainsFunc(key, unicode.IsControl)) {
		return empty, errors.New("Codex project creation requires an idempotency key")
	}
	path = paths.ResolvePath(path)
	if path == "" || identity.InICloud(path) {
		return empty, errors.New("project path must be a local absolute directory")
	}
	if !paths.SessionScopeAllows(path) {
		return empty, errors.New("project directory is outside this node's scope")
	}
	// Resolve aliases and existing ancestors before creating a directory or calling a desktop API. A renamed request
	// for an already bound folder has no effects.
	canonical := paths.FolderKey(path)
	for _, bound := range boundDirectories {
		if p := paths.ResolvePath(bound); p != "" && paths.FolderKey(p) == canonical {
			return empty, errors.New("project directory is already bound")
		}
	}
	// Neither desktop currently exposes a verified external operation that updates its native sidebar name and
	// folders. A successful metadata database write is not sidebar synchronization; refuse before any directory or
	// project effects.
	if app == "codex_app" || app == "claude_desktop" {
		return empty, refusalError("desktop_project_sync_unavailable",
			"Creating native desktop projects is unavailable because this desktop version cannot reliably synchronize the sidebar project name and folders.",
			desktopAppRefusalData{Delivered: "none", DesktopApp: app})
	}
	if createDirectory {
		if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
			parent, err := s.ResolveWorkspace(paths, filepath.Dir(path), false)
			if err != nil {
				return empty, fmt.Errorf("project parent: %w", err)
			}
			path = filepath.Join(parent.Cwd, filepath.Base(path))
			if err := os.Mkdir(path, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
				return empty, fmt.Errorf("create project directory: %w", err)
			}
		} else if err != nil {
			return empty, err
		}
	}
	w, err := s.ResolveWorkspace(paths, path, false)
	if err != nil {
		return empty, err
	}
	w.Title = name
	return w, nil
}
