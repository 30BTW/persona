package local

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/taskworkspace/local/managedworkspace"
	"github.com/nwverse/persona/server/internal/nodeproto"
	"github.com/nwverse/persona/server/internal/proto"
)

// scratchMu serializes managed scratch and Space-work preparation in the long-lived node State; a Service is built per
// RPC, so the lock cannot live on it.
func (s *State) scratchLock() *sync.Mutex { return &s.scratchMu }

const (
	ScratchDirName     = "scratch"
	ScratchMetaDirName = ".persona-managed"
	SpaceWorkDirName   = "space-work"
)

// ManagedPathHost is the node path policy the managed workspace owners need. The root implementation owns the single
// path guard; the owner never copies that policy.
type ManagedPathHost interface {
	RealPath(string) (string, error)
	VisiblePath(string) string
	OffLimitsResolved(string) error
	SessionScopeAllows(string) bool
	GuardAgentDirectory(context.Context, string) error
	HomeSpelling(string) string
}

type scratchWorkspaceReceipt struct {
	SchemaVersion int       `json:"schema_version"`
	TodoID        string    `json:"todo_id"`
	Path          string    `json:"path"`
	FileID        string    `json:"file_id"`
	CreatedAt     time.Time `json:"created_at"`
}

type spaceWorkspaceReceipt struct {
	SchemaVersion   int       `json:"schema_version"`
	TodoID          string    `json:"todo_id"`
	Slug            string    `json:"slug"`
	Path            string    `json:"path"`
	SpaceDir        string    `json:"space_dir"`
	TargetSubpath   string    `json:"target_subpath,omitempty"`
	Categories      string    `json:"categories,omitempty"`
	CategoriesKnown bool      `json:"categories_known,omitempty"`
	FileID          string    `json:"file_id"`
	CreatedAt       time.Time `json:"created_at"`
}

// ReadSpaceReceipt checks that the receipt belongs to todoID, slug and the directory at realTarget.
func ReadSpaceReceipt(receiptPath, todoID, slug, realTarget string) (spaceDir, categories string, categoriesKnown bool, err error) {
	raw, err := os.ReadFile(receiptPath)
	if err != nil {
		return "", "", false, err
	}
	var receipt spaceWorkspaceReceipt
	if json.Unmarshal(raw, &receipt) != nil || receipt.TodoID != todoID || receipt.Slug != slug {
		return "", "", false, fmt.Errorf("Space ownership receipt does not match this directory")
	}
	fileID, err := FileID(realTarget)
	if err != nil || fileID != receipt.FileID {
		return "", "", false, fmt.Errorf("Space cwd identity does not match its receipt")
	}
	return receipt.SpaceDir, receipt.Categories, receipt.CategoriesKnown, nil
}

