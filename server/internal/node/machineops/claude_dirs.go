package machineops

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/localpath"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/usageledger"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	usagemeterlocal "github.com/nwverse/persona/server/internal/usagemeter/local"
)

// ClaudeCode keeps everything (projects/<cwd>/<session>.jsonl, sessions/<pid>.json, settings.json) under its config
// directory: $CLAUDE_CONFIG_DIR, else ~/.claude. Launchers for several accounts or profiles set CLAUDE_CONFIG_DIR, so
// one machine can have many. ClaudeDirs keeps the node's list of them, the running-process mapping and the blocked
// patterns in one place:
//   - the node's own default ($CLAUDE_CONFIG_DIR of the node, else ~/.claude);
//   - the machine's Agent directory, private assistant profiles, and explicitly selected assistant directories;
//   - every running claude process's CLAUDE_CONFIG_DIR (scanned every 30 s; also tells which directory a pid uses);
//   - the hub's list: hub.json machines[].claude_config_dirs plus directories scanned earlier (node.configure), so a
//     profile's past sessions stay listed when none of its claudes runs.
//
// Directories are compared by their real path: ~/.claude/projects symlinked into a profile is the same directory.
// Directories the user blocked for this machine (node.configure claude_dirs_blocked, proto.ClaudeDirBlocked) are left
// out of all of it: not looked in, not reported, their sessions not listed. The node's default directory is never
// blocked. Blocked Agent folders (agent_dirs_blocked) share the same matcher and are kept here too.

// claudeScanEvery is how often running claude processes are scanned for their config directory.
const claudeScanEvery = 30 * time.Second

// ClaudeDirEnvironment supplies the node home/data dir and the connection-scoped directory facts.
type ClaudeDirEnvironment interface {
	Home() string
	DataDir() string
	SessionScopeClaudeDir() (string, bool)
	StartDir() string
	SessionConfigDirs() []string
	ResolveDir(dir string, deadline time.Time) (string, error)
	DirBudget() time.Duration
}

// ClaudeDirOwnership answers whether a directory belongs to another Persona profile.
type ClaudeDirOwnership interface {
	// OtherPersonaProfiles builds the ownership predicate once for a whole discovery/scan pass.
	OtherPersonaProfiles() func(dir string) bool
}

// ClaudeDirSessionFiles parses the Claude session files the scan reads and resolves their settings paths.
type ClaudeDirSessionFiles interface {
	ParseSessionIdentity(path string, info os.FileInfo) (sessionID, cwd string, ok bool)
	SessionDirNames(dir string) (names []string, settled bool)
	ResolveSettingsPath(path, cwd string) string
}

// ClaudeDirSinks are the root-side effects and other owners' state the scan reports through.
type ClaudeDirSinks interface {
	MissingKnownDirs(dirs []string) []string
	RecordFoundDirs(dirs []string)
	ReportClaudeDirs(dirs []string)
	SaveBlockedAgentDirs(patterns []string)
	InvalidateOfflineCache()
}

type ClaudeDirs struct {
	env   ClaudeDirEnvironment
	owner ClaudeDirOwnership
	files ClaudeDirSessionFiles
	sinks ClaudeDirSinks

	scanMu sync.Mutex
	mu     sync.Mutex
	known  []string // from the hub: configured and remembered
	// explicit is the hub's configured subset when it names it (node.configure claude_config_dirs).
	explicit       []string
	explicitKnown  bool     // false for an older hub: its mixed known list cannot tell configured from remembered
	blocked        []string // from the hub: patterns of Claude config directories kept out (proto.ClaudeDirBlocked)
	agentBlocked   []string // from the hub: patterns of blocked Agent folders (agent_dirs_blocked)
	found          []string // seen in running claude processes, in order of discovery
	byPID          map[int]string
	defaultPIDs    map[int]bool
	bySession      map[string]claude.ProcEnv // session a live claude runs -> that claude's environment
	scanned        time.Time
	scanComplete   bool   // the last process scan could read the whole table, command lines and environments
	scanGeneration uint64 // increments for every process scan
	scanFresh      bool   // the last scan was forced to bypass the shared process snapshot
	scanning       bool   // one process scan is populating the fields above
	procs          ProcessSource

	// scanGOOS is the platform scan paths are normalized for; a private field so package tests can override it.
	scanGOOS string

	// runs: session a live claude runs -> that claude, when the scan read its command line (offlauncher.go).
	runs map[string]ClaudeRun

	searchMu    sync.Mutex
	searchIndex *claude.SessionFileIndex
	searchGen   uint64
	searchAt    time.Time
}

