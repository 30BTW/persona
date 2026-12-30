package machineops

import (
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
)

const searchDirsCacheTTL = time.Second

// SessionFile returns sessions/<pid>.json of that claude: in the directory its environment names when known, else
// the newest one among the config directories (a stale file of a reused pid may sit in another). When pid runs inside
// a child PID namespace on Linux, Claude writes only sessions/<inner-pid>.json using its container-namespace PID, so
// look up only that inner PID to avoid reading a stale host-PID file.
func (c *ClaudeDirs) SessionFile(pid int) string {
	p, _, _ := c.SessionFileInfo(pid)
	return p
}

// SessionFileInfo is SessionFile with the file's stat.
func (c *ClaudeDirs) SessionFileInfo(pid int) (string, os.FileInfo, bool) {
	filePID := pid
	if inner := hostproc.ProcInnerNSPID(pid); inner > 0 {
		filePID = inner
	}
	return c.sessionFileExact(pid, filePID)
}

func (c *ClaudeDirs) sessionFileExact(envPID, filePID int) (string, os.FileInfo, bool) {
	name := filepath.Join("sessions", strconv.Itoa(filePID)+".json")
	if dir := c.ProcessConfigDir(envPID); dir != "" {
		p := c.sessionFileIn(dir, name)
		if p == "" {
			return "", nil, false
		}
		st, err := os.Stat(p)
		return p, st, err == nil
	}
	c.Refresh()
	c.mu.Lock()
	dir, ok := c.byPID[envPID]
	defPID := !ok && c.defaultPIDs[envPID]
	c.mu.Unlock()
	if ok {
		p := c.sessionFileIn(dir, name)
		st, err := os.Stat(p)
		return p, st, err == nil
	}
	if defPID {
		p := c.sessionFileIn(c.defaultDir(), name)
		st, err := os.Stat(p)
		return p, st, err == nil
	}
	var best string
	var bestSt os.FileInfo
	var bestT time.Time
	for _, dir := range c.searchIndexFor().CandidateDirs(filePID) {
		p := filepath.Join(dir, name)
		if st, err := os.Stat(p); err == nil && st.ModTime().After(bestT) {
			best, bestSt, bestT = p, st, st.ModTime()
		}
	}
	if best == "" {
		p := c.sessionFileIn(c.defaultDir(), name)
		st, err := os.Stat(p)
		return p, st, err == nil
	}
	return best, bestSt, true
}

func (c *ClaudeDirs) searchIndexFor() *claude.SessionFileIndex {
	if _, ok := c.env.SessionScopeClaudeDir(); ok {
		return claude.NewRawSessionFileIndex([]string{c.defaultDir()})
	}
	if idx := c.cachedSearchIndex(); idx != nil {
		return idx
	}
	idx := claude.BuildSessionFileIndex(c.searchDirsUncached(), c.files.SessionDirNames)
	c.storeSearchIndex(idx)
	return idx
}

func (c *ClaudeDirs) cachedSearchIndex() *claude.SessionFileIndex {
	c.mu.Lock()
	gen := c.scanGeneration
	c.mu.Unlock()
	c.searchMu.Lock()
	defer c.searchMu.Unlock()
	if c.searchIndex != nil && c.searchGen == gen &&
		time.Since(c.searchAt) < searchDirsCacheTTL {
		return c.searchIndex
	}
	return nil
}

func (c *ClaudeDirs) storeSearchIndex(idx *claude.SessionFileIndex) {
	var gen uint64
	c.mu.Lock()
	gen = c.scanGeneration
	c.mu.Unlock()
	c.searchMu.Lock()
	c.searchIndex = idx
	c.searchGen = gen
	c.searchAt = time.Now()
	c.searchMu.Unlock()
}

// invalidateSearchIndex drops the memo after a hub config edit so a newly blocked/known root is reflected on the next
// pid lookup.
func (c *ClaudeDirs) invalidateSearchIndex() {
	c.searchMu.Lock()
	c.searchIndex = nil
	c.searchMu.Unlock()
}

// searchDirsUncached computes the fan-out root list. It deliberately does NOT call Discover: that path can force a
// fresh /proc scan (RefreshForExpiration) on every miss when the snapshot looks stale, which is the per-miss storm
// #27065 removes. Instead it reads the current candidate snapshot and applies the same eligibility filters as
// discovery — blocked roots, another Persona's private profile (#22961), and expired temporary roots judged from the
// latest completed scan's liveness evidence — so the lookup can never bind a pane to a root the list must hide.
// Resolution goes through the bounded directory probe (same budget/concurrency guard as discovery) so an offline mount
// or a stuck permission prompt cannot stall every pid miss. The os.Stat in the caller already checks existence and
// follows symlinks.
func (c *ClaudeDirs) searchDirsUncached() []string {
	if _, ok := c.env.SessionScopeClaudeDir(); ok {
		return []string{c.defaultDir()}
	}
	snapshot := c.candidates()
	isForeign := c.owner.OtherPersonaProfiles()
	deadline := time.Now().Add(c.env.DirBudget())
	dirs := make([]string, 0, len(snapshot.candidates))
	seen := make(map[string]bool, len(snapshot.candidates))
	live := claude.NewLiveIndex(snapshot.byPID, c.expandDir)
	var defaultReal string
	for i, candidate := range snapshot.candidates {
		if candidate.dir == "" {
			continue
		}
		// Resolve through the bounded probe: an unresolvable root (e.g. a missing ".." component, an offline mount)
		// is dropped exactly as ExistingDirs drops it; a raw filepath.Join would lexically cancel the ".." and search
		// the parent.
		real, err := c.env.ResolveDir(candidate.dir, deadline)
		if err != nil || seen[real] {
			continue
		}
		if i == 0 {
			defaultReal = real
		}
		if !claude.FanoutDirEligible(
			i == 0, candidate.dir, real, snapshot.candidates[0].dir, defaultReal, c.env.Home(), localpath.RealHome(c.env.Home()),
			snapshot.blocked, snapshot.explicit, candidate.sources, snapshot.explicitKnown,
			c.dirTemporary(candidate.dir, real), live.Live(candidate.dir, real), snapshot.scanComplete,
			isForeign, c.expandDir,
		) {
			continue
		}
		seen[real] = true
		dirs = append(dirs, real)
	}
	return dirs
}

func (c *ClaudeDirs) sessionFileIn(dir, name string) string {
	dir = c.expandDir(dir)
	if localpath.DirHasParent(dir) {
		real, err := filepath.EvalSymlinks(dir)
		if err != nil {
			return ""
		}
		dir = real
	}
	return filepath.Join(dir, name)
}

// SessionFileIn joins a session file name under an expanded, parent-resolved config directory.
func (c *ClaudeDirs) SessionFileIn(dir, name string) string { return c.sessionFileIn(dir, name) }