// PrepareScratch validates, previews (when DryRun is true), or creates/reuses a
// node-managed isolated scratch directory under <persona-data>/scratch/<todo_id>.
//
// Security invariants:
//   - Only strict single-segment ASCII identifiers (nodeproto.ValidScratchID) are accepted.
//   - Symlinks at the managed root, metadata directory, receipt, or target directory are refused.
//   - Pre-existing non-empty unmanaged directories and mismatched directory identities are refused.
//   - agent_assistant_workspace, pathguard offLimits, and node sessionScope checks always run.
//   - Retries and continuations for the same todo_id safely reuse their verified directory.
func (s *Service) PrepareScratch(ctx context.Context, paths ManagedPathHost, req nodeproto.ScratchWorkspaceRequest) (nodeproto.ScratchWorkspaceResult, error) {
	todoID := string(req.TodoID)
	if !nodeproto.ValidScratchID(todoID) {
		return nodeproto.ScratchWorkspaceResult{}, worktreeRefusal("invalid_scratch_id", "scratch workspace todo_id must be 1-96 ASCII letters, digits, hyphens, or underscores starting with a letter or digit", refusalData{})
	}
	workRoot, baseDir, separate, err := s.resolveWorkRoot()
	if err != nil {
		return nodeproto.ScratchWorkspaceResult{}, worktreeRefusal("scratch_path_unsafe", fmt.Sprintf("managed scratch work root is unsafe: %v", err), refusalData{})
	}
	if baseDir == "" || !filepath.IsAbs(baseDir) {
		return nodeproto.ScratchWorkspaceResult{}, worktreeRefusal("scratch_unavailable", "node data directory is unavailable for managed scratch workspaces", refusalData{})
	}
	state, err := paths.RealPath(filepath.Clean(baseDir))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nodeproto.ScratchWorkspaceResult{}, worktreeRefusal("scratch_path_unsafe", fmt.Sprintf("managed scratch base directory is unsafe: %v", err), refusalData{})
	}
	scratchRoot := filepath.Join(state, ScratchDirName)
	displayRoot := state
	if separate {
		if err := CheckManagedContainer(workRoot, "managed work root", "scratch_path_unsafe"); err != nil {
			return nodeproto.ScratchWorkspaceResult{}, err
		}
		if err := paths.OffLimitsResolved(workRoot); err != nil {
			return nodeproto.ScratchWorkspaceResult{}, worktreeRefusal("scratch_path_unsafe", err.Error(), refusalData{})
		}
		// Keep legacy scratch workspaces under <state>/scratch/<todo_id> usable for continuation/read compatibility.
		legacyRoot := filepath.Join(state, ScratchDirName)
		if legacyScratchExists(legacyRoot, todoID) {
			scratchRoot = legacyRoot
		} else {
			scratchRoot = filepath.Join(workRoot, ScratchDirName)
			displayRoot = workRoot
		}
	}
	metaDir := filepath.Join(scratchRoot, ScratchMetaDirName)
	target := filepath.Join(scratchRoot, todoID)
	receiptPath := filepath.Join(metaDir, todoID+".json")
	if filepath.Dir(target) != scratchRoot || filepath.Base(target) != todoID {
		return nodeproto.ScratchWorkspaceResult{}, worktreeRefusal("invalid_scratch_id", "scratch workspace path escapes managed scratch root", refusalData{})
	}

	s.state.scratchLock().Lock()
	defer s.state.scratchLock().Unlock()

	if err := CheckManagedContainer(scratchRoot, "managed scratch root", "scratch_path_unsafe"); err != nil {
		return nodeproto.ScratchWorkspaceResult{}, err
	}
	if err := CheckManagedContainer(metaDir, "managed scratch metadata directory", "scratch_path_unsafe"); err != nil {
		return nodeproto.ScratchWorkspaceResult{}, err
	}
	if err := managedworkspace.NoLinks(target); err != nil {
		return nodeproto.ScratchWorkspaceResult{}, worktreeRefusal("scratch_path_unsafe", "managed scratch directory contains a symbolic link or invalid path", refusalData{})
	}
	if !paths.SessionScopeAllows(target) {
		return nodeproto.ScratchWorkspaceResult{}, worktreeRefusal("scratch_out_of_scope", "scratch workspace is outside this node's scope", refusalData{})
	}
	if err := paths.OffLimitsResolved(target); err != nil {
		return nodeproto.ScratchWorkspaceResult{}, worktreeRefusal("scratch_path_unsafe", err.Error(), refusalData{})
	}
	if err := paths.GuardAgentDirectory(ctx, target); err != nil {
		return nodeproto.ScratchWorkspaceResult{}, err
	}

	visible := visibleScratchPath(paths, displayRoot, scratchRoot, target)
	st, statErr := os.Lstat(target)
	switch {
	case statErr == nil:
		if st.Mode()&os.ModeSymlink != 0 {
			return nodeproto.ScratchWorkspaceResult{}, worktreeRefusal("scratch_path_unsafe", "scratch workspace path is a symbolic link", refusalData{})
		}
		if !st.IsDir() {
			return nodeproto.ScratchWorkspaceResult{}, worktreeRefusal("scratch_path_conflict", "scratch workspace path already exists and is not a directory", refusalData{})
		}
		fileID, err := FileID(target)
		if err != nil {
			return nodeproto.ScratchWorkspaceResult{}, worktreeRefusal("scratch_path_unsafe", fmt.Sprintf("cannot verify scratch directory identity: %v", err), refusalData{})
		}
		owned, hasReceipt, err := verifyScratchReceipt(receiptPath, todoID, fileID)
		if err != nil {
			return nodeproto.ScratchWorkspaceResult{}, err
		}
		if owned {
			return nodeproto.ScratchWorkspaceResult{Path: visible, Created: false, Reused: true}, nil
		}
		if hasReceipt {
			return nodeproto.ScratchWorkspaceResult{}, worktreeRefusal("scratch_identity_mismatch", "existing scratch directory does not match managed ownership record", refusalData{})
		}
		entries, err := os.ReadDir(target)
		if err != nil {
			return nodeproto.ScratchWorkspaceResult{}, fmt.Errorf("inspect existing scratch directory: %w", err)
		}
		if len(entries) > 0 {
			return nodeproto.ScratchWorkspaceResult{}, worktreeRefusal("scratch_path_conflict", "existing scratch directory is non-empty and unmanaged; refusing to reuse", refusalData{})
		}
		if req.DryRun {
			return nodeproto.ScratchWorkspaceResult{Path: visible}, nil
		}
		if err := ensureScratchMetaDir(metaDir); err != nil {
			return nodeproto.ScratchWorkspaceResult{}, err
		}
		if err := writeScratchReceipt(receiptPath, todoID, target, fileID); err != nil {
			return nodeproto.ScratchWorkspaceResult{}, fmt.Errorf("record scratch workspace ownership: %w", err)
		}
		return nodeproto.ScratchWorkspaceResult{Path: visibleScratchPath(paths, displayRoot, scratchRoot, target), Created: false, Reused: true}, nil

	case errors.Is(statErr, os.ErrNotExist):
		if req.DryRun {
			return nodeproto.ScratchWorkspaceResult{Path: visible}, nil
		}
		if err := os.MkdirAll(scratchRoot, 0o700); err != nil {
			return nodeproto.ScratchWorkspaceResult{}, fmt.Errorf("create managed scratch root: %w", err)
		}
		if err := CheckManagedContainer(scratchRoot, "managed scratch root", "scratch_path_unsafe"); err != nil {
			return nodeproto.ScratchWorkspaceResult{}, err
		}
		if err := ensureScratchMetaDir(metaDir); err != nil {
			return nodeproto.ScratchWorkspaceResult{}, err
		}
		if err := os.Mkdir(target, 0o700); err != nil {
			return nodeproto.ScratchWorkspaceResult{}, fmt.Errorf("create managed scratch directory: %w", err)
		}
		fileID, err := FileID(target)
		if err != nil {
			return nodeproto.ScratchWorkspaceResult{}, worktreeRefusal("scratch_path_unsafe", fmt.Sprintf("cannot verify created scratch directory identity: %v", err), refusalData{})
		}
		if err := paths.GuardAgentDirectory(ctx, target); err != nil {
			return nodeproto.ScratchWorkspaceResult{}, err
		}
		if err := writeScratchReceipt(receiptPath, todoID, target, fileID); err != nil {
			return nodeproto.ScratchWorkspaceResult{}, fmt.Errorf("record scratch workspace ownership: %w", err)
		}
		return nodeproto.ScratchWorkspaceResult{Path: visibleScratchPath(paths, displayRoot, scratchRoot, target), Created: true, Reused: false}, nil

	default:
		return nodeproto.ScratchWorkspaceResult{}, fmt.Errorf("inspect scratch workspace path: %w", statErr)
	}
}

