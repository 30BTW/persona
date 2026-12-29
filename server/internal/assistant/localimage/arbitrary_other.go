//go:build !unix

package localimage

import (
	"cmp"
	"errors"
	"os"
	"path/filepath"
)

// openArbitraryResolved pins the resolved parent directory with os.OpenRoot, rejects a leaf
// symlink or non-regular entry before opening, and verifies via os.SameFile that the opened
// handle still matches the directory entry.
func openArbitraryResolved(resolvedAbs string) (*os.File, error) {
	clean := filepath.Clean(resolvedAbs)
	parent := filepath.Dir(clean)
	base := filepath.Base(clean)
	if !filepath.IsAbs(clean) || parent == clean || base == "" || base == "." {
		return nil, errNotRegularArbitrary
	}
	dir, err := os.OpenRoot(parent)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	before, err := dir.Lstat(base)
	if err != nil {
		return nil, err
	}
	if before.Mode()&os.ModeSymlink != 0 {
		return nil, errSymlinkArbitrary
	}
	if !before.Mode().IsRegular() {
		return nil, errNotRegularArbitrary
	}
	f, err := dir.Open(base)
	if err != nil {
		return nil, err
	}
	fi, statErr := f.Stat()
	after, afterErr := dir.Lstat(base)
	if statErr != nil || afterErr != nil || !after.Mode().IsRegular() || !os.SameFile(fi, before) || !os.SameFile(fi, after) {
		_ = f.Close()
		return nil, &arbitraryPathChangedError{err: cmp.Or(statErr, afterErr)}
	}
	return f, nil
}

func isSymlinkOpenError(err error) bool {
	return errors.Is(err, errSymlinkArbitrary)
}
