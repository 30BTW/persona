package kb

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// What the knowledge base takes on disk, for its stats (docs/assistant/knowledge.md "App API", GET /api/v1/kb/stats).

// diskUseCheckEvery is how many entries DiskUse walks between two looks at its context.
const diskUseCheckEvery = 1024

// DiskUse is the size of the files in the data directory, in bytes (what the files hold, not the blocks they take):
// files without the search index, index the search index's own (SearchIndexDir: a cache worked out from the files,
// which can be removed at any time). It walks the whole directory with a stat a file, so a caller keeps its answer a
// while. A file or directory it cannot read is left out, links are not followed, and a data directory that is not
// there yet holds nothing. When ctx ends it stops with ctx's error.
func (s *Store) DiskUse(ctx context.Context) (files, index int64, err error) {
	return s.DiskUseWithYield(ctx, nil)
}

// DiskUseWithYield walks the data directory like DiskUse and cooperatively invokes waitYield every diskUseCheckEvery
// entries so background disk measurements can yield to foreground searches and host I/O pressure.
func (s *Store) DiskUseWithYield(ctx context.Context, waitYield func(context.Context) error) (files, index int64, err error) {
	root := s.Dir
	search := s.searchDir() + string(filepath.Separator)
	n := 0
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if n++; n%diskUseCheckEvery == 0 {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			if waitYield != nil {
				if yerr := waitYield(ctx); yerr != nil {
					return yerr
				}
			}
		}
		if err != nil {
			if path == root {
				return err
			}
			return nil // unreadable: left out (a directory's other entries with it)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil // gone since the directory was read
		}
		if strings.HasPrefix(path, search) {
			index += info.Size()
		} else {
			files += info.Size()
		}
		return nil
	})
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return 0, 0, nil
	case err != nil:
		return 0, 0, err
	}
	return files, index, nil
}

// SearchIndexUpdated is when the search index on disk last took in a change: the time its manifest was written,
// which an update does whenever it read, dropped or merged anything (search_index_update.go's publish). Zero while
// there is no index.
func (s *Store) SearchIndexUpdated() time.Time {
	fi, err := os.Stat(filepath.Join(s.searchDir(), indexManifest))
	if err != nil {
		return time.Time{}
	}
	return fi.ModTime()
}