// ClaudeRun is a live claude as the scan saw it: its process and the --mcp-config values it was started with.
type ClaudeRun struct {
	pid       int
	start     string // procStartMark: a pid the system gave to another process since is not this one
	mcpConfig string // NUL-separated, "" for none (claude.ProcEnv.MCPConfig)
}

// ClaudeRun is a live claude the scan saw; the node reads its facts through the accessors below.

// RunPID is the process id.
func (r ClaudeRun) RunPID() int { return r.pid }

// RunStart is the process start mark used to detect pid reuse.
func (r ClaudeRun) RunStart() string { return r.start }

// RunMCPConfig is the NUL-separated --mcp-config values.
func (r ClaudeRun) RunMCPConfig() string { return r.mcpConfig }

// NewClaudeDirs builds the directory owner from the node's narrow result/sink interfaces and the process source.
func NewClaudeDirs(env ClaudeDirEnvironment, owner ClaudeDirOwnership, files ClaudeDirSessionFiles,
	sinks ClaudeDirSinks, procs ProcessSource) *ClaudeDirs {
	return &ClaudeDirs{
		env:         env,
		owner:       owner,
		files:       files,
		sinks:       sinks,
		procs:       procs,
		scanGOOS:    runtime.GOOS,
		byPID:       map[int]string{},
		defaultPIDs: map[int]bool{},
		bySession:   map[string]claude.ProcEnv{},
		runs:        map[string]ClaudeRun{},
	}
}

func (c *ClaudeDirs) defaultDir() string {
	if scope, ok := c.env.SessionScopeClaudeDir(); ok {
		return scope
	}
	return nodeclient.ClaudeDir(c.env.Home())
}

// expandDir applies the same ~ expansion and parent-component preservation the discovery paths always used.
func (c *ClaudeDirs) expandDir(dir string) string {
	return usagemeterlocal.ExpandClaudeDir(c.env.Home(), dir)
}

// DefaultDir is the node's own Claude Code directory for its home: $CLAUDE_CONFIG_DIR, else ~/.claude, or the
// isolated session scope's directory.
func (c *ClaudeDirs) DefaultDir() string { return c.defaultDir() }

// ConfigDirs supplies the configured default when a caller needs a path before any directory exists.
func (c *ClaudeDirs) ConfigDirs() []string {
	if dirs := c.ExistingDirs(); len(dirs) > 0 {
		return dirs
	}
	return []string{c.defaultDir()}
}

// ExistingDirs is the current existing, deduplicated list of config directories (default, explicit/session, found,
// known), after blocking, profile and expiry filtering.
func (c *ClaudeDirs) ExistingDirs() []string {
	return c.discover(nil).roots
}

// dirResolver spends the list budget only while a probe is awaited: discovery scans the running claudes between
// probes, and a slow scan must not leave a healthy directory reported unavailable (#32296).
func (c *ClaudeDirs) dirResolver() func(string) (string, error) {
	remaining := c.env.DirBudget()
	return func(dir string) (string, error) {
		started := time.Now()
		real, err := c.env.ResolveDir(dir, started.Add(remaining))
		remaining -= time.Since(started)
		return real, err
	}
}

type dirCandidate struct {
	dir     string
	sources map[string]bool
}

type dirsSnapshot struct {
	candidates    []dirCandidate
	blocked       []string
	explicit      []string
	explicitKnown bool
	byPID         map[int]string
	scanComplete  bool
	generation    uint64
	fresh         bool
}

