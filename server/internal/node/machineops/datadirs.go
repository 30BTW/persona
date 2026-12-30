package machineops

import (
	"path/filepath"
	"sync"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
)

// DataDirs caches this node's data folder (folded, as written and with its links followed),
// looked up once because path guards consult it for every path component.
type DataDirs struct {
	once sync.Once
	dirs []string
}

// Get returns the folded data directories for home, following symlinks once. A node without an
// absolute data dir returns an empty list.
func (d *DataDirs) Get(home string) []string {
	d.once.Do(func() {
		dir := identity.DataDir(home)
		if !filepath.IsAbs(dir) {
			return
		}
		dir = filepath.Clean(dir)
		first := foldPath(dir)
		d.dirs = []string{first}
		if real := localpath.EvalExistingPrefix(dir); real != "" {
			if folded := foldPath(real); folded != first {
				d.dirs = append(d.dirs, folded)
			}
		}
	})
	return d.dirs
}

func foldPath(p string) string { return identity.FoldName(filepath.ToSlash(p)) }
