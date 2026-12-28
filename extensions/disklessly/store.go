package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona-extensions/pluginkit"
)

const stateFile = "disklessly_state.json"

// coldDir holds one cold-index file per machine, so the state file stays small and a catalog is
// read only by the views and tools that use it.
const coldDir = "disklessly_cold"

// store keeps the State in <dir>/disklessly_state.json, shared between the extension the hub runs
// and `disklessly mcp` the assistant runs. Every read reloads the file; every write holds an exclusive
// flock on <dir>/.disklessly.lock and writes via temporary file + rename.
type store struct {
	mu      sync.Mutex
	dir     string
	homeDir string
	mem     []byte
	memCold map[string][]byte
	seen    stamp
	// coldCache keeps parsed cold indexes by file stamp; callers get clones.
	coldCache   map[string]coldCached
	now         func() time.Time
	shellChecks map[string]shellCheckResult
}

type shellCheckResult struct {
	ok bool
	at time.Time
}

// Cache the read-only echo probe across renders, including failures so a refresh
// cannot repeatedly block on an unavailable host. No shell output means no management.
func (s *store) checkShell(m *Machine) bool {
	key := connectionKey(cmp.Or(m.Hostname, m.Host), m.Port, m.User) + "\x00" + m.IdentityFile
	now := s.now()
	if old, ok := s.shellChecks[key]; ok && now.Sub(old.at) < time.Minute {
		return old.ok
	}
	const marker = "disklessly-shell-probe"
	out, err := DefaultRunner(context.Background(), m, "echo "+marker+"\n", 5*time.Second)
	ok := false
	if err == nil {
		for _, line := range strings.Split(out, "\n") {
			if strings.TrimSpace(line) == marker {
				ok = true
			}
		}
	}
	if s.shellChecks == nil {
		s.shellChecks = map[string]shellCheckResult{}
	}
	s.shellChecks[key] = shellCheckResult{ok, now}
	return ok
}

type stamp struct {
	mod  time.Time
	size int64
}

func newStore(dir string) *store {
	home, _ := os.UserHomeDir()
	return &store{dir: dir, homeDir: home, now: time.Now}
}

func (s *store) path() string { return filepath.Join(s.dir, stateFile) }

type coldCached struct {
	at  stamp
	raw []byte
	cat *ColdCatalog
}

// coldPath returns the confined path of one machine's cold index. The machine
// id is escaped to a single filename segment (preserving the on-disk names of
// IPv6 hosts such as "[::1]"), and JoinUnder additionally guarantees the file
// stays below coldDir and is not reached through an escaping symlink.
func (s *store) coldPath(id string) (string, error) {
	root := filepath.Join(s.dir, coldDir)
	return pluginkit.JoinUnder(root, url.PathEscape(id)+".json")
}

func cloneCold(c *ColdCatalog) *ColdCatalog {
	if c == nil {
		return nil
	}
	cp := *c
	cp.Entries = slices.Clone(c.Entries)
	cp.Missing = slices.Clone(c.Missing)
	cp.Unchecked = slices.Clone(c.Unchecked)
	cp.checked = nil
	return &cp
}

// loadCold reads machine id's cold index (nil when there is none or it cannot be read; a
// refresh rebuilds it).
func (s *store) loadCold(id string) *ColdCatalog {
	var raw []byte
	var at stamp
	if s.dir == "" {
		raw = s.memCold[id]
	} else {
		path, err := s.coldPath(id)
		if err != nil {
			return nil
		}
		fi, err := os.Lstat(path)
		if err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			return nil
		}
		at = stamp{fi.ModTime(), fi.Size()}
		if c, ok := s.coldCache[id]; ok && c.at == at {
			return cloneCold(c.cat)
		}
		var info os.FileInfo
		raw, info, err = readRegularFileInfoBounded(path, maxColdFileBytes)
		if err != nil {
			return nil
		}
		at = stamp{info.ModTime(), info.Size()}
	}
	if len(raw) == 0 {
		return nil
	}
	var c ColdCatalog
	if json.Unmarshal(raw, &c) != nil {
		return nil
	}
	if s.coldCache == nil {
		s.coldCache = map[string]coldCached{}
	}
	s.coldCache[id] = coldCached{at: at, raw: raw, cat: &c}
	return cloneCold(&c)
}

