package updateprogram

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"

	"github.com/nwverse/persona/server/internal/update"
)

const (
	preflightCacheSubdir   = "preflight-cache"
	preflightCacheMetaFile = "meta.json"
	preflightCacheMetaMax  = 16 << 10
)

// preflightCandidateKey identifies one immutable verified release Hub binary on disk.
type preflightCandidateKey struct {
	Version       string `json:"version"`
	Build         int64  `json:"build"`
	Edition       string `json:"edition,omitempty"`
	Program       string `json:"program"`
	ArchiveSHA256 string `json:"archive_sha256"`
	BinarySHA256  string `json:"binary_sha256"`
}

func (k preflightCandidateKey) id() string {
	h := sha256.New()
	for _, part := range []string{
		k.Version,
		strconv.FormatInt(k.Build, 10),
		k.Edition,
		k.Program,
		k.ArchiveSHA256,
		k.BinarySHA256,
	} {
		_, _ = io.WriteString(h, part)
		_, _ = h.Write([]byte{0})
	}
	return "entry-" + hex.EncodeToString(h.Sum(nil))[:32]
}

type preflightFlight struct {
	done         chan struct{}
	err          error
	leaderCancel bool
}

// preflightCache retains the last verified immutable release binary for live-snapshot preflight re-evaluation so
// periodic checks do not re-download the same archive every hour.
type preflightCache struct {
	dir       string
	mu        sync.Mutex
	inUse     map[string]int
	activeTmp map[string]struct{}
	inflight  map[string]*preflightFlight
}

func newPreflightCache(dir string) *preflightCache {
	return &preflightCache{
		dir:       dir,
		inUse:     make(map[string]int),
		activeTmp: make(map[string]struct{}),
		inflight:  make(map[string]*preflightFlight),
	}
}

func preflightKeyFor(r *update.Published, split bool) (preflightCandidateKey, update.File, bool) {
	if r == nil || r.Manifest == nil || r.Development != nil {
		return preflightCandidateKey{}, update.File{}, false
	}
	m := r.Manifest
	if m.Version == "" || m.Build <= 0 {
		return preflightCandidateKey{}, update.File{}, false
	}
	file := candidateArtifactFile(m, split)
	binName := strings.TrimSuffix(file.Name, ".gz")
	if !validCacheFileName(file.Name) || !validCacheFileName(binName) || !isSHA256Hex(file.BinarySHA256) {
		return preflightCandidateKey{}, update.File{}, false
	}
	return preflightCandidateKey{
		Version:       m.Version,
		Build:         m.Build,
		Edition:       m.Edition,
		Program:       file.Name,
		ArchiveSHA256: file.SHA256,
		BinarySHA256:  file.BinarySHA256,
	}, file, true
}

func validCacheFileName(name string) bool {
	if name == "" || name == "." || name == ".." {
		return false
	}
	if !filepath.IsLocal(name) || filepath.Base(name) != name || strings.ContainsAny(name, `/\?#`) {
		return false
	}
	for i := 0; i < len(name); i++ {
		if name[i] < 0x20 || name[i] == 0x7f {
			return false
		}
	}
	return true
}

func isSHA256Hex(s string) bool {
	if len(s) != sha256.Size*2 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}

func noopRelease() {}

func (c *preflightCache) acquire(
	ctx context.Context,
	r *update.Published,
	split bool,
	stage func(dir string) (string, error),
	logf func(string, ...any),
) (string, func(), error) {
	if logf == nil {
		logf = func(string, ...any) {}
	}
	key, file, cacheable := preflightKeyFor(r, split)
	if c == nil || c.dir == "" || !cacheable {
		return stageEphemeral(stage)
	}
	id := key.id()
	for {
		if bin, release, ok := c.tryHit(id, key); ok {
			return bin, release, nil
		}
		c.mu.Lock()
		if flight, busy := c.inflight[id]; busy {
			c.mu.Unlock()
			select {
			case <-flight.done:
				if bin, release, ok := c.tryHit(id, key); ok {
					return bin, release, nil
				}
				if flight.err != nil && !flight.leaderCancel {
					return "", noopRelease, flight.err
				}
				continue
			case <-ctx.Done():
				return "", noopRelease, transientDownloadError{err: ctx.Err()}
			}
		}
		flight := &preflightFlight{done: make(chan struct{})}
		c.inflight[id] = flight
		c.mu.Unlock()

		finishFlight := func(err error, leaderCancel bool) {
			flight.err = err
			flight.leaderCancel = leaderCancel
			c.mu.Lock()
			if c.inflight[id] == flight {
				delete(c.inflight, id)
			}
			c.mu.Unlock()
			close(flight.done)
		}

		// Re-check once after becoming the active downloader in case a concurrent waiter just committed it.
		if bin, release, ok := c.tryHit(id, key); ok {
			finishFlight(nil, false)
			return bin, release, nil
		}

		bin, release, err := c.stageAndCommit(id, key, file, stage, logf)
		finishFlight(err, err != nil && ctx.Err() != nil)
		return bin, release, err
	}
}

