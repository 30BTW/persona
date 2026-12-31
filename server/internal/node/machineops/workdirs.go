package machineops

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/proto"
)

// WorkRoots caches this node's optional work root resolution (from
// PERSONA_WORK_DIR env or <state>/work-dir.json, env taking precedence) and
// startup-pinned legacy control-directory decisions once per node, matching
// DataDirs so path guards never hit the filesystem or re-validate on hot paths.
type WorkRoots struct {
	once         sync.Once
	mu           sync.Mutex
	raw          string
	rawSet       bool
	source       proto.WorkDirSource
	errCode      proto.WorkDirErrorCode
	dir          string
	rawDir       string
	dirs         []string
	stateAndWork []string
	err          error
	legacyTW     bool
	legacyRepos  bool
}

func (r *WorkRoots) init(home, stateDir string) {
	r.once.Do(func() {
		dataDir := identity.DataDir(home)
		effState := effectiveStateDir(stateDir, dataDir)
		base := []string{stateDir, dataDir}
		if raw, ok := identity.LookupEnv(identity.WorkDirEnv); ok {
			r.rawSet = true
			r.raw = raw
			r.source = proto.WorkDirSourceEnvironment
			clean, err := identity.ValidateWorkDirPathWithResolver(raw, home, effState, localpath.EvalExistingPrefix)
			if err != nil {
				r.setFailed(base, raw, proto.WorkDirErrInvalidPath, err)
				return
			}
			r.setValid(base, effState, clean)
			return
		}
		saved, exists, errCode, err := readWorkDirSettingFile(effState)
		if err != nil {
			r.source = proto.WorkDirSourceSetting
			r.raw = saved
			r.setFailed(base, saved, errCode, err)
			return
		}
		if !exists || saved == "" {
			r.source = proto.WorkDirSourceDefault
			r.stateAndWork = base
			return
		}
		r.raw = saved
		r.source = proto.WorkDirSourceSetting
		clean, errCode, err := validateSettingWorkDir(saved, home, effState, false, true, nil)
		if err != nil {
			r.setFailed(base, saved, errCode, err)
			return
		}
		r.setValid(base, effState, clean)
	})
}

func (r *WorkRoots) setValid(base []string, effState, clean string) {
	r.dir = clean
	r.rawDir = clean
	r.errCode = ""
	r.err = nil
	first := foldPath(clean)
	r.dirs = []string{first}
	if real := localpath.EvalExistingPrefix(clean); real != "" {
		if folded := foldPath(real); folded != first {
			r.dirs = append(r.dirs, folded)
		}
	}
	r.stateAndWork = append(append([]string{}, base...), clean)
	r.legacyTW = DirNonEmpty(filepath.Join(effState, "task-workspaces"))
	r.legacyRepos = DirNonEmpty(filepath.Join(effState, "repos"))
}

func (r *WorkRoots) setFailed(base []string, raw string, errCode proto.WorkDirErrorCode, err error) {
	r.errCode = errCode
	r.err = err
	r.dir = ""
	r.rawDir = ""
	r.dirs = nil
	r.legacyTW, r.legacyRepos = false, false
	// Fail closed: keep any usable raw absolute spelling in r.dirs so
	// pathguard/writeguard/read-outside/storage guards still block paths under
	// it, while leaving r.dir empty so scratch writability is never granted.
	if cand := strings.TrimSpace(raw); cand != "" && filepath.IsAbs(cand) {
		clean := filepath.Clean(cand)
		r.rawDir = clean
		folded := foldPath(clean)
		r.dirs = []string{folded}
		if real := localpath.EvalExistingPrefix(clean); real != "" {
			if foldedReal := foldPath(real); foldedReal != folded {
				r.dirs = append(r.dirs, foldedReal)
			}
		}
		r.stateAndWork = append(append([]string{}, base...), clean)
	} else {
		r.stateAndWork = append([]string{}, base...)
	}
}

// DirNonEmpty reports whether path exists and either holds at least one entry
// or cannot be read (treated as non-empty so existing state is never abandoned).
func DirNonEmpty(path string) bool {
	entries, err := os.ReadDir(path)
	if errors.Is(err, os.ErrNotExist) {
		return false
	}
	return err != nil || len(entries) > 0
}