// saveCold writes the cold indexes st loaded or set, when they changed, and removes dropped ones.
// Every catalog and path is checked before anything on disk or in the cache changes, so a refused
// write leaves existing cold files and cached entries exactly as they were.
func (s *store) saveCold(st *State) error {
	type coldWrite struct {
		id   string
		path string
		raw  []byte
		cat  *ColdCatalog
	}
	var writes []coldWrite
	for id, c := range st.Cold {
		if c == nil {
			continue
		}
		raw, err := json.Marshal(c)
		if err != nil {
			return fmt.Errorf("冷索引文件编码失败：%v", err)
		}
		if int64(len(raw)) > maxColdFileBytes {
			return fmt.Errorf("冷索引文件太大（超过 %d 字节），没有保存", maxColdFileBytes)
		}
		if s.dir == "" {
			writes = append(writes, coldWrite{id: id, raw: raw, cat: c})
			continue
		}
		path, err := s.coldPath(id)
		if err != nil {
			return fmt.Errorf("电脑编号无法用作索引文件名：%w", pluginkit.ErrPathEscape)
		}
		if err := checkAtomicTarget(path); err != nil {
			return fmt.Errorf("无法写入冷索引：%w", err)
		}
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			return fmt.Errorf("无法创建冷索引目录：%w", withoutPath(err))
		}
		writes = append(writes, coldWrite{id: id, path: path, raw: raw, cat: c})
	}
	type coldDrop struct {
		id   string
		path string
	}
	var drops []coldDrop
	for id := range st.coldGone {
		if _, ok := st.Cold[id]; ok {
			continue
		}
		if s.dir == "" {
			drops = append(drops, coldDrop{id: id})
			continue
		}
		path, err := s.coldPath(id)
		if err != nil {
			return fmt.Errorf("电脑编号无法用作索引文件名：%w", pluginkit.ErrPathEscape)
		}
		drops = append(drops, coldDrop{id: id, path: path})
	}
	for _, d := range drops {
		if s.dir == "" {
			delete(s.memCold, d.id)
			delete(s.coldCache, d.id)
			continue
		}
		if err := os.Remove(d.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("无法删除旧冷索引：%w", withoutPath(err))
		}
		delete(s.coldCache, d.id)
	}
	for _, w := range writes {
		if old, ok := s.coldCache[w.id]; ok && bytes.Equal(old.raw, w.raw) {
			continue
		}
		at := stamp{}
		if s.dir == "" {
			if s.memCold == nil {
				s.memCold = map[string][]byte{}
			}
			s.memCold[w.id] = w.raw
		} else {
			if err := writeFileAtomic(filepath.Dir(w.path), filepath.Base(w.path), w.raw); err != nil {
				return err
			}
			if fi, err := os.Stat(w.path); err == nil {
				at = stamp{fi.ModTime(), fi.Size()}
			}
		}
		if s.coldCache == nil {
			s.coldCache = map[string]coldCached{}
		}
		s.coldCache[w.id] = coldCached{at: at, raw: w.raw, cat: cloneCold(w.cat)}
	}
	return nil
}

func writeFileAtomic(dir, name string, raw []byte) error {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("无法创建目录：%w", withoutPath(err))
	}
	if err := writeFileAtomicFile(filepath.Join(dir, name), raw, 0o600); err != nil {
		return fmt.Errorf("无法写入文件：%w", err)
	}
	return nil
}

// read runs f on the current state; f must not retain st after returning.
func (s *store) read(f func(st *State)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load()
	if err != nil {
		return err
	}
	f(st)
	return nil
}

