package historyadapt

import (
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/nwverse/persona/sdk/go/history"
)

func stagedImage(path string) (history.Media, bool) {
	const limit = ((history.ArchiveMediaMost+2)/3)*4 + 4096
	fi, err := os.Lstat(path)
	if err != nil || !fi.Mode().IsRegular() || fi.Size() > limit {
		return history.Media{}, false
	}
	f, err := os.Open(path)
	if err != nil {
		return history.Media{}, false
	}
	defer f.Close()
	actual, err := f.Stat()
	if err != nil || !os.SameFile(fi, actual) {
		return history.Media{}, false
	}
	var m history.Media
	err = json.NewDecoder(io.LimitReader(f, limit)).Decode(&m)
	return m, err == nil && history.HistoryImageAllowed(m)
}

func pruneMediaStaging(data string, now time.Time, budget int64) error {
	root := filepath.Join(data, "history", "media-staging")
	entries, err := os.ReadDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	type stagedFile struct {
		name string
		mod  time.Time
		size int64
	}
	var files []stagedFile
	var total int64
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		name := e.Name()
		if strings.HasPrefix(name, ".") { // writeFileAtomic's ".<base>.*.tmp" leftovers
			_ = os.Remove(filepath.Join(root, name))
			continue
		}
		files = append(files, stagedFile{name: name, mod: info.ModTime(), size: info.Size()})
		total += info.Size()
	}
	var live []stagedFile
	for _, f := range files {
		if now.Sub(f.mod) > 24*time.Hour {
			_ = os.Remove(filepath.Join(root, f.name))
			total -= f.size
			continue
		}
		live = append(live, f)
	}
	sort.Slice(live, func(i, j int) bool { return live[i].mod.Before(live[j].mod) })
	for _, f := range live {
		if total <= budget {
			break
		}
		_ = os.Remove(filepath.Join(root, f.name))
		total -= f.size
	}
	return nil
}