// candidates builds the mixed directory list with where each spelling came from. It deliberately does not resolve
// symlinks: discovery keeps the spelling passed to EvalSymlinks, then compares the resolved path too.
func (c *ClaudeDirs) candidates() dirsSnapshot {
	spellings := make(map[string]int)
	var candidates []dirCandidate
	add := func(dir, source string) {
		if dir == "" {
			return
		}
		// Keep the spelling passed to EvalSymlinks: cleaning link/../dir before following link can name a different directory.
		if at, ok := spellings[dir]; ok {
			candidates[at].sources[source] = true
			return
		}
		expanded := c.expandDir(dir)
		at, ok := spellings[expanded]
		if ok {
			candidates[at].sources[source] = true
		} else {
			at = len(candidates)
			candidates = append(candidates, dirCandidate{dir: expanded, sources: map[string]bool{source: true}})
			spellings[expanded] = at
		}
		spellings[dir] = at
	}
	usagemeterlocal.ClaudeDirs(c.env.Home(), c.env.DataDir(), c.defaultDir(), add)
	if dir := c.env.StartDir(); dir != "" {
		add(dir, "start")
	}
	for _, dir := range c.env.SessionConfigDirs() {
		add(dir, "session")
	}
	c.mu.Lock()
	for _, dir := range c.found {
		add(dir, "found")
	}
	for _, dir := range c.known {
		add(dir, "known")
	}
	snapshot := dirsSnapshot{
		candidates:    candidates,
		blocked:       slices.Clone(c.blocked),
		explicit:      slices.Clone(c.explicit),
		explicitKnown: c.explicitKnown,
		scanComplete:  c.scanComplete,
		generation:    c.scanGeneration,
		fresh:         c.scanFresh,
	}
	byPID := make(map[int]string, len(c.byPID))
	for pid, dir := range c.byPID {
		byPID[pid] = dir
	}
	snapshot.byPID = byPID
	c.mu.Unlock()
	return snapshot
}

// needsFreshScan says a complete scan is about to hide a temporary root. Discovery refreshes before hiding, including
// for a root it hid on an earlier call: a process may have started since that scan. An incomplete scan never
// authorizes hiding, so there is nothing to refresh for.
func (c *ClaudeDirs) needsFreshScan(snapshot dirsSnapshot, resolve func(string) (string, error)) bool {
	if !snapshot.scanComplete {
		return false
	}
	live := claude.NewLiveIndex(snapshot.byPID, c.expandDir)
	for _, candidate := range snapshot.candidates {
		onlyAutomatic := len(candidate.sources) > 0
		for source := range candidate.sources {
			if source != "found" && source != "known" {
				onlyAutomatic = false
				break
			}
		}
		if !onlyAutomatic || (candidate.sources["known"] && !snapshot.explicitKnown) ||
			(!localpath.DirHasParent(candidate.dir) && live.HasSpelling(candidate.dir)) {
			continue
		}
		real, err := resolve(candidate.dir)
		if err != nil {
			continue
		}
		if c.expiredTemporary(candidate.dir, real, candidate.sources, snapshot.explicit,
			snapshot.explicitKnown, live, snapshot.scanComplete) {
			return true
		}
	}
	return false
}

type discovery struct {
	roots    []string
	expired  map[string][]string // real path -> spellings hidden on this discovery
	snapshot dirsSnapshot        // the candidate snapshot the roots were built from; zero in session scope
}

// Discover builds the filtered directory list. Pass nil to use the node's bounded probe budget.
func (c *ClaudeDirs) discover(resolve func(string) (string, error)) discovery {
	if _, ok := c.env.SessionScopeClaudeDir(); ok {
		return discovery{roots: []string{c.defaultDir()}, expired: map[string][]string{}}
	}
	c.refresh(false, nil)
	snapshot := c.candidates()
	isForeign := c.owner.OtherPersonaProfiles()
	if resolve == nil {
		resolve = c.dirResolver()
	}
	memoResolve := claude.MemoizeResolver(resolve)
	for attempts := 0; attempts < 2 && !snapshot.fresh && c.needsFreshScan(snapshot, memoResolve); attempts++ {
		c.RefreshForExpiration(snapshot.generation)
		snapshot = c.candidates()
		memoResolve = claude.MemoizeResolver(resolve)
	}

	var out []string
	var defaultReal string
	seen := make(map[string]bool)
	expired := map[string][]string{}
	live := claude.NewLiveIndex(snapshot.byPID, c.expandDir)
	for i, candidate := range snapshot.candidates {
		dir := candidate.dir
		real, err := memoResolve(dir)
		if err != nil || seen[real] {
			continue
		}
		if i == 0 {
			defaultReal = real
		} else if c.profileExcluded(dir, real, snapshot.candidates[0].dir, defaultReal, snapshot.blocked, candidate.sources["profile"], isForeign) {
			continue
		}
		if snapshot.fresh && c.expiredTemporary(dir, real, candidate.sources, snapshot.explicit,
			snapshot.explicitKnown, live, snapshot.scanComplete) {
			expired[real] = append(expired[real], dir)
			continue
		}
		delete(expired, real)
		seen[real] = true
		if localpath.DirHasParent(dir) {
			dir = real
		}
		out = append(out, dir)
	}
	return discovery{roots: out, expired: expired, snapshot: snapshot}
}