// PrepareSpace creates or reuses the isolated cwd <state>/space-work/<slug>/<todo_id>. Unlike a directory
// below the Space, this sibling cannot make a runtime load the Space's CLAUDE.md, AGENTS.md, rules or project
// history. The Space itself is only an explicitly authorized data directory.
func (s *Service) PrepareSpace(ctx context.Context, paths ManagedPathHost, req nodeproto.SpaceWorkspaceRequest) (nodeproto.SpaceWorkspaceResult, error) {
	todoID := string(req.TodoID)
	if !nodeproto.ValidScratchID(todoID) {
		return nodeproto.SpaceWorkspaceResult{}, worktreeRefusal("invalid_space_id", "space workspace todo_id must be 1-96 ASCII letters, digits, hyphens, or underscores starting with a letter or digit", refusalData{})
	}
	if !nodeproto.ValidScratchID(req.Slug) {
		return nodeproto.SpaceWorkspaceResult{}, worktreeRefusal("invalid_space_slug", "space workspace slug is not a safe single path segment", refusalData{})
	}
	if err := ValidSpaceTargetSubpath(req.TargetSubpath); err != nil {
		return nodeproto.SpaceWorkspaceResult{}, err
	}
	baseDir := strings.TrimSpace(s.dir)
	if baseDir == "" {
		baseDir = identity.DataDir(s.home)
	}
	if baseDir == "" || !filepath.IsAbs(baseDir) {
		return nodeproto.SpaceWorkspaceResult{}, worktreeRefusal("space_unavailable", "node data directory is unavailable for managed Space workspaces", refusalData{})
	}
	state, err := paths.RealPath(filepath.Clean(baseDir))
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nodeproto.SpaceWorkspaceResult{}, worktreeRefusal("space_path_unsafe", fmt.Sprintf("managed Space base directory is unsafe: %v", err), refusalData{})
	}
	spaceDir, err := s.VerifySpaceDataDir(state, req.Slug, req.SpaceDir, paths)
	if err != nil {
		return nodeproto.SpaceWorkspaceResult{}, err
	}
	targetDir := ""
	if req.TargetSubpath != "" {
		targetDir = filepath.Join(spaceDir, filepath.FromSlash(req.TargetSubpath))
		if !spacePathWithin(spaceDir, targetDir) {
			return nodeproto.SpaceWorkspaceResult{}, worktreeRefusal("space_path_unsafe", "Space target subpath escapes the Space directory", refusalData{})
		}
		if err := managedworkspace.NoLinks(targetDir); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, worktreeRefusal("space_path_unsafe", "Space target subpath contains a symbolic link", refusalData{})
		}
		if !req.Readonly && !req.DryRun {
			if err := os.MkdirAll(targetDir, 0o700); err != nil {
				return nodeproto.SpaceWorkspaceResult{}, fmt.Errorf("create Space target directory: %w", err)
			}
			if err := managedworkspace.NoLinks(targetDir); err != nil {
				return nodeproto.SpaceWorkspaceResult{}, worktreeRefusal("space_path_unsafe", "Space target directory contains a symbolic link", refusalData{})
			}
		}
	}
	root := filepath.Join(state, SpaceWorkDirName)
	scope := filepath.Join(root, req.Slug)
	metaDir := filepath.Join(scope, ScratchMetaDirName)
	target := filepath.Join(scope, todoID)
	receiptPath := filepath.Join(metaDir, todoID+".json")
	if filepath.Dir(target) != scope || filepath.Base(target) != todoID {
		return nodeproto.SpaceWorkspaceResult{}, worktreeRefusal("invalid_space_id", "Space workspace path escapes managed root", refusalData{})
	}

	s.state.scratchLock().Lock()
	defer s.state.scratchLock().Unlock()

	for _, container := range []struct{ path, label string }{
		{root, "managed Space-work root"},
		{scope, "managed Space scope directory"},
		{metaDir, "managed Space metadata directory"},
	} {
		if err := CheckManagedContainer(container.path, container.label, "space_path_unsafe"); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, err
		}
	}
	if !paths.SessionScopeAllows(target) {
		return nodeproto.SpaceWorkspaceResult{}, worktreeRefusal("space_out_of_scope", "Space workspace is outside this node's scope", refusalData{})
	}
	if err := paths.OffLimitsResolved(target); err != nil {
		return nodeproto.SpaceWorkspaceResult{}, worktreeRefusal("space_path_unsafe", err.Error(), refusalData{})
	}
	if err := paths.GuardAgentDirectory(ctx, target); err != nil {
		return nodeproto.SpaceWorkspaceResult{}, err
	}

	st, statErr := os.Lstat(target)
	switch {
	case statErr == nil:
		if st.Mode()&os.ModeSymlink != 0 {
			return nodeproto.SpaceWorkspaceResult{}, worktreeRefusal("space_path_unsafe", "Space workspace path is a symbolic link", refusalData{})
		}
		if !st.IsDir() {
			return nodeproto.SpaceWorkspaceResult{}, worktreeRefusal("space_path_conflict", "Space workspace path already exists and is not a directory", refusalData{})
		}
		fileID, err := FileID(target)
		if err != nil {
			return nodeproto.SpaceWorkspaceResult{}, worktreeRefusal("space_path_unsafe", fmt.Sprintf("cannot verify Space directory identity: %v", err), refusalData{})
		}
		owned, hasReceipt, err := verifyScratchReceipt(receiptPath, todoID, fileID)
		if err != nil {
			return nodeproto.SpaceWorkspaceResult{}, err
		}
		if hasReceipt && !owned {
			return nodeproto.SpaceWorkspaceResult{}, worktreeRefusal("space_identity_mismatch", "existing Space directory does not match managed ownership record", refusalData{})
		}
		if !owned {
			entries, err := os.ReadDir(target)
			if err != nil {
				return nodeproto.SpaceWorkspaceResult{}, fmt.Errorf("inspect existing Space directory: %w", err)
			}
			if len(entries) > 0 {
				return nodeproto.SpaceWorkspaceResult{}, worktreeRefusal("space_path_conflict", "existing Space directory is non-empty and unmanaged; refusing to reuse", refusalData{})
			}
		}
		if req.DryRun {
			return nodeproto.SpaceWorkspaceResult{Path: paths.VisiblePath(target), SpaceDir: paths.VisiblePath(spaceDir), TargetDir: visibleOptionalSpacePath(paths, targetDir)}, nil
		}
		if err := os.MkdirAll(metaDir, 0o700); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, fmt.Errorf("create Space metadata directory: %w", err)
		}
		if err := writeSpaceReceipt(receiptPath, req, target, spaceDir, fileID); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, fmt.Errorf("record Space workspace ownership: %w", err)
		}
		return nodeproto.SpaceWorkspaceResult{Path: paths.VisiblePath(target), SpaceDir: paths.VisiblePath(spaceDir), TargetDir: visibleOptionalSpacePath(paths, targetDir), Reused: true}, nil

	case errors.Is(statErr, os.ErrNotExist):
		if req.DryRun {
			return nodeproto.SpaceWorkspaceResult{Path: spaceVisiblePath(paths, state, root, target), SpaceDir: paths.VisiblePath(spaceDir), TargetDir: visibleOptionalSpacePath(paths, targetDir)}, nil
		}
		if err := os.MkdirAll(scope, 0o700); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, fmt.Errorf("create managed Space scope: %w", err)
		}
		if err := CheckManagedContainer(root, "managed Space-work root", "space_path_unsafe"); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, err
		}
		if err := CheckManagedContainer(scope, "managed Space scope directory", "space_path_unsafe"); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, err
		}
		if err := os.MkdirAll(metaDir, 0o700); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, fmt.Errorf("create Space metadata directory: %w", err)
		}
		if err := os.Mkdir(target, 0o700); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, fmt.Errorf("create managed Space directory: %w", err)
		}
		fileID, err := FileID(target)
		if err != nil {
			return nodeproto.SpaceWorkspaceResult{}, worktreeRefusal("space_path_unsafe", fmt.Sprintf("cannot verify created Space directory identity: %v", err), refusalData{})
		}
		if err := paths.GuardAgentDirectory(ctx, target); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, err
		}
		if err := writeSpaceReceipt(receiptPath, req, target, spaceDir, fileID); err != nil {
			return nodeproto.SpaceWorkspaceResult{}, fmt.Errorf("record Space workspace ownership: %w", err)
		}
		return nodeproto.SpaceWorkspaceResult{Path: paths.VisiblePath(target), SpaceDir: paths.VisiblePath(spaceDir), TargetDir: visibleOptionalSpacePath(paths, targetDir), Created: true}, nil

	default:
		return nodeproto.SpaceWorkspaceResult{}, fmt.Errorf("inspect Space workspace path: %w", statErr)
	}
}

