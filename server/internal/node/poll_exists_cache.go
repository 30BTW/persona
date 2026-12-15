package node

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	// A busy node can check thousands of rollout and App history paths per pass. Leave room for larger
	// working sets so a full pass does not evict the entries the next pass will need.
	pollExistsMax = 32768

	// One directory per polled session. Leave room for large sweeps while bounding entries that hold a slice of names.
	pollDirNamesMax = 1024

	// Some mounts or coarse timestamps can hide directory changes, so periodically recheck even a matching stamp.
	pollExistsMaxAge = 60 * time.Second
	pollExistsSettle = 2 * time.Second
	pollExistsOn     = runtime.GOOS == "darwin" || runtime.GOOS == "linux"
)

type pollExistsEntry struct {
	dir       os.FileInfo
	exists    bool
	info      os.FileInfo // non-nil only for settled, non-symlink regular files when exists is true
	checkedAt time.Time
}

type pollExistsCache struct {
	mu      sync.Mutex
	entries *lru[string, pollExistsEntry]
}

type pollDirNamesEntry struct {
	dir       os.FileInfo
	names     []string
	checkedAt time.Time
}

type pollDirNamesCache struct {
	mu      sync.Mutex
	entries *lru[string, pollDirNamesEntry]
}

func (n *Node) newPollListPass() *codexListPass {
	p := newCodexListPass()
	if pollExistsOn {
		p.pollExists = &n.pollExists
		p.pollExistsAt = time.Now()
		p.lstatPath = os.Lstat
		p.pollDirNames = &n.pollDirNames
		p.readDirNames = readDirNames
	}
	return p
}

// pathPresence reports the directory bit and any lookup error. The rollout and App history lookups accept any
// successful stat, while a known transcript path must be a non-directory.
func (p *codexListPass) pathPresence(path string) (isDir bool, err error) {
	if p != nil && p.pollExists != nil {
		if _, seen := p.stats[path]; !seen {
			dir, missing := p.settledPollParent(path)
			if missing {
				return false, os.ErrNotExist
			}
			if dir != nil {
				return p.pollPathPresence(path, dir)
			}
		}
	}
	info, err := p.stat(path)
	return err == nil && info.IsDir(), err
}

// settledPollParent returns a directory eligible for caching, or reports a missing parent for this pass alone.
func (p *codexListPass) settledPollParent(path string) (os.FileInfo, bool) {
	// Splitting a relative or unclean path could check a different directory than the kernel would traverse.
	if !cleanAbsolutePollPath(path) {
		return nil, false
	}
	dir, err := p.stat(filepath.Dir(path))
	if err != nil || !dir.IsDir() {
		return nil, errors.Is(err, os.ErrNotExist)
	}
	if !p.settledPollDir(dir) {
		return nil, false
	}
	return dir, false
}

func cleanAbsolutePollPath(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path
}

func (p *codexListPass) settledPollDir(dir os.FileInfo) bool {
	// Two changes can share a timestamp. Require the directory to have settled before the pass that observes it.
	changed := fileChangeTime(dir)
	return !changed.IsZero() && p.pollExistsAt.Sub(changed) > pollExistsSettle &&
		p.pollExistsAt.Sub(dir.ModTime()) > pollExistsSettle
}

func (p *codexListPass) settledPollFile(info os.FileInfo) bool {
	// Require the file's own mtime and ctime to have settled before caching its metadata across passes.
	changed := fileChangeTime(info)
	return !changed.IsZero() && p.pollExistsAt.Sub(changed) > pollExistsSettle &&
		p.pollExistsAt.Sub(info.ModTime()) > pollExistsSettle
}

func (p *codexListPass) samePollDir(cached, current os.FileInfo, checkedAt time.Time) bool {
	age := p.pollExistsAt.Sub(checkedAt)
	return age >= 0 && age < pollExistsMaxAge && os.SameFile(cached, current) &&
		cached.ModTime().Equal(current.ModTime()) && fileChangeTime(cached).Equal(fileChangeTime(current))
}

func (p *codexListPass) pollPathPresence(path string, dir os.FileInfo) (bool, error) {
	cache := p.pollExists
	cache.mu.Lock()
	var entry pollExistsEntry
	var hit bool
	if cache.entries != nil {
		entry, hit = cache.entries.get(path)
	}
	cache.mu.Unlock()
	if hit && p.samePollDir(entry.dir, dir, entry.checkedAt) {
		if entry.exists {
			return false, nil
		}
		return false, os.ErrNotExist
	}

	// A symlink's target can appear or disappear without changing this directory. Lstat distinguishes a missing
	// entry from a dangling link, and gives the same FileInfo as Stat for an ordinary file or directory.
	info, err := p.lstatPath(path)
	var cachedInfo os.FileInfo
	switch {
	case err == nil && info.Mode()&os.ModeSymlink == 0:
		p.stats[path] = codexStat{info: info}
		if info.IsDir() {
			return true, nil
		}
		if info.Mode().IsRegular() && p.settledPollFile(info) {
			cachedInfo = info
		}
	case errors.Is(err, os.ErrNotExist):
		// A missing entry can be reused under the same limits as a present file.
	default:
		info, err := p.stat(path)
		return err == nil && info.IsDir(), err
	}
	cache.mu.Lock()
	if cache.entries == nil {
		cache.entries = newLRU[string, pollExistsEntry](pollExistsMax)
	}
	cache.entries.put(path, pollExistsEntry{dir: dir, exists: err == nil, info: cachedInfo, checkedAt: p.pollExistsAt})
	cache.mu.Unlock()
	return false, err
}

