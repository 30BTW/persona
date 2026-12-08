package node

import (
	"os"
	"path/filepath"
	"strings"
)

// workspaceDiskCase spells each existing component of an absolute, clean path
// the way its directory stores it. On a case-insensitive volume (the default on
// macOS and Windows) "~/workspace" opens "~/Workspace", but Git reports the
// stored spelling, so a plan frozen with the typed spelling never compares
// equal to what Git says about it. Components that do not exist yet, and
// everything after a symbolic link, are kept as given: the path checks that
// run later must still see them.
func workspaceDiskCase(path string) string {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return path
	}
	vol := filepath.VolumeName(path)
	sep := string(filepath.Separator)
	out := vol + sep
	parts := strings.Split(strings.TrimPrefix(path[len(vol):], sep), sep)
	for i, part := range parts {
		if part == "" {
			continue
		}
		st, err := os.Lstat(filepath.Join(out, part))
		if err != nil {
			return filepath.Join(append([]string{out}, parts[i:]...)...)
		}
		out = filepath.Join(out, workspaceStoredName(out, part, st))
		if st.Mode()&os.ModeSymlink != 0 {
			return filepath.Join(append([]string{out}, parts[i+1:]...)...)
		}
	}
	return out
}

// workspaceStoredName is the entry of dir that is the same file as name. A
// case-sensitive volume has no such entry under a different spelling.
func workspaceStoredName(dir, name string, st os.FileInfo) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return name
	}
	for _, entry := range entries {
		if entry.Name() == name {
			return name
		}
	}
	for _, entry := range entries {
		if !strings.EqualFold(entry.Name(), name) {
			continue
		}
		if other, err := os.Lstat(filepath.Join(dir, entry.Name())); err == nil && os.SameFile(st, other) {
			return entry.Name()
		}
	}
	return name
}
