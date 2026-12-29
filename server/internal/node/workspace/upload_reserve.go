package workspace

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/localpath"
)

// ReserveNumbered creates an empty file for name in dir, or with keep the first free "stem 2.ext", "stem 3.ext"…
// as Finder names a copy; without keep a taken name is CodeExists.
func ReserveNumbered(dir, name string, keep bool) (string, error) {
	return ReserveNumberedChecked(dir, name, keep, nil)
}

// ReserveNumberedChecked is ReserveNumbered with a final-path guard. With create=false it only chooses a free name
// and leaves it absent, for a later atomic no-replace rename.
func ReserveNumberedChecked(dir, name string, keep bool, check func(string) error, create ...bool) (string, error) {
	reserve := len(create) == 0 || create[0]
	stem, ext := SplitUploadName(name)
	for i := 1; i < 1000; i++ {
		n := name
		if i > 1 {
			n = fmt.Sprintf("%s %d%s", stem, i, ext)
		}
		p := localpath.LongPath(filepath.Join(dir, n))
		if check != nil {
			if err := check(p); err != nil {
				if i == 1 || !keep {
					return "", err
				}
				continue
			}
		}
		var err error
		if reserve {
			var f *os.File
			f, err = os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
			if err == nil {
				_ = f.Close()
				return p, nil
			}
		} else {
			_, err = os.Lstat(p)
			if errors.Is(err, os.ErrNotExist) {
				return p, nil
			}
			if err == nil {
				err = os.ErrExist
			}
		}
		if !errors.Is(err, os.ErrExist) {
			return "", err
		}
		if !keep {
			return "", errExists(name)
		}
	}
	return "", fmt.Errorf("no free name for %s", name)
}
