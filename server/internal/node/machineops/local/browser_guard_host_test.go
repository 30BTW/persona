package local

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
)

// guardSecretRels is the home credential list the node path guard checks,
// shared by every guarded browser test host.
var guardSecretRels = slices.Concat(machinefile.SecretHomeDirs, machinefile.SecretHomeFiles)

// guardFold compares paths the way macOS/Windows default file systems do.
func guardFold(p string) string {
	return identity.FoldName(filepath.ToSlash(p))
}

// guardHomeRel is the folded path relative to home, matching the node's
// homeRel (home as written or with its links followed).
func guardHomeRel(p, home string) (string, bool) {
	if home == "" {
		return "", false
	}
	home = filepath.Clean(home)
	if rel, ok := strings.CutPrefix(p, guardFold(home)+"/"); ok {
		return rel, true
	}
	if real, err := localpath.EvalPathLinks(home); err == nil && real != home {
		if rel, ok := strings.CutPrefix(p, guardFold(real)+"/"); ok {
			return rel, true
		}
	}
	return "", false
}

// guardDataSecret mirrors the node's dataSecret classification for the state
// directory names the migrated machine-file tests place under home.
func guardDataSecret(rel string) bool {
	parts := strings.Split(rel, "/")
	if len(parts) > 0 && (parts[0] == "task-workspaces" || parts[0] == "repos") {
		return true
	}
	if len(parts) > 2 && parts[0] == "managers" {
		parts = parts[2:]
	}
	if slices.ContainsFunc(identity.DataSecretDirs, func(dir string) bool {
		d := strings.Split(dir, "/")
		return len(parts) >= len(d) && slices.Equal(parts[:len(d)], d)
	}) {
		return true
	}
	if len(parts) > 1 {
		return false
	}
	return identity.DataSecretName(parts[0])
}

// guardOffLimits mirrors the name-based node guard (pathguard.go offLimits)
// for the home, state-directory and data-directory cases the owner-package
// tests exercise. Agent-config and iCloud guards stay in the node integration
// suite.
func (h *browserTestHost) guardOffLimits(path string) error {
	p := guardFold(path)
	if machinefile.KeyNames[filepath.Base(p)] {
		return localpath.ErrOffLimits
	}
	// Every .persona/state directory component is a data folder.
	parts := strings.Split(p, "/")
	for i, part := range parts {
		if compat.IsStateDir(part) && guardDataSecret(strings.Join(parts[i+1:], "/")) {
			return localpath.ErrOffLimits
		}
	}
	// PERSONA_HOME / the default data directory, wherever it puts the folder.
	if dir := identity.DataDir(h.home); filepath.IsAbs(dir) {
		if rel, ok := strings.CutPrefix(p, guardFold(dir)+"/"); ok && guardDataSecret(rel) {
			return localpath.ErrOffLimits
		}
	}
	if h.home == "" {
		return nil
	}
	if localpath.HomeUnresolved(h.home, guardSecretRels) && localpath.NamedAnywhere(p, guardSecretRels) {
		return localpath.ErrOffLimits
	}
	rel, ok := guardHomeRel(p, h.home)
	if !ok {
		return nil
	}
	for _, d := range machinefile.SecretHomeDirs {
		d = guardFold(d)
		if rel == d || strings.HasPrefix(rel, d+"/") {
			return localpath.ErrOffLimits
		}
	}
	for _, f := range machinefile.SecretHomeFiles {
		if rel == guardFold(f) {
			return localpath.ErrOffLimits
		}
	}
	return nil
}

// guardClimbsMissing mirrors node.errClimbsMissing: a remainder that climbs
// out of a missing component cannot be checked, so it is off limits.
type guardClimbsMissing struct{}

func (guardClimbsMissing) Error() string {
	return "the path climbs (..) out of a folder that is not there, so where it leads cannot be checked"
}

func (guardClimbsMissing) Is(target error) bool { return target == localpath.ErrOffLimits }

// guardedRealPath follows links component by component, checking the guard
// before each lookup, like Node.realPath.
func (h *browserTestHost) guardedRealPath(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("path is not absolute: %s", path)
	}
	if err := h.guardOffLimits(path); err != nil {
		return "", err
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
		if err := h.guardOffLimits(next); err != nil {
			return "", err
		}
		st, err := os.Lstat(next)
		if err != nil {
			if slices.Contains(pending, "..") {
				return "", fmt.Errorf("%w: %s", guardClimbsMissing{}, next)
			}
			rest := filepath.Join(append([]string{next}, pending...)...)
			if err := h.guardOffLimits(rest); err != nil {
				return "", err
			}
			return rest, err
		}
		target, isLink, err := localpath.ReadPathLink(next, st, len(pending) == 0)
		if err != nil {
			return "", err
		}
		if !isLink {
			if localpath.IsProtected(st, h.home, guardSecretRels) {
				return "", localpath.ErrOffLimits
			}
			done = next
			continue
		}
		if h.secretBehind != nil && h.secretBehind(next) {
			return "", localpath.ErrOffLimits
		}
		if links++; links > localpath.MaxLinks {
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
