package workspace

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/localpath"
)

// ErrAssistantMigrationDenied means a migration path is not the trusted manager's own assistant directory.
var ErrAssistantMigrationDenied = errors.New("assistant migration path is outside the trusted assistant directory")

// assistantMigrationPolicy binds the owner-confirmed migration exception to one manager. managerID is the node's
// current trusted identity: nil is unknown and denies everything; "" is the explicitly unowned/default manager.
type assistantMigrationPolicy struct {
	managerID *string
	dataDirs  []string
}

func migrationFold(path string) string {
	return identity.FoldName(filepath.ToSlash(filepath.Clean(path)))
}

// Allows reports whether path is the expected assistant directory or one of its descendants. Paths are compared by
// path component, not by a string prefix that would also accept assistant-m-other-evil.
func (p assistantMigrationPolicy) allows(path string) bool {
	if p.managerID == nil {
		return false
	}
	name := identity.AssistantDirName(*p.managerID)
	if name == "" || name != filepath.Base(name) || strings.ContainsAny(name, `/\`) {
		return false
	}
	value := migrationFold(path)
	name = identity.FoldName(name)
	for _, dir := range p.dataDirs {
		if strings.TrimSpace(dir) == "" {
			continue
		}
		root := strings.TrimSuffix(migrationFold(dir), "/") + "/" + name
		if value == root || strings.HasPrefix(value, root+"/") {
			return true
		}
	}
	return false
}

// Check validates an absolute target and its resolved physical path. A final link is never accepted, including one
// that points inside the expected directory. resolve is Node.realPath: a missing final component is allowed only
// when the resolver returns its physical parent and fs.ErrNotExist; every other resolution failure fails closed.
func (p assistantMigrationPolicy) check(path string, resolve func(string) (string, error)) error {
	if !p.allows(path) {
		return ErrAssistantMigrationDenied
	}
	if st, err := os.Lstat(path); err == nil {
		if st.Mode()&os.ModeSymlink != 0 {
			return ErrAssistantMigrationDenied
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if resolve == nil {
		return ErrAssistantMigrationDenied
	}
	resolved, err := resolve(path)
	if err != nil && (!errors.Is(err, fs.ErrNotExist) || resolved == "") {
		return err
	}
	if !p.allows(resolved) {
		return ErrAssistantMigrationDenied
	}
	return nil
}

// CheckAssistantMigrationPath validates path against the node's current trusted manager identity and its resolved
// physical path. See assistantMigrationPolicy.check for the fail-closed resolution rules.
func CheckAssistantMigrationPath(managerID *string, dataDirs []string, path string,
	resolve func(string) (string, error)) error {
	return assistantMigrationPolicy{managerID: managerID, dataDirs: dataDirs}.check(path, resolve)
}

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
		if real, err := localpath.EvalPathLinks(cur); err == nil {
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

// RenameUpload publishes a completed upload. noReplace is for migration uploads, whose destination was not created
// as an O_EXCL reservation: it uses the atomic no-replace rename and deliberately has no racy fallback. On a platform
// without that primitive it returns ErrNoReplaceRename and leaves the source and destination untouched.
func RenameUpload(from, to string, noReplace bool) error {
	if noReplace {
		return RenameNoReplace(from, to)
	}
	return os.Rename(from, to)
}