func stageEphemeral(stage func(dir string) (string, error)) (string, func(), error) {
	dir, err := os.MkdirTemp("", "persona-hub-preflight-")
	if err != nil {
		return "", noopRelease, err
	}
	bin, err := stage(dir)
	if err != nil {
		_ = os.RemoveAll(dir)
		return "", noopRelease, err
	}
	return bin, func() { _ = os.RemoveAll(dir) }, nil
}

func (c *preflightCache) tryHit(id string, key preflightCandidateKey) (string, func(), bool) {
	entryDir := filepath.Join(c.dir, id)
	c.mu.Lock()
	c.inUse[id]++
	c.mu.Unlock()

	binPath, ok := verifyCachedEntry(entryDir, key)
	if ok {
		return binPath, func() { c.release(id) }, true
	}

	c.mu.Lock()
	c.inUse[id]--
	if c.inUse[id] <= 0 {
		delete(c.inUse, id)
		if _, busy := c.inflight[id]; !busy {
			if _, statErr := os.Lstat(entryDir); statErr == nil {
				_ = os.RemoveAll(entryDir)
			}
		}
	}
	c.mu.Unlock()
	return "", noopRelease, false
}

func (c *preflightCache) release(id string) {
	c.mu.Lock()
	c.inUse[id]--
	if c.inUse[id] <= 0 {
		delete(c.inUse, id)
	}
	c.mu.Unlock()
}

func (c *preflightCache) stageAndCommit(
	id string,
	key preflightCandidateKey,
	file update.File,
	stage func(dir string) (string, error),
	logf func(string, ...any),
) (string, func(), error) {
	ephemeral := false
	tmpDir := ""
	tmpBase := ""
	if dirInfo, lerr := os.Lstat(c.dir); lerr == nil && (dirInfo.Mode()&os.ModeSymlink != 0 || !dirInfo.IsDir()) {
		ephemeral = true
		logf("update: preflight cache path is not a regular directory, using temporary directory")
	} else if err := os.MkdirAll(c.dir, 0o755); err == nil {
		if dir, mkErr := os.MkdirTemp(c.dir, "tmp-"); mkErr == nil {
			tmpDir = dir
			tmpBase = filepath.Base(dir)
			c.mu.Lock()
			c.activeTmp[tmpBase] = struct{}{}
			c.mu.Unlock()
		} else {
			ephemeral = true
			logf("update: preflight cache directory unavailable, using temporary directory: %v", mkErr)
		}
	} else {
		ephemeral = true
		logf("update: preflight cache directory unavailable, using temporary directory: %v", err)
	}

	var untrackOnce sync.Once
	untrackTmp := func() {
		if tmpBase == "" {
			return
		}
		untrackOnce.Do(func() {
			c.mu.Lock()
			delete(c.activeTmp, tmpBase)
			c.mu.Unlock()
		})
	}
	keepTracked := false
	defer func() {
		if !keepTracked {
			untrackTmp()
		}
	}()
	fallbackRelease := func() {
		_ = os.RemoveAll(tmpDir)
		untrackTmp()
	}

	if ephemeral {
		return stageEphemeral(stage)
	}

	stagedBin, err := stage(tmpDir)
	if err != nil {
		_ = os.RemoveAll(tmpDir)
		return "", noopRelease, err
	}

	binName := strings.TrimSuffix(file.Name, ".gz")
	expectedBin := filepath.Join(tmpDir, binName)
	archivePath := filepath.Join(tmpDir, file.Name)
	if archivePath != stagedBin {
		_ = os.Remove(archivePath)
	}

	metaRaw, err := json.Marshal(key)
	if err != nil || stagedBin != expectedBin || os.WriteFile(filepath.Join(tmpDir, preflightCacheMetaFile), metaRaw, 0o600) != nil {
		keepTracked = true
		return stagedBin, fallbackRelease, nil
	}

	entryDir := filepath.Join(c.dir, id)
	c.mu.Lock()
	if c.inUse[id] > 0 {
		keepTracked = true
		c.mu.Unlock()
		return stagedBin, fallbackRelease, nil
	}
	_ = os.RemoveAll(entryDir)
	if err := os.Rename(tmpDir, entryDir); err != nil {
		keepTracked = true
		c.mu.Unlock()
		logf("update: could not commit preflight cache entry, using temporary directory: %v", err)
		return stagedBin, fallbackRelease, nil
	}
	delete(c.activeTmp, tmpBase)
	keepTracked = true
	c.inUse[id]++
	c.pruneOthersLocked(id, logf)
	c.mu.Unlock()
	return filepath.Join(entryDir, binName), func() { c.release(id) }, nil
}