// Dir returns the validated work root ("" when unset or invalid) and any error.
func (r *WorkRoots) Dir(home, stateDir string) (string, error) {
	r.init(home, stateDir)
	return r.dir, r.err
}

// DirForStartup returns the validated work root for node.New. Invalid
// PERSONA_WORK_DIR env values hard-fail startup; invalid <state>/work-dir.json
// values return nil error so the node starts degraded, blocks new managed work
// directories via Dir/Err, reports error_code, and stays remotely recoverable.
// A path rejected by offLimits is fatal when it comes from the environment and
// degrades the same recoverable way when it was saved in work-dir.json, so the
// remote machine.work_dir.set recovery endpoint stays reachable.
func (r *WorkRoots) DirForStartup(home, stateDir string, offLimits func(string) error) (string, error) {
	r.init(home, stateDir)
	r.mu.Lock()
	if offLimits != nil && r.dir != "" && workDirOffLimits(r.dir, offLimits) != nil {
		base := []string{stateDir, identity.DataDir(home)}
		err := fmt.Errorf("%w: path is off-limits", identity.ErrWorkDirInvalid)
		r.setFailed(base, r.raw, proto.WorkDirErrInvalidPath, err)
	}
	dir, err, source := r.dir, r.err, r.source
	r.mu.Unlock()
	if source == proto.WorkDirSourceEnvironment {
		return dir, err
	}
	return dir, nil
}

func workDirOffLimits(dir string, offLimits func(string) error) error {
	if err := offLimits(dir); err != nil {
		return err
	}
	if real := localpath.EvalExistingPrefix(dir); real != "" && foldPath(real) != foldPath(dir) {
		return offLimits(real)
	}
	return nil
}

// Err returns the cached validation error, if any.
func (r *WorkRoots) Err(home, stateDir string) error {
	r.init(home, stateDir)
	return r.err
}

// LegacyControls reports whether task-workspaces/ or repos/ were pinned to the
// state directory at startup because non-empty legacy directories already existed.
func (r *WorkRoots) LegacyControls(home, stateDir string) (taskWorkspaces, repos bool) {
	r.init(home, stateDir)
	return r.legacyTW, r.legacyRepos
}

// Dirs returns the cached folded work directories and any validation error.
func (r *WorkRoots) Dirs(home, stateDir string) ([]string, error) {
	r.init(home, stateDir)
	return r.dirs, r.err
}

// InWorkDirs returns folded path suffixes relative to the cached work root.
// When validation failed, failed is true for paths under the configured (or
// best-effort recovered) raw absolute root so callers fail closed without
// returning nil. With no recoverable root, a managed subtree component
// (task-workspaces/ or repos/) is still reported as a failed match.
func (r *WorkRoots) InWorkDirs(foldedPath, home, stateDir string) (rels []string, failed bool) {
	r.init(home, stateDir)
	if len(r.dirs) == 0 {
		if r.err != nil {
			if rel, ok := managedWorkTreeRel(foldedPath); ok {
				return []string{rel}, true
			}
		}
		return nil, false
	}
	for _, dir := range r.dirs {
		if rel, ok := strings.CutPrefix(foldedPath, dir+"/"); ok {
			rels = append(rels, rel)
		}
	}
	if r.err != nil && len(rels) > 0 {
		return rels, true
	}
	return rels, false
}

// IsConfiguredWorkScratch reports whether foldedPath points to <workDir>/scratch
// or a descendant of it for a valid configured PERSONA_WORK_DIR.
func (r *WorkRoots) IsConfiguredWorkScratch(foldedPath, home, stateDir string) bool {
	r.init(home, stateDir)
	if r.err != nil || r.dir == "" {
		return false
	}
	for _, dir := range r.dirs {
		if IsDataDirScratch(foldedPath, dir) {
			return true
		}
	}
	return false
}

// IsInConfiguredWorkDir reports whether foldedPath is equal to or inside a
// configured PERSONA_WORK_DIR (including a failed raw absolute config). While
// validation has failed with no recoverable root, managed subtree components
// are conservatively treated as inside a configured work directory.
func (r *WorkRoots) IsInConfiguredWorkDir(foldedPath, home, stateDir string) bool {
	r.init(home, stateDir)
	for _, dir := range r.dirs {
		if foldedPath == dir || strings.HasPrefix(foldedPath, dir+"/") {
			return true
		}
	}
	if len(r.dirs) == 0 && r.err != nil {
		_, ok := managedWorkTreeRel(foldedPath)
		return ok
	}
	return false
}

