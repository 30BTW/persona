// Wave 12-2 guest directory resolution: the state-root spellings and
// prepared-directory rules the node keeps its own dir/home fields for. The
// node root keeps the Node methods as thin forwards; this package holds the
// filesystem and compatibility logic behind plain dir/home arguments.
package assistant

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/compat"
)

// W122GuestCustomDataDir reports whether dir is a data root of its own
// (PERSONA_HOME), rather than one of the default state-directory spellings.
func W122GuestCustomDataDir(dir, home string) bool {
	if dir == "" {
		return false
	}
	d := filepath.Clean(dir)
	return d != filepath.Join(home, ".persona") && d != filepath.Join(home, compat.StateDir)
}

// W122GuestStateRoot returns the state directory the node runs in: a custom data
// dir as given, otherwise the default spelling that is a directory and the
// same file as dir. A missing or non-matching dir is returned cleaned.
func W122GuestStateRoot(dir, home string) string {
	d := filepath.Clean(dir)
	if W122GuestCustomDataDir(dir, home) {
		return d
	}
	want, err := os.Stat(d)
	if err != nil {
		return d
	}
	for _, name := range []string{".persona", compat.StateDir} {
		p := filepath.Join(home, name)
		if st, err := os.Lstat(p); err == nil && st.IsDir() && os.SameFile(st, want) {
			return p
		}
	}
	return d
}

// W122GuestAssistantDirOf maps a hub-relative assistant path to the node's state
// directory spelling, falling back to HOME for an unknown subpath.
func W122GuestAssistantDirOf(dir, home, rel string) string {
	sub, ok := compat.StateSubpath(filepath.ToSlash(rel))
	if !ok || dir == "" {
		return filepath.Join(home, rel)
	}
	return filepath.Join(W122GuestStateRoot(dir, home), filepath.FromSlash(sub))
}

// W122GuestPreparedDir resolves a prepared guest directory and refuses to create
// it when the state root itself is absent.
func W122GuestPreparedDir(dir, home, rel string) (string, error) {
	dirOut := W122GuestAssistantDirOf(dir, home, rel)
	if _, ok := compat.StateSubpath(filepath.ToSlash(rel)); ok && dir != "" {
		root := W122GuestStateRoot(dir, home)
		if st, err := os.Stat(root); err != nil || !st.IsDir() {
			return "", fmt.Errorf("the state directory %s is not there: not making the assistant's directory in a new one", root)
		}
	}
	return dirOut, nil
}