func (c *preflightCache) pruneOthersLocked(keepID string, logf func(string, ...any)) {
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		if name == keepID || c.inUse[name] > 0 {
			continue
		}
		if _, active := c.activeTmp[name]; active {
			continue
		}
		if _, busy := c.inflight[name]; busy {
			continue
		}
		if err := os.RemoveAll(filepath.Join(c.dir, name)); err != nil && !errors.Is(err, os.ErrNotExist) {
			logf("update: remove stale preflight cache entry %s: %v", name, err)
		}
	}
}

func readCachedMeta(entryDir string) (preflightCandidateKey, bool) {
	dirInfo, err := os.Lstat(entryDir)
	if err != nil || !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 {
		return preflightCandidateKey{}, false
	}
	metaPath := filepath.Join(entryDir, preflightCacheMetaFile)
	metaInfo, err := os.Lstat(metaPath)
	if err != nil || !metaInfo.Mode().IsRegular() || metaInfo.Size() <= 0 || metaInfo.Size() > preflightCacheMetaMax {
		return preflightCandidateKey{}, false
	}
	metaFile, err := os.Open(metaPath)
	if err != nil {
		return preflightCandidateKey{}, false
	}
	metaStat, statErr := metaFile.Stat()
	var metaBytes []byte
	if statErr == nil && os.SameFile(metaInfo, metaStat) && metaStat.Mode().IsRegular() {
		metaBytes, err = io.ReadAll(io.LimitReader(metaFile, preflightCacheMetaMax+1))
	} else {
		err = errors.New("meta changed")
	}
	_ = metaFile.Close()
	if err != nil || len(metaBytes) > preflightCacheMetaMax {
		return preflightCandidateKey{}, false
	}
	var got preflightCandidateKey
	if json.Unmarshal(metaBytes, &got) != nil {
		return preflightCandidateKey{}, false
	}
	return got, true
}

func verifyCachedEntry(entryDir string, want preflightCandidateKey) (string, bool) {
	got, ok := readCachedMeta(entryDir)
	if !ok || got != want {
		return "", false
	}

	binName := strings.TrimSuffix(want.Program, ".gz")
	if !validCacheFileName(binName) {
		return "", false
	}
	binPath := filepath.Join(entryDir, binName)
	binInfo, err := os.Lstat(binPath)
	if err != nil || !binInfo.Mode().IsRegular() {
		return "", false
	}
	if runtime.GOOS != "windows" && binInfo.Mode()&0o111 == 0 {
		return "", false
	}
	f, err := os.Open(binPath)
	if err != nil {
		return "", false
	}
	defer f.Close()
	openInfo, err := f.Stat()
	if err != nil || !openInfo.Mode().IsRegular() || !os.SameFile(binInfo, openInfo) {
		return "", false
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", false
	}
	if hex.EncodeToString(h.Sum(nil)) != want.BinarySHA256 {
		return "", false
	}
	return binPath, true
}

// PrunePreflightCache removes orphaned staging directories, corrupted cache entries, and cached candidates whose
// build is no longer newer than runningBuild.
func PrunePreflightCache(updateDir string, runningBuild int64, logf func(string, ...any)) {
	if updateDir == "" {
		return
	}
	if logf == nil {
		logf = func(string, ...any) {}
	}
	cacheDir := filepath.Join(updateDir, preflightCacheSubdir)
	dirInfo, err := os.Lstat(cacheDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			logf("update: inspect preflight cache: %v", err)
		}
		return
	}
	if !dirInfo.IsDir() || dirInfo.Mode()&os.ModeSymlink != 0 {
		return
	}
	entries, err := os.ReadDir(cacheDir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			logf("update: list preflight cache: %v", err)
		}
		return
	}
	for _, entry := range entries {
		name := entry.Name()
		full := filepath.Join(cacheDir, name)
		keep := false
		if strings.HasPrefix(name, "entry-") && entry.IsDir() {
			if meta, ok := readCachedMeta(full); ok && meta.Build > runningBuild && meta.id() == name {
				_, keep = verifyCachedEntry(full, meta)
			}
		}
		if !keep {
			if err := os.RemoveAll(full); err != nil && !errors.Is(err, os.ErrNotExist) {
				logf("update: remove stale preflight cache entry %s: %v", name, err)
			}
		}
	}
}