// expiredTemporary says an automatic or remembered root under a temporary directory may be dropped. It is
// deliberately conservative: a root another source names, an explicit root, a live root, a non-temporary root, or a
// scan that could not be completed all keep it. Only a completed scan with no live claude using it proves it expired.
func (c *ClaudeDirs) expiredTemporary(dir, real string, sources map[string]bool, explicit []string,
	explicitKnown bool, live *claude.LiveIndex, scanComplete bool) bool {
	return claude.ExpiredTemporaryDir(
		dir, real, sources, explicit, explicitKnown,
		c.dirTemporary(dir, real), live.Live(dir, real), scanComplete,
		c.expandDir,
	)
}

func (c *ClaudeDirs) dirTemporary(dir, real string) bool {
	return usageledger.TempDir(filepath.Clean(c.expandDir(dir))) ||
		(real != "" && usageledger.TempDir(filepath.Clean(real)))
}

// HealthProjectDirs includes roots expiry removes from discovery. Expiry only affects session, usage and memory
// discovery; it must not remove the health chat's transcript/memory deny rules from the main conversation.
func (c *ClaudeDirs) HealthProjectDirs() []string {
	resolve := c.dirResolver()
	discovery := c.discover(resolve)
	roots := slices.Clone(discovery.roots)
	expired := make([]string, 0, len(discovery.expired))
	for real := range discovery.expired {
		expired = append(expired, real)
	}
	slices.Sort(expired)
	for _, real := range expired {
		spellings := discovery.expired[real]
		roots = append(roots, real)
		roots = append(roots, spellings...)
	}
	var out []string
	for _, root := range roots {
		projects := filepath.Join(root, "projects")
		if _, err := resolve(projects); err != nil || slices.Contains(out, projects) {
			continue
		}
		out = append(out, projects)
	}
	return out
}

// Blocked reports whether dir (or its real path) matches a Claude config blocked pattern. The default directory
// never does.
func (c *ClaudeDirs) Blocked(dir, real string) bool {
	c.mu.Lock()
	blocked := slices.Clone(c.blocked)
	c.mu.Unlock()
	def := c.expandDir(c.defaultDir())
	var defReal string
	if len(blocked) != 0 && real != "" {
		defReal, _ = filepath.EvalSymlinks(def)
	}
	return claude.DirBlocked(dir, real, def, defReal, c.env.Home(), localpath.RealHome(c.env.Home()), blocked, c.expandDir)
}

// PathBlocked reports whether a cwd matches a blocked Claude config folder pattern (without the default exemption).
func (c *ClaudeDirs) PathBlocked(cwd string) bool {
	c.mu.Lock()
	blocked := slices.Clone(c.blocked)
	c.mu.Unlock()
	return c.dirMatches(cwd, blocked)
}

// AgentPathBlocked reports whether a session working folder matches a blocked Agent folder pattern.
func (c *ClaudeDirs) AgentPathBlocked(cwd string) bool {
	if cwd == "" {
		return false
	}
	c.mu.Lock()
	patterns := slices.Clone(c.agentBlocked)
	c.mu.Unlock()
	return c.dirMatches(cwd, patterns)
}

// BlocksAgents reports whether any Agent folder is blocked.
func (c *ClaudeDirs) BlocksAgents() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.agentBlocked) > 0
}

// CwdBlocked reports whether cwd is kept out by a blocked Agent folder or a blocked Claude config folder.
func (c *ClaudeDirs) CwdBlocked(cwd string) bool {
	if cwd == "" {
		return false
	}
	if c.AgentPathBlocked(cwd) {
		return true
	}
	return c.PathBlocked(cwd)
}