// archiveStat returns FileInfo for a compressed Codex rollout archive (.jsonl.zst). Unlike an active .jsonl
// rollout, Codex does not append to a .jsonl.zst archive in place; compressing, replacing, renaming, or
// deleting one updates the parent directory's mtime and ctime, invalidating pollExists. Non-archive paths,
// non-polling passes, unsettled files or directories, symlinks, and entries past pollExistsMaxAge fall back
// to pass.stat.
func (p *codexListPass) archiveStat(path string) (os.FileInfo, error) {
	if p == nil || p.pollExists == nil || !strings.HasSuffix(path, ".jsonl.zst") {
		return p.stat(path)
	}
	if st, seen := p.stats[path]; seen {
		return st.info, st.err
	}
	dir, missing := p.settledPollParent(path)
	if missing {
		p.stats[path] = codexStat{err: os.ErrNotExist}
		return nil, os.ErrNotExist
	}
	if dir != nil {
		cache := p.pollExists
		cache.mu.Lock()
		var entry pollExistsEntry
		var hit bool
		if cache.entries != nil {
			entry, hit = cache.entries.get(path)
		}
		cache.mu.Unlock()
		if hit && p.samePollDir(entry.dir, dir, entry.checkedAt) {
			if !entry.exists {
				p.stats[path] = codexStat{err: os.ErrNotExist}
				return nil, os.ErrNotExist
			}
			if entry.info != nil {
				p.stats[path] = codexStat{info: entry.info}
				return entry.info, nil
			}
		}
		info, err := p.lstatPath(path)
		switch {
		case err == nil && info.Mode()&os.ModeSymlink == 0:
			p.stats[path] = codexStat{info: info}
			if !info.IsDir() {
				var cachedInfo os.FileInfo
				if info.Mode().IsRegular() && p.settledPollFile(info) {
					cachedInfo = info
				}
				cache.mu.Lock()
				if cache.entries == nil {
					cache.entries = newLRU[string, pollExistsEntry](pollExistsMax)
				}
				cache.entries.put(path, pollExistsEntry{dir: dir, exists: true, info: cachedInfo, checkedAt: p.pollExistsAt})
				cache.mu.Unlock()
			}
			return info, nil
		case errors.Is(err, os.ErrNotExist):
			p.stats[path] = codexStat{err: os.ErrNotExist}
			cache.mu.Lock()
			if cache.entries == nil {
				cache.entries = newLRU[string, pollExistsEntry](pollExistsMax)
			}
			cache.entries.put(path, pollExistsEntry{dir: dir, exists: false, checkedAt: p.pollExistsAt})
			cache.mu.Unlock()
			return nil, os.ErrNotExist
		}
	}
	return p.stat(path)
}

// dirNames lists sorted entry names, including any read before an error. Treat the returned slice as read-only.
// Directory stamps can validate the list of names only. File metadata and contents need their own lookups.
func (p *codexListPass) dirNames(dir string) ([]string, error) {
	stat, read := os.Stat, readDirNames
	var cache *pollDirNamesCache
	if p != nil && p.pollExists != nil {
		stat, read, cache = p.stat, p.readDirNames, p.pollDirNames
	}
	// Sample the stamp before reading so a concurrent change cannot tag old names with a newer stamp.
	info, err := stat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, &os.PathError{Op: "readdir", Path: dir, Err: syscall.ENOTDIR}
	}
	if cache == nil || !cleanAbsolutePollPath(dir) || !p.settledPollDir(info) {
		return read(dir)
	}
	cache.mu.Lock()
	var entry pollDirNamesEntry
	var hit bool
	if cache.entries != nil {
		entry, hit = cache.entries.get(dir)
	}
	cache.mu.Unlock()
	if hit && p.samePollDir(entry.dir, info, entry.checkedAt) {
		return entry.names, nil
	}

	names, err := read(dir)
	if err != nil {
		return names, err
	}
	cache.mu.Lock()
	if cache.entries == nil {
		cache.entries = newLRU[string, pollDirNamesEntry](pollDirNamesMax)
	}
	cache.entries.put(dir, pollDirNamesEntry{dir: info, names: names, checkedAt: p.pollExistsAt})
	cache.mu.Unlock()
	return names, nil
}

// readDirNames enumerates an already stat'ed directory the same way filepath.Glob does.
func readDirNames(dir string) ([]string, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	names, err := f.Readdirnames(-1)
	slices.Sort(names)
	return names, err
}