// update runs f on the current state under an exclusive file lock and saves it when f returns nil.
// The file lock is taken before the in-process mutex, so renders (read) of this process are not
// held up while another process (disklessly mcp) holds the file lock.
func (s *store) update(f func(st *State, now time.Time) error) error {
	if s.dir != "" {
		if err := os.MkdirAll(s.dir, 0o700); err != nil {
			return fmt.Errorf("无法创建数据目录：%w", withoutPath(err))
		}
		lock, err := openLockFile(filepath.Join(s.dir, ".disklessly.lock"))
		if err != nil {
			return fmt.Errorf("无法打开锁文件：%w", err)
		}
		if err := lockFileExclusive(lock); err != nil {
			_ = lock.Close()
			return fmt.Errorf("无法锁住状态文件：%w", withoutPath(err))
		}
		defer func() {
			_ = unlockFile(lock)
			_ = lock.Close()
		}()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	st, err := s.load()
	if err != nil {
		return err
	}
	if err := f(st, s.now().UTC()); err != nil {
		return err
	}
	return s.save(st)
}

// changed reports whether the state file changed on disk since this process last read or wrote it.
func (s *store) changed() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.stat()
	if now == s.seen {
		return false
	}
	s.seen = now
	return true
}

func (s *store) stat() stamp {
	if s.dir == "" {
		return stamp{}
	}
	fi, err := os.Stat(s.path())
	if err != nil {
		return stamp{}
	}
	return stamp{fi.ModTime(), fi.Size()}
}

func (s *store) load() (*State, error) {
	raw := s.mem
	if s.dir != "" {
		s.seen = s.stat()
		var err error
		raw, err = readRegularFileBounded(s.path(), maxStateFileBytes)
		if errors.Is(err, os.ErrNotExist) {
			raw = nil
		} else if err != nil {
			return nil, fmt.Errorf("磁盘状态文件无法读取（文件保持原样）：%v", err)
		}
	}
	st := &State{coldLoad: s.loadCold, shellCheck: s.checkShell}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, st); err != nil {
			return nil, fmt.Errorf("磁盘状态文件无法读取（文件保持原样）：%v", err)
		}
	}
	now := s.now().UTC()
	st.ensureDefaults(now)
	if s.homeDir != "" {
		st.DiscoverMachines(s.homeDir, now)
	}
	return st, nil
}

func (s *store) save(st *State) error {
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return fmt.Errorf("磁盘状态文件编码失败：%v", err)
	}
	raw = append(raw, '\n')
	if int64(len(raw)) > maxStateFileBytes {
		return fmt.Errorf("磁盘状态文件太大（超过 %d 字节），没有保存", maxStateFileBytes)
	}
	if s.dir != "" {
		if err := checkAtomicTarget(s.path()); err != nil {
			return fmt.Errorf("无法保存磁盘状态文件：%w", err)
		}
	}
	if err := s.saveCold(st); err != nil {
		return err
	}
	if s.dir == "" {
		s.mem = raw
		return nil
	}
	err = writeFileAtomic(s.dir, stateFile, raw)
	s.seen = s.stat()
	return err
}

// locatorFile records the hub extension's data directory so `disklessly mcp` on the same host finds it.
var locatorFile = func() string {
	dir, err := os.UserConfigDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "persona-disklessly", "data-dir")
}

func rememberDataDir(dir string) {
	if path := locatorFile(); path != "" && dir != "" {
		raw := []byte(dir + "\n")
		if int64(len(raw)) > maxLocatorFileBytes {
			return
		}
		if os.MkdirAll(filepath.Dir(path), 0o700) == nil {
			_ = writeFileAtomic(filepath.Dir(path), filepath.Base(path), raw)
		}
	}
}

func dataDir(flagDir string) (string, error) {
	if flagDir != "" {
		return flagDir, nil
	}
	if d := strings.TrimSpace(os.Getenv("PERSONA_DISKLESSLY_DATA")); d != "" {
		return d, nil
	}
	if path := locatorFile(); path != "" {
		if raw, err := readRegularFileBounded(path, maxLocatorFileBytes); err == nil {
			if d := strings.TrimSpace(string(raw)); d != "" {
				if fi, err := os.Stat(d); err == nil && fi.IsDir() {
					return d, nil
				}
			}
		}
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("no data directory: pass --data or set PERSONA_DISKLESSLY_DATA (%w)", err)
	}
	return filepath.Join(dir, "persona-disklessly", "data"), nil
}
