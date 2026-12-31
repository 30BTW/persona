// Quota-scope key composition. The node resolves the physical path (symlinks) and absolute-path
// admission; the opaque hashed scope itself is pure.

package usagequota

import (
	"path/filepath"
	"slices"

	"github.com/nwverse/persona/server/internal/proto"
)

// ProfileScopeKey builds "<agent>:<sha256(physical directory)>" for a resolved absolute profile
// directory. The caller has already required the directory to be absolute and resolved symlinks.
func ProfileScopeKey(agent, physicalDir string) string {
	return agent + ":" + HashKey(physicalDir)
}

// ProfileScopeForDir admits only absolute profile directories and canonicalizes
// them with the host's path resolver before composing the opaque scope. A
// relative or empty directory yields "" (the launcher-scoped path is kept).
func ProfileScopeForDir(agent, dir string, resolvePath func(string) string) string {
	if !filepath.IsAbs(dir) {
		return ""
	}
	if resolvePath != nil {
		dir = resolvePath(dir)
	}
	return ProfileScopeKey(agent, dir)
}

// LauncherQuotaScopes fills QuotaScope for Claude profile launchers whose scope is not already set.
// Only configuration known to select a profile is populated; dynamic shell wrappers stay on the
// launcher-scoped path until they can identify a profile. resolvePath canonicalizes an absolute
// profile directory (e.g. symlink resolution); when nil, ConfigDir is hashed as-is.
func LauncherQuotaScopes(list []proto.Launcher, resolvePath func(string) string) []proto.Launcher {
	list = slices.Clone(list)
	for i := range list {
		l := &list[i]
		if l.QuotaScope != "" {
			continue
		}
		if l.Agent == "" && l.BaseURL == "" && filepath.IsAbs(l.ConfigDir) {
			dir := l.ConfigDir
			if resolvePath != nil {
				dir = resolvePath(dir)
			}
			l.QuotaScope = ProfileScopeKey("claude", dir)
		}
	}
	return list
}