// VerifySpaceDataDir resolves and validates the registered tracks/<slug> Space root inside the node data directory.
func (s *Service) VerifySpaceDataDir(state, slug, raw string, paths ManagedPathHost) (string, error) {
	dir := filepath.Clean(proto.ExpandHome(strings.TrimSpace(raw), s.home))
	if dir == "" || !filepath.IsAbs(dir) {
		return "", worktreeRefusal("space_dir_invalid", "Space directory must be an absolute path on this computer", refusalData{})
	}
	realDir, err := paths.RealPath(dir) // resolve and check the path before stat or any containment decision
	if err != nil {
		return "", worktreeRefusal("space_path_unsafe", fmt.Sprintf("cannot resolve Space directory: %v", err), refusalData{})
	}
	info, err := os.Stat(realDir)
	if err != nil || !info.IsDir() {
		return "", worktreeRefusal("space_dir_missing", "Space directory does not exist on the space host", refusalData{})
	}
	rel, err := filepath.Rel(state, realDir)
	if err != nil || rel == "." || filepath.IsAbs(rel) || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return "", worktreeRefusal("space_out_of_scope", "Space directory is outside this node's data directory", refusalData{})
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	if slug == identity.SpaceHealth {
		if len(parts) != 1 || !identity.IsManagerDirName(parts[0], identity.SpaceHealth) {
			return "", worktreeRefusal("space_out_of_scope", "the health Space root is the only accepted health directory", refusalData{})
		}
	} else {
		if len(parts) != 2 || !identity.IsManagerDirName(parts[0], "tracks") ||
			!identity.ValidTrackSlug(strings.ToLower(parts[1])) || !strings.EqualFold(parts[1], slug) {
			return "", worktreeRefusal("space_out_of_scope", "Space directory is not the registered tracks/<slug> root", refusalData{})
		}
	}
	if identity.IsMainAssistantDir(realDir) {
		return "", worktreeRefusal("space_out_of_scope", "the main assistant directory is not a Space data directory", refusalData{})
	}
	if told := identity.SpaceAt(realDir); told != "" && !strings.EqualFold(told, slug) {
		return "", worktreeRefusal("cross_space", "the directory belongs to another Space", refusalData{})
	}
	return realDir, nil
}