// HasProtectedWorkDescendant reports whether foldedPath is equal to, contains,
// or targets the scratch root of a configured PERSONA_WORK_DIR. While
// validation has failed with no recoverable root, managed subtree components
// are conservatively treated as protected.
func (r *WorkRoots) HasProtectedWorkDescendant(foldedPath, rel string, hasRel bool, home, stateDir string, homeRelFn func(string, string) (string, bool)) bool {
	r.init(home, stateDir)
	if len(r.dirs) == 0 && r.err != nil {
		if _, ok := managedWorkTreeRel(foldedPath); ok {
			return true
		}
	}
	for _, dir := range r.dirs {
		if dir == foldedPath || strings.HasPrefix(dir, foldedPath+"/") || IsDataDirScratchRoot(foldedPath, dir) {
			return true
		}
		if hasRel && homeRelFn != nil {
			if drel, ok := homeRelFn(dir, home); ok {
				if drel == rel || strings.HasPrefix(drel, rel+"/") || IsDataDirScratchRoot(rel, drel) {
					return true
				}
			}
		}
	}
	return false
}

// StateAndWorkDirs returns the cached slice (capacity-clipped so callers
// cannot overwrite the shared backing array via append) of state directories
// plus the configured work root (or raw absolute candidate when validation failed).
func (r *WorkRoots) StateAndWorkDirs(home, stateDir string) []string {
	r.init(home, stateDir)
	return slices.Clip(r.stateAndWork)
}

// StorageWorkDir returns the path the storage usage map must protect as Persona
// data: the validated work root, or the retained raw absolute root when startup
// validation failed. When validation failed with no recoverable raw root,
// failClosed is true so storage checks and trash mutations refuse everything.
func (r *WorkRoots) StorageWorkDir(home, stateDir string) (dir string, failClosed bool) {
	r.init(home, stateDir)
	if r.err != nil {
		if r.rawDir != "" {
			return r.rawDir, false
		}
		return "", true
	}
	return r.dir, false
}

// managedWorkTreeRel reports the suffix starting at the first managed work
// subtree component (task-workspaces/ or repos/) of a folded path.
func managedWorkTreeRel(foldedPath string) (string, bool) {
	parts := strings.Split(foldedPath, "/")
	for i, part := range parts {
		if part == "task-workspaces" || part == "repos" {
			return strings.Join(parts[i:], "/"), true
		}
	}
	return "", false
}

// WorkSecret reports whether rel (relative to a configured work root) enters
// internal control directories that must stay off-limits to remote file reads.
func WorkSecret(rel string) bool {
	parts := strings.Split(rel, "/")
	return len(parts) > 0 && (parts[0] == "task-workspaces" || parts[0] == "repos")
}

// IsPersonaScratchRel reports whether a home-relative folded path is under
// .persona/scratch or the legacy state dir's scratch subtree.
func IsPersonaScratchRel(rel string) bool {
	for _, stateDir := range []string{".persona", strings.ToLower(compat.StateDir)} {
		scratch := stateDir + "/scratch"
		if rel == scratch || strings.HasPrefix(rel, scratch+"/") {
			return true
		}
	}
	return false
}

// IsPersonaScratchRoot reports whether a home-relative folded path is the
// scratch root directory itself under .persona or the legacy state dir.
func IsPersonaScratchRoot(rel string) bool {
	for _, stateDir := range []string{".persona", strings.ToLower(compat.StateDir)} {
		if rel == stateDir+"/scratch" {
			return true
		}
	}
	return false
}

// IsDataDirScratch reports whether p is dir/scratch or a descendant of it.
func IsDataDirScratch(p, dir string) bool {
	scratch := dir + "/scratch"
	return p == scratch || strings.HasPrefix(p, scratch+"/")
}

// IsDataDirScratchRoot reports whether p is dir/scratch itself.
func IsDataDirScratchRoot(p, dir string) bool {
	return p == dir+"/scratch"
}

func effectiveStateDir(stateDir, dataDir string) string {
	if strings.TrimSpace(stateDir) != "" {
		return stateDir
	}
	return dataDir
}
