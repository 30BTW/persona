package machineops

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/hostproc"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/procinfo"
)

// ProcessSource is the external process-table/environment boundary the owner scans. Production uses the host
// implementation; tests inject a fake so they never read the machine's real processes or environments.
type ProcessSource interface {
	Scan(fresh bool) (map[int]claude.ProcEnv, bool)
	Environ(pid int) (string, error)
}

// HostProcessSource reads this user's process table and /proc (or ps on macOS).
type HostProcessSource struct{}

// Scan implements ProcessSource with the shared process snapshot or the fresh bypass.
func (HostProcessSource) Scan(fresh bool) (map[int]claude.ProcEnv, bool) {
	if fresh {
		return scanClaudeProcessesCheckedFresh()
	}
	return scanClaudeProcessesChecked()
}

// Environ reads one process's environment through hostproc.
func (HostProcessSource) Environ(pid int) (string, error) {
	return hostproc.ReadProcEnviron(pid)
}

// EmptyProcessSource sees no processes and no environments: the fallback for a bare Node value that never constructed
// the owner, equivalent to the old nil-cdirs guards. It never scans the host.
type EmptyProcessSource struct{}

// Scan reports no processes and an incomplete table.
func (EmptyProcessSource) Scan(bool) (map[int]claude.ProcEnv, bool) {
	return nil, false
}

// Environ reports the process environment as unavailable.
func (EmptyProcessSource) Environ(int) (string, error) {
	return "", os.ErrNotExist
}

// Refresh rescans running claude processes when the 30 s interval elapsed. It returns whether a scan ran.
func (c *ClaudeDirs) Refresh() bool { return c.refresh(false, nil) }

// RefreshForExpiration forces a fresh scan only when the scan generation still matches.
func (c *ClaudeDirs) RefreshForExpiration(generation uint64) {
	c.refresh(true, &generation)
}

func (c *ClaudeDirs) refresh(force bool, afterGeneration *uint64) (scanned bool) {
	if _, ok := c.env.SessionScopeClaudeDir(); ok {
		return false
	}
	c.mu.Lock()
	if c.scanning {
		c.mu.Unlock()
		return false
	}
	c.mu.Unlock()
	c.scanMu.Lock()
	defer c.scanMu.Unlock()
	c.mu.Lock()
	if c.scanning {
		c.mu.Unlock()
		return false
	}
	if !force && time.Since(c.scanned) < claudeScanEvery {
		c.mu.Unlock()
		return false
	}
	if afterGeneration != nil && c.scanGeneration != *afterGeneration {
		c.mu.Unlock()
		return false
	}
	c.scanned = time.Now()
	c.scanning = true
	c.scanFresh = false
	c.scanComplete = false // discovery during the scan must not take the previous result for this one
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.scanning = false
		c.mu.Unlock()
	}()
	envs, complete := c.procs.Scan(force)
	byPID := map[int]string{}
	defaultPIDs := map[int]bool{}
	for pid, e := range envs {
		if e.ConfigDir != "" {
			byPID[pid] = claude.ScannedConfigDir(c.scanGOOS, e.ConfigDir)
		} else {
			defaultPIDs[pid] = true
		}
	}
	c.mu.Lock()
	c.byPID = byPID
	c.defaultPIDs = defaultPIDs
	c.mu.Unlock()
	// Which session each claude runs: its sessions/<pid>.json (found through the directory just scanned).
	bySession := map[string]claude.ProcEnv{}
	runs := map[string]ClaudeRun{}
	twice := map[string]bool{}
	defDir := c.defaultDir()
	for pid, e := range envs {
		launcher := e.IsLauncher()
		if !launcher && !e.Cmd {
			continue
		}
		filePID := pid
		if inner := hostproc.ProcInnerNSPID(pid); inner > 0 {
			filePID = inner
		}
		dir := byPID[pid]
		if dir == "" {
			dir = defDir
		}
		sf := c.sessionFileIn(dir, filepath.Join("sessions", strconv.Itoa(filePID)+".json"))
		var id, cwd string
		if sf != "" {
			if st, err := os.Stat(sf); err == nil && st.Size() <= claude.FileMaxBytes {
				if sid, scwd, ok := c.files.ParseSessionIdentity(sf, st); ok {
					id, cwd = sid, scwd
				}
			}
		}
		if id == "" {
			id = e.SessionID
		}
		if id == "" {
			continue
		}
		if e.Settings != "" {
			e.Settings = c.files.ResolveSettingsPath(e.Settings, cwd)
		}
		if launcher {
			bySession[id] = e
		}
		if e.Cmd {
			_, twice[id] = runs[id]
			runs[id] = ClaudeRun{pid: pid, start: procinfo.StartMark(pid), mcpConfig: e.MCPConfig}
		}
	}
	for id, two := range twice {
		if two { // two claudes have it open: which one is it is not for the scan to say
			delete(runs, id)
		}
	}
	// Another Persona's claudes (#22961): its node lists their conversations to its own hub. The ownership view is built
	// once for the whole scan; the checks stat before the lock.
	isForeign := c.owner.OtherPersonaProfiles()
	others := map[string]bool{}
	for _, dir := range byPID {
		if isForeign(dir) {
			others[dir] = true
		}
	}
	c.mu.Lock()
	c.bySession = bySession
	c.runs = runs
	c.scanComplete = complete
	c.scanGeneration++
	c.scanFresh = force
	var added []string
	for _, dir := range byPID {
		if others[dir] {
			continue
		}
		if !slices.Contains(c.found, dir) {
			c.found = append(c.found, dir)
			added = append(added, dir)
		}
	}
	found, blocked := slices.Clone(c.found), slices.Clone(c.blocked)
	c.mu.Unlock()
	c.sinks.RecordFoundDirs(found)
	if reportable := c.reportableDirs(added, blocked); len(reportable) > 0 {
		c.emit(c.reportableDirs(found, blocked))
	}
	return true
}