func ValidSpaceTargetSubpath(raw string) error {
	if raw == "" {
		return nil
	}
	clean := strings.ReplaceAll(raw, `\`, "/")
	if strings.HasPrefix(clean, "/") || spacePathClean(clean) != clean || clean == "." {
		return worktreeRefusal("space_target_unsafe", "Space target subpath must be a clean relative path", refusalData{})
	}
	for _, segment := range strings.Split(clean, "/") {
		switch strings.ToLower(segment) {
		case "..", ".space", ".claude", ".agents", "claude.md", "agents.md", "space.md":
			return worktreeRefusal("space_target_forbidden", "Space target subpath names protected assistant metadata or escapes the Space", refusalData{})
		}
	}
	return nil
}

func spacePathClean(p string) string {
	return filepath.ToSlash(filepath.Clean(filepath.FromSlash(p)))
}

func spacePathWithin(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel == "." || rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) && !filepath.IsAbs(rel)
}

// CheckManagedContainer verifies a managed directory has no symlink and is a real directory. A missing path is valid.
func CheckManagedContainer(path, label, code string) error {
	if err := managedworkspace.NoLinks(path); err != nil {
		return worktreeRefusal(code, fmt.Sprintf("%s contains a symbolic link or invalid path", label), refusalData{})
	}
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("inspect %s: %w", label, err)
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.IsDir() {
		return worktreeRefusal(code, fmt.Sprintf("%s is not a real directory", label), refusalData{})
	}
	return nil
}

func ensureScratchMetaDir(metaDir string) error {
	if err := os.MkdirAll(metaDir, 0o700); err != nil {
		return fmt.Errorf("create managed scratch metadata directory: %w", err)
	}
	return CheckManagedContainer(metaDir, "managed scratch metadata directory", "scratch_path_unsafe")
}

func verifyScratchReceipt(receiptPath, todoID, fileID string) (owned, exists bool, err error) {
	st, lerr := os.Lstat(receiptPath)
	if errors.Is(lerr, os.ErrNotExist) {
		return false, false, nil
	}
	if lerr != nil {
		return false, false, fmt.Errorf("inspect scratch ownership receipt: %w", lerr)
	}
	if st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular() {
		return false, true, worktreeRefusal("scratch_path_unsafe", "scratch ownership receipt is not a regular file", refusalData{})
	}
	raw, rerr := os.ReadFile(receiptPath)
	if rerr != nil {
		return false, true, fmt.Errorf("read scratch ownership receipt: %w", rerr)
	}
	var receipt scratchWorkspaceReceipt
	if json.Unmarshal(raw, &receipt) != nil {
		return false, true, worktreeRefusal("scratch_identity_mismatch", "scratch ownership receipt is corrupt", refusalData{})
	}
	if receipt.TodoID == todoID && receipt.FileID != "" && receipt.FileID == fileID {
		return true, true, nil
	}
	return false, true, nil
}

func writeScratchReceipt(receiptPath, todoID, target, fileID string) error {
	if st, err := os.Lstat(receiptPath); err == nil && (st.Mode()&os.ModeSymlink != 0 || !st.Mode().IsRegular()) {
		return worktreeRefusal("scratch_path_unsafe", "scratch ownership receipt is not a regular file", refusalData{})
	}
	return WriteReceipt(receiptPath, scratchWorkspaceReceipt{
		SchemaVersion: 1,
		TodoID:        todoID,
		Path:          target,
		FileID:        fileID,
		CreatedAt:     time.Now().UTC(),
	})
}

func writeSpaceReceipt(path string, req nodeproto.SpaceWorkspaceRequest, target, spaceDir, fileID string) error {
	return WriteReceipt(path, spaceWorkspaceReceipt{
		SchemaVersion: 1, TodoID: string(req.TodoID), Slug: req.Slug, Path: target, SpaceDir: spaceDir,
		TargetSubpath: req.TargetSubpath, Categories: strings.Join(req.Categories, ","),
		CategoriesKnown: req.CategoriesKnown, FileID: fileID, CreatedAt: time.Now().UTC(),
	})
}

func visibleScratchPath(paths ManagedPathHost, state, scratchRoot, target string) string {
	if _, err := os.Stat(target); err == nil {
		return paths.VisiblePath(target)
	}
	if _, err := os.Stat(scratchRoot); err == nil {
		return filepath.Join(paths.VisiblePath(scratchRoot), filepath.Base(target))
	}
	if _, err := os.Stat(state); err == nil {
		return filepath.Join(paths.VisiblePath(state), ScratchDirName, filepath.Base(target))
	}
	if h := paths.HomeSpelling(target); h != "" {
		return h
	}
	return target
}

func visibleOptionalSpacePath(paths ManagedPathHost, path string) string {
	if path == "" {
		return ""
	}
	return paths.VisiblePath(path)
}

func spaceVisiblePath(paths ManagedPathHost, state, root, target string) string {
	if _, err := os.Stat(target); err == nil {
		return paths.VisiblePath(target)
	}
	if _, err := os.Stat(root); err == nil {
		return filepath.Join(paths.VisiblePath(root), filepath.Base(filepath.Dir(target)), filepath.Base(target))
	}
	return target
}

// FirstPathSegment returns the first slash segment of a relative path.
func FirstPathSegment(rel string) string {
	if rel == "." || rel == "" || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	return strings.Split(filepath.ToSlash(rel), "/")[0]
}

func legacyScratchExists(legacyRoot, todoID string) bool {
	if _, err := os.Lstat(filepath.Join(legacyRoot, todoID)); err == nil {
		return true
	} else if !errors.Is(err, os.ErrNotExist) {
		return true
	}
	if _, err := os.Lstat(filepath.Join(legacyRoot, ScratchMetaDirName, todoID+".json")); err == nil {
		return true
	} else if !errors.Is(err, os.ErrNotExist) {
		return true
	}
	return false
}

// NoLinksBelow verifies every relative component under base is not a symlink or NTFS junction, without rejecting OS ancestors above base.
func NoLinksBelow(base, rel string) error {
	cur := base
	for _, seg := range strings.Split(filepath.ToSlash(rel), "/") {
		if seg == "" || seg == "." {
			continue
		}
		if seg == ".." {
			return errors.New("path escapes managed root")
		}
		cur = filepath.Join(cur, seg)
		st, err := os.Lstat(cur)
		if err != nil {
			return err
		}
		_, isLink, err := localpath.ReadPathLink(cur, st, false)
		if err != nil {
			return err
		}
		if isLink {
			return managedworkspace.ErrSymlink
		}
	}
	return nil
}