// dirMatches matches dir as written and with its links followed, the home under either of its names
// (/home/me -> /data/home/me).
func (c *ClaudeDirs) dirMatches(dir string, patterns []string) bool {
	if len(patterns) == 0 {
		return false
	}
	home := c.env.Home()
	homeReal := localpath.RealHome(home)
	if proto.DirPatternMatchedOn(dir, home, homeReal, patterns) != "" {
		return true
	}
	real, err := filepath.EvalSymlinks(proto.ExpandHome(dir, home))
	return err == nil && proto.DirPatternMatchedOn(real, home, homeReal, patterns) != ""
}

func (c *ClaudeDirs) profileExcluded(dir, real, def, defReal string, blocked []string, localProfile bool,
	isForeign func(string) bool) bool {
	return claude.ProfileExcluded(dir, real, def, defReal, c.env.Home(), localpath.RealHome(c.env.Home()), blocked,
		localProfile, isForeign, c.expandDir)
}

// ResumeProfileAllowed answers whether a config directory may be used when resuming a Claude session: it is not
// blocked, not another Persona's private profile, and is not excluded by the default-directory/parent spelling rules.
// Transcript evidence and the session-scope branch stay in the node caller.
func (c *ClaudeDirs) ResumeProfileAllowed(dir string) bool {
	c.mu.Lock()
	blocked := slices.Clone(c.blocked)
	c.mu.Unlock()
	def := c.expandDir(c.DefaultDir())
	real, _ := filepath.EvalSymlinks(dir)
	defReal, _ := filepath.EvalSymlinks(def)
	localProfile := filepath.Dir(dir) == filepath.Join(c.env.DataDir(), "profiles")
	isForeign := c.owner.OtherPersonaProfiles()
	return !c.profileExcluded(dir, real, def, defReal, blocked, localProfile, isForeign)
}

// reportableDirs is the found directories the hub may remember, those patterns do not block.
func (c *ClaudeDirs) reportableDirs(found, patterns []string) []string {
	return claude.ReportableDirs(found, patterns, c.defaultDir(), c.env.Home(), localpath.RealHome(c.env.Home()),
		c.expandDir, filepath.EvalSymlinks)
}

func (c *ClaudeDirs) emit(dirs []string) {
	c.sinks.ReportClaudeDirs(dirs)
}

// SetBlockedClaude takes the hub's blocked Claude config patterns (node.configure). The session list is rebuilt on its
// next read; directories found while blocked are reported once unblocked, so the hub remembers them again.
func (c *ClaudeDirs) SetBlockedClaude(patterns []string) {
	patterns = proto.CleanClaudeDirPatterns(patterns)
	c.mu.Lock()
	before := slices.Clone(c.blocked)
	c.blocked = patterns
	found := slices.Clone(c.found)
	c.mu.Unlock()
	if slices.Equal(before, patterns) {
		return
	}
	c.invalidateSearchIndex()
	c.sinks.InvalidateOfflineCache()
	if now := c.reportableDirs(found, patterns); len(now) > len(c.reportableDirs(found, before)) {
		c.emit(now)
	}
}

// SetKnown applies node.configure claude_dirs and optional explicit subset, re-reporting previously found directories
// missing from the manager's list after reconnect.
func (c *ClaudeDirs) SetKnown(dirs []string, explicit *[]string) {
	missing := c.sinks.MissingKnownDirs(dirs)
	c.mu.Lock()
	c.known, c.explicit, c.explicitKnown = slices.Clone(dirs), nil, false
	if explicit != nil {
		c.explicit, c.explicitKnown = slices.Clone(*explicit), true
	}
	for _, d := range missing {
		if !slices.Contains(c.found, d) {
			c.found = append(c.found, d)
		}
	}
	blocked := slices.Clone(c.blocked)
	c.mu.Unlock()
	c.invalidateSearchIndex()
	if resend := c.reportableDirs(missing, blocked); len(resend) > 0 {
		c.emit(resend)
	}
}

// SetBlockedAgent takes the hub's blocked Agent folder patterns, cleaned and deduplicated. The next list leaves their
// sessions out.
func (c *ClaudeDirs) SetBlockedAgent(patterns []string) {
	clean := make([]string, 0, len(patterns))
	for _, p := range patterns {
		if p, ok := proto.CleanDirPattern(p); ok && proto.ValidDirPattern(p) && !slices.Contains(clean, p) {
			clean = append(clean, p)
		}
	}
	c.mu.Lock()
	before := slices.Clone(c.agentBlocked)
	c.agentBlocked = clean
	c.mu.Unlock()
	if slices.Equal(before, clean) {
		return
	}
	c.sinks.SaveBlockedAgentDirs(clean)
	c.sinks.InvalidateOfflineCache()
}