// SessionEnv is the scanned environment of the live claude running session id. It returns false when the scan found no
// launcher or fast-mode information for the session.
func (c *ClaudeDirs) SessionEnv(id string) (claude.ProcEnv, bool) {
	c.Refresh()
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.bySession[id]
	return e, ok
}

// SessionRun is the live claude running session id as the last scan saw it (false when none was seen, two were, or the
// scan cannot read command lines here).
func (c *ClaudeDirs) SessionRun(id string) (ClaudeRun, bool) {
	c.Refresh()
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.runs[id]
	return r, ok
}

// ProcessConfigDir returns CLAUDE_CONFIG_DIR from pid's own environment when readable, falling back to the cached
// byPID map. Tests without a process scan skip real host environment reads unless they install ProcEnv.
func (c *ClaudeDirs) ProcessConfigDir(pid int) string {
	if pid <= 0 {
		return ""
	}
	if _, scoped := c.env.SessionScopeClaudeDir(); scoped {
		return ""
	}
	c.mu.Lock()
	cached := c.byPID[pid]
	c.mu.Unlock()
	if env, err := c.procs.Environ(pid); err == nil {
		if pe := claude.ParseProcEnv(env); pe.ConfigDir != "" {
			return pe.ConfigDir
		}
	}
	return cached
}

// scanClaudeProcesses maps this user's running claude processes to the variables ProcEnv keeps from their environment
// and command line. Linux and macOS read the environment of the claudes in the shared walk of this user's processes
// (userProcesses: /proc, or macOS's process table), and nobody else's; Windows reads the process table
// (scanClaudeProcessesOS). Windows keeps no command line, and so leaves out the processes that set none of the
// variables (default directory and endpoint): how the start's --mcp-config path reaches claude through PowerShell and
// Git Bash is not verified, and a different spelling would list every Agent off its launcher (offlauncher.go).
func scanClaudeProcesses() map[int]claude.ProcEnv {
	out, _ := scanClaudeProcessesChecked()
	return out
}

