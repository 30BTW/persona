package machineops

import (
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
)

// WorkDirs returns the folded, validated optional PERSONA_WORK_DIR root (plus
// its resolved spelling if any) when configured and distinct from the state dir.
// When unset, it returns (nil, nil). Invalid configurations fail closed.
func WorkDirs(home, stateDir string) ([]string, error) {
	if stateDir == "" {
		stateDir = identity.DataDir(home)
	}
	dir, configured, err := identity.WorkDirForState(home, stateDir)
	if err != nil {
		return nil, err
	}
	if !configured || !filepath.IsAbs(dir) {
		return nil, nil
	}
	dir = filepath.Clean(dir)
	first := foldPath(dir)
	dirs := []string{first}
	if real := localpath.EvalExistingPrefix(dir); real != "" {
		if folded := foldPath(real); folded != first {
			dirs = append(dirs, folded)
		}
	}
	return dirs, nil
}

// InWorkDirs returns folded path suffixes relative to the configured work root.
func InWorkDirs(foldedPath, home, stateDir string) []string {
	dirs, err := WorkDirs(home, stateDir)
	if err != nil {
		return nil
	}
	var rels []string
	for _, dir := range dirs {
		if rel, ok := strings.CutPrefix(foldedPath, dir+"/"); ok {
			rels = append(rels, rel)
		}
	}
	return rels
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

// IsConfiguredWorkScratch reports whether foldedPath points to <workDir>/scratch
// or a descendant of it for a valid configured PERSONA_WORK_DIR.
func IsConfiguredWorkScratch(foldedPath, home, stateDir string) bool {
	dirs, err := WorkDirs(home, stateDir)
	if err != nil || len(dirs) == 0 {
		return false
	}
	for _, dir := range dirs {
		if IsDataDirScratch(foldedPath, dir) {
			return true
		}
	}
	return false
}

// IsInConfiguredWorkDir reports whether foldedPath is equal to or inside a valid
// configured PERSONA_WORK_DIR.
func IsInConfiguredWorkDir(foldedPath, home, stateDir string) bool {
	dirs, err := WorkDirs(home, stateDir)
	if err != nil || len(dirs) == 0 {
		return false
	}
	for _, dir := range dirs {
		if foldedPath == dir || strings.HasPrefix(foldedPath, dir+"/") {
			return true
		}
	}
	return false
}

// HasProtectedWorkDescendant reports whether foldedPath is equal to, contains,
// or targets the scratch root of a valid configured PERSONA_WORK_DIR.
func HasProtectedWorkDescendant(foldedPath, rel string, hasRel bool, home, stateDir string, homeRelFn func(string, string) (string, bool)) bool {
	dirs, err := WorkDirs(home, stateDir)
	if err != nil || len(dirs) == 0 {
		return false
	}
	for _, dir := range dirs {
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

// StateAndWorkDirs returns the node's state directories plus the validated
// PERSONA_WORK_DIR when configured.
func StateAndWorkDirs(home, stateDir string) []string {
	dataDir := identity.DataDir(home)
	dirs := []string{stateDir, dataDir}
	if wd, configured, err := identity.WorkDirForState(home, effectiveStateDir(stateDir, dataDir)); err == nil && configured {
		dirs = append(dirs, wd)
	}
	return dirs
}

func effectiveStateDir(stateDir, dataDir string) string {
	if strings.TrimSpace(stateDir) != "" {
		return stateDir
	}
	return dataDir
}
