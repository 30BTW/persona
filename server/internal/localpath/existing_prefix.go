package localpath

import "path/filepath"

// EvalExistingPrefix resolves symlinks in the longest existing prefix of path and rejoins the remaining tail so paths
// under a symlinked root (for example /var -> /private/var on macOS) match even before the target exists on disk.
func EvalExistingPrefix(path string) string {
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) {
		return ""
	}
	var tail []string
	cur := path
	for {
		if real, err := EvalPathLinks(cur); err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				real = filepath.Join(real, tail[i])
			}
			return real
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return ""
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}