// scanClaudeProcessesChecked reports whether it read the complete process set: every process of this user, every
// command line, and the environment of every claude. Discovery may omit an expired temporary root only when this is
// true; a failure to tell must keep the root. A process that exited while being read does not make the scan incomplete
// unless a Windows PEB/command-line read was short or unparseable; that result stays incomplete rather than treating
// an unknown process as evidence that no live Claude uses a root.
func scanClaudeProcessesChecked() (map[int]claude.ProcEnv, bool) {
	return scanClaudeProcessesCheckedMode(false)
}

// scanClaudeProcessesCheckedFresh bypasses the shared process snapshot (Linux, macOS). Discovery calls it immediately
// before hiding a temporary root; otherwise a process that started after that snapshot but before discovery could
// still be missed for the snapshot's ten-second lifetime.
func scanClaudeProcessesCheckedFresh() (map[int]claude.ProcEnv, bool) {
	return scanClaudeProcessesCheckedMode(true)
}

func scanClaudeProcessesCheckedMode(fresh bool) (map[int]claude.ProcEnv, bool) {
	out := map[int]claude.ProcEnv{}
	if runtime.GOOS == "windows" {
		return scanClaudeProcessesOSChecked()
	}
	if procs, complete, ok := hostproc.UserProcessArgv(fresh); ok {
		for pid, argv := range procs {
			if !claude.IsClaudeCmd(argv) {
				continue // read no environments of other processes
			}
			env, err := hostproc.ReadProcEnviron(pid)
			if err != nil {
				if !os.IsNotExist(err) { // exited since the walk is fine; unreadable is not
					complete = false
				}
				continue
			}
			pe := claude.ParseProcEnv(env)
			pe.Cmd, pe.MCPConfig = true, claude.MCPConfigs(argv)
			if !claude.ArgsHasPrintFlag(argv) {
				pe.SessionID = claude.ArgvSessionID(argv, nodeclient.ValidSessionID)
			}
			if s := claude.SettingsFlag(argv); s != "" {
				pe.Settings = claude.ResolveProcSettingsPath(s, procCwd(pid))
			}
			out[pid] = pe
		}
		return out, complete
	}
	return scanClaudeProcessesPS()
}

// scanClaudeProcessesPS is the scan from `ps -E`, which prints every process of the user with its environment: what
// macOS runs when its process table cannot be listed in-process (hostproc.UserProcessArgv).
func scanClaudeProcessesPS() (map[int]claude.ProcEnv, bool) {
	out := map[int]claude.ProcEnv{}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	b, err := exec.CommandContext(ctx, "ps", "-E", "-ww", "-o", "pid=,command=", "-U", strconv.Itoa(os.Getuid())).Output()
	if err != nil {
		return out, false
	}
	return parsePSEnvChecked(string(b))
}

func parsePSEnvChecked(s string) (map[int]claude.ProcEnv, bool) {
	out, complete := claude.ParsePSEnvChecked(s)
	for pid, pe := range out {
		if pe.Settings != "" {
			pe.Settings = claude.ResolveProcSettingsPath(pe.Settings, procCwd(pid))
			out[pid] = pe
		}
	}
	return out, complete
}

// procCwd returns the live process's working directory on Linux via /proc/<pid>/cwd, or "" when unavailable.
func procCwd(pid int) string {
	if runtime.GOOS != "linux" || pid <= 0 {
		return ""
	}
	cwd, err := os.Readlink("/proc/" + strconv.Itoa(pid) + "/cwd")
	if err != nil {
		return ""
	}
	return cwd
}

// RefreshForce bypasses the scan interval and generation check (plugin callback refresh).
func (c *ClaudeDirs) RefreshForce() bool { return c.refresh(true, nil) }

// ScanClaudeProcesses reads this user's Claude processes without any cached scan state.
func ScanClaudeProcesses() map[int]claude.ProcEnv { return scanClaudeProcesses() }
