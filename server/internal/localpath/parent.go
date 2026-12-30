package localpath

import "strings"

// DirHasParent reports whether dir lexically contains a ".." path component.
// filepath.Join cleans parent components before following symlinks, so callers
// keep those components during expansion and resolve symlinks before child
// lookups.
func DirHasParent(dir string) bool {
	if !strings.Contains(dir, "..") {
		return false
	}
	for i := 0; i < len(dir); {
		j := i
		for j < len(dir) && dir[j] != '/' && dir[j] != '\\' {
			j++
		}
		if dir[i:j] == ".." {
			return true
		}
		i = j + 1
	}
	return false
}