// LoadBlockedAgent takes the last patterns the hub gave (~/.persona/agent-dirs-blocked.json), raw: the on-disk file is
// what a hook or a replay before node.configure is held to. It does not clean or persist them.
func (c *ClaudeDirs) LoadBlockedAgent(patterns []string) {
	c.mu.Lock()
	c.agentBlocked = slices.Clone(patterns)
	c.mu.Unlock()
}

// ListDirs lists every config directory the node knows (default, found, from the hub), existing, each once, with
// blocked ones marked: what the settings page offers to block and unblock.
func (c *ClaudeDirs) ListDirs() []proto.ClaudeDir {
	resolve := c.dirResolver()
	discovery := c.discover(resolve)
	snapshot := discovery.snapshot
	type cand struct{ dir, source string }
	cands := []cand{{c.defaultDir(), "default"}}
	running := map[string]int{}
	for _, f := range snapshot.candidates {
		if f.sources["found"] || f.sources["known"] {
			cands = append(cands, cand{f.dir, "found"}) // the hub tells config ones apart
		}
	}
	for _, dir := range snapshot.byPID {
		if real, err := resolve(c.expandDir(dir)); err == nil {
			running[real]++
		}
	}
	var out []proto.ClaudeDir
	var seen []string
	for i, cd := range cands {
		real, err := resolve(c.expandDir(cd.dir))
		if err != nil || slices.Contains(seen, real) {
			continue
		}
		if _, expired := discovery.expired[real]; expired {
			continue
		}
		seen = append(seen, real)
		files, _ := filepath.Glob(filepath.Join(real, "projects", "*", "*.jsonl"))
		r := running[real]
		if i == 0 {
			r = 0 // claudes without CLAUDE_CONFIG_DIR are not scanned: unknown
		}
		out = append(out, proto.ClaudeDir{Path: cd.dir, Default: i == 0, Blocked: i > 0 && c.Blocked(cd.dir, real),
			Source: cd.source, Running: r, Sessions: len(files)})
	}
	return out
}

// DirResolver returns a resolver bounded by the node's shared directory probe budget, for callers that resolve a
// specific set of roots themselves.
func (c *ClaudeDirs) DirResolver() func(string) (string, error) { return c.dirResolver() }

// CredentialDirs returns found, hub-known and live-pid directories in one locked read, for secret/profile
// enumeration that must see a single coherent snapshot.
func (c *ClaudeDirs) CredentialDirs() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, 0, len(c.found)+len(c.known)+len(c.byPID))
	out = append(out, c.found...)
	out = append(out, c.known...)
	for _, dir := range c.byPID {
		out = append(out, dir)
	}
	return out
}

// DefaultProfileDirs returns the configured explicit subset and live-pid directories in one locked read.
func (c *ClaudeDirs) DefaultProfileDirs() (explicit, pids []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	explicit = slices.Clone(c.explicit)
	pids = make([]string, 0, len(c.byPID))
	for _, dir := range c.byPID {
		pids = append(pids, dir)
	}
	return explicit, pids
}

// PIDDirs returns the distinct config directories live pids use (a clone).
func (c *ClaudeDirs) PIDDirs() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]string, 0, len(c.byPID))
	for _, dir := range c.byPID {
		if dir != "" {
			out = append(out, dir)
		}
	}
	return out
}

// SessionEnvCached returns the last scan's environment for a session without triggering a rescan.
func (c *ClaudeDirs) SessionEnvCached(id string) (claude.ProcEnv, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.bySession[id]
	return e, ok
}

// PrimaryDir is the config directory most running claudes use (the default when none runs).
func (c *ClaudeDirs) PrimaryDir() string {
	dirs := c.ConfigDirs()
	count := map[string]int{}
	c.mu.Lock()
	for _, dir := range c.byPID {
		if real, err := filepath.EvalSymlinks(c.expandDir(dir)); err == nil {
			count[real]++
		}
	}
	c.mu.Unlock()
	best, bestN := dirs[0], -1
	for _, dir := range dirs {
		real, _ := filepath.EvalSymlinks(dir)
		if count[real] > bestN {
			best, bestN = dir, count[real]
		}
	}
	return best
}
