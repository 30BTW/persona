package node

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	// Embed IANA time zones so /usage reset lines parse on platforms without a system zone database.
	_ "time/tzdata"

	"golang.org/x/sync/errgroup"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdiscovery"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota/orchestrator"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// Claude Code subscription usage via the local CLI (#12412, docs/server/usage-windows.md).
//
// Persona never reads Claude's OAuth tokens or calls /api/oauth/usage directly. Instead, in a bounded background poll
// (mirroring usagewindows_codex.go), the node invokes the computer's built-in `claude` launcher through the user's
// login shell (so shell functions, aliases, and PATH wrappers match what the user runs) without sending a model
// request:
//
//   1. Preferred: stream-json control protocol (`initialize`, then `get_usage` with `skip_behaviors: true`), which
//      returns structured JSON (`rate_limits_available`, `subscription_type`, `five_hour`, `seven_day`, `model_scoped`,
//      `limits[]`) with RFC 3339 timestamps.
//   2. Fallback: `claude -p /usage --output-format json --verbose` when the CLI rejects `get_usage` as unsupported or
//      reports `rate_limits_available: true` with no windows (for example `rate_limits: null` in a fresh process),
//      reading `usage_report.rate_limits` first and falling back to `/usage`'s printed text.
//
// Each probe's claude signs in the way one started in that directory does: the settings it passes carry that
// directory's own sign-in vocabulary (`sessionassistant.GuestSettingsKeys` of its `settings.json`: the `env` a launcher keeps its
// gateway, proxy and certificates in, its login keys and model), because `--setting-sources ""` leaves them out
// (#25907). A directory that keeps its routing there otherwise answered no windows and fell back to the default
// credential store while a live session of that launcher used the same directory.
//
// Each config directory is probed at most once per claudeUsageMinInterval, and after the first poll only when Claude
// Code was active in that directory or a previously observed window has reset. A directory that answered no windows is
// re-read only at the usagequota.ClaudeIdleBackoff interval even while it is active: activity there cannot make a probe that cannot sign
// in succeed, and a round costs one process per directory. A fresh status-line file (`usage/claude*.json`) still wins
// over a CLI reading for the same account.

const claudeUsagePollParallel = 4

// claudeUsageCommand builds the subprocess that runs the built-in `claude` launcher for one probe; swapped in tests.
var claudeUsageCommand = defaultClaudeUsageCommand

type claudeUsageProbe struct {
	at              time.Time
	hasWindows      bool
	nextReset       time.Time
	noPrintFallback bool
}

// usageWindowClaudeDirs lists existing Claude Code config directories to poll, deduplicated by real path.
func (n *Node) usageWindowClaudeDirs() []string {
	resolve := n.claudeDirResolver()
	seen := map[string]bool{}
	var out []string
	for _, dir := range n.claudeConfigDirs() {
		if dir == "" {
			continue
		}
		// Starting Claude elsewhere would create an unused config directory or stall on an unreadable mount.
		if real, err := resolve(dir); err == nil && !seen[real] {
			seen[real] = true
			out = append(out, dir)
		}
	}
	return out
}

// collectClaudeCLIUsage polls each eligible Claude config directory outside the usageWin lock and returns updated
// probe timestamps alongside any collected accounts written into found.
func (n *Node) collectClaudeCLIUsage(ctx context.Context, dirs []string, prevProbes map[string]claudeUsageProbe, found map[string]proto.UsageNodeAccount) map[string]claudeUsageProbe {
	if len(dirs) == 0 || ctx.Err() != nil {
		return nil
	}
	now := n.usageNow().UTC()
	singleDirStatusFresh := len(dirs) == 1 && usagequota.HasFreshClaudeStatusFile(found, now)

	type target struct {
		dir             string
		real            string
		noPrintFallback bool
	}
	var targets []target
	for _, dir := range dirs {
		real := realPath(dir)
		prev, seen := prevProbes[real]
		active := seen && n.claudeDirActiveSince(dir, real, prev.at)
		if !usagequota.ShouldProbeClaudeDir(now, prev.at, prev.hasWindows, prev.nextReset, seen, active, singleDirStatusFresh) {
			continue
		}
		targets = append(targets, target{dir: dir, real: real, noPrintFallback: prev.noPrintFallback})
	}
	if len(targets) == 0 {
		return nil
	}
	defaultUserDir := realPath(filepath.Join(n.home, ".claude"))
	inheritedConfigDir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
	inheritedIsDefault := inheritedConfigDir != "" && realPath(proto.ExpandHome(inheritedConfigDir, n.home)) == defaultUserDir

	type probeResult struct {
		real    string
		account proto.UsageNodeAccount
		probe   claudeUsageProbe
		ran     bool
	}
	results := make([]probeResult, len(targets))
	var reads errgroup.Group
	reads.SetLimit(claudeUsagePollParallel)
	for i, t := range targets {
		if ctx.Err() != nil {
			break
		}
		reads.Go(func() error {
			configDir := ""
			if t.real != defaultUserDir || inheritedIsDefault {
				configDir = t.dir
			}
			env := usagequota.ClaudeUsageEnv(desktopSeedEnv(os.Environ()), configDir)
			// The directory's own settings, not the env's: a default ~/.claude probed with CLAUDE_CONFIG_DIR unset is
			// still read from its own settings.json.
			settings := claudeUsageSettings(t.dir, n.home)
			acct, ok, modelTurn := orchestrator.ReadClaudeCLIUsage(
				orchestrator.NewClaudeUsageDeps(
					n.usageNow,
					func(ctx context.Context, configDir string, env []string, args []string, withEndMarker bool) (*exec.Cmd, error) {
						return claudeUsageCommand(ctx, configDir, env, args, withEndMarker)
					},
					writeTempFile,
					killGroupOnCancel,
					msysCmdLine,
				), ctx, configDir, env, settings, !t.noPrintFallback)
			if ctx.Err() != nil {
				return nil // canceled by disable/shutdown; do not record a probe timestamp
			}
			// When it finished: the probe's own claude writes in the directory (its sessions/<pid>.json, removed again as
			// it exits), and taken as activity since a start time that made every directory look active at the next
			// round, so each was probed every usagequota.ClaudeMinInterval for good (#19447).
			finishedAt := n.usageNow().UTC()
			res := probeResult{
				real: t.real,
				ran:  true,
				probe: claudeUsageProbe{
					at:              finishedAt,
					hasWindows:      ok && len(acct.Windows) > 0,
					nextReset:       usagequota.EarliestReset(acct.Windows),
					noPrintFallback: t.noPrintFallback || modelTurn,
				},
			}
			if ok && len(acct.Windows) > 0 {
				local := orchestrator.ReadClaudeLocalPlan(usagequota.ClaudeGlobalConfigPath(n.home, configDir))
				usagequota.ApplyClaudeLocalPlan(&acct, local.Plan(), local.FromDisplayName(), local.AccountKey())
				source := usagequota.ClaudeUsagePrefix + usagequota.HashKey(t.real)
				res.account = proto.UsageNodeAccount{UsageAccount: acct, AccountKey: local.AccountKey(), SourceKey: source}
			}
			results[i] = res
			return nil
		})
	}
	_ = reads.Wait()

	updates := map[string]claudeUsageProbe{}
	for _, res := range results {
		if !res.ran {
			continue
		}
		updates[res.real] = res.probe
		if len(res.account.Windows) > 0 {
			found[res.account.SourceKey] = res.account
		}
	}
	return updates
}

var claudeActiveRealPath = realPath

// claudeDirActiveSince reports whether Claude Code is currently running in real or modified its local activity files
// (history.jsonl, sessions/, projects/) after since.
func (n *Node) claudeDirActiveSince(dir, real string, since time.Time) bool {
	if d := n.cdirs; d != nil {
		d.mu.Lock()
		var pidDirs []string
		for _, pidDir := range d.byPID {
			if pidDir != "" {
				pidDirs = append(pidDirs, pidDir)
			}
		}
		d.mu.Unlock()
		for _, pidDir := range pidDirs {
			if claudeActiveRealPath(proto.ExpandHome(pidDir, n.home)) == real {
				return true
			}
		}
	}
	if _, ok := n.dirReadable(dir, time.Now().Add(n.dirProbes.ListBudget())); !ok {
		return false
	}
	if st, err := os.Stat(filepath.Join(dir, "history.jsonl")); err == nil && st.ModTime().After(since) {
		return true
	}
	for _, sub := range []string{"sessions", "projects"} {
		p := filepath.Join(dir, sub)
		if st, err := os.Stat(p); err == nil && st.ModTime().After(since) {
			return true
		}
		entries, err := os.ReadDir(p)
		if err != nil {
			continue
		}
		for _, e := range entries {
			if info, err := e.Info(); err == nil && info.ModTime().After(since) {
				return true
			}
		}
	}
	return false
}

// claudeUsageSettings is the --settings JSON the probe's claude gets for the config directory dir: hooks off, since a
// background poll runs none, plus the sign-in vocabulary of that directory's own settings.json (sessionassistant.GuestSettingsKeys: its
// env, login keys and model, env merged by name). `--setting-sources ""` keeps the rest of that file out and always
// leaves flag settings in, so what a launcher keeps its routing in reaches this claude without its hooks, plugins,
// permissions or status line reaching the poll (#25907, #3862, docs/lessons/agents.md). A missing or malformed file
// changes nothing beyond hooks off, the way Claude Code starts without it too. The caller writes the result 0600 and
// never into argv: that env can hold a launcher's token.
func claudeUsageSettings(dir, home string) []byte {
	s := map[string]any{"disableAllHooks": true}
	if dir != "" {
		if own, err := readLauncherSettings(filepath.Join(dir, "settings.json"), dir, home); err == nil {
			nodekit.KeepGuestSettings(s, own, sessionassistant.GuestSettingsKeys)
		}
	}
	b, err := json.Marshal(s)
	if err != nil { // only a value json cannot render: hooks off alone then
		return []byte(`{"disableAllHooks":true}`)
	}
	return b
}

func defaultClaudeUsageCommand(ctx context.Context, configDir string, env []string, args []string, withEndMarker bool) (*exec.Cmd, error) {
	shell, err := interactiveShell()
	if err != nil {
		return nil, err
	}
	script := usagequota.ClaudeUsageShellScript(configDir, withEndMarker, scriptPath)
	cmd := exec.CommandContext(ctx, shell, append([]string{"-ic", script, "persona"}, args...)...)
	if runtime.GOOS == "windows" {
		command := commandInProfile("& 'claude'", configDir, powerShellQuote) + localShellArgs(args)
		if withEndMarker {
			command += "; $personaUsageExit = $LASTEXITCODE; [Console]::Out.WriteLine(" + powerShellQuote("\n"+usagequota.ClaudeUsageEndMarker+"\n") + "); $global:LASTEXITCODE = $personaUsageExit"
		}
		cmd = loginShell(ctx, command)
	}
	cmd.Env = env
	return cmd, nil
}

// claudeConfigPathForDir resolves the .claude.json path for a discovered Claude config directory dir when enriching
// a single unnamed status-line drop. For non-default directories it always returns <dir>/.claude.json. For the
// default ~/.claude directory, Claude Code uses ~/.claude.json when CLAUDE_CONFIG_DIR is unset and
// ~/.claude/.claude.json when CLAUDE_CONFIG_DIR=~/.claude is set explicitly (fork_resume_test.go):
//   - If plain Claude on this node is explicitly pinned to CLAUDE_CONFIG_DIR=~/.claude (via session scope, inherited
//     CLAUDE_CONFIG_DIR, or claude_start_dir), return ~/.claude/.claude.json.
//   - Otherwise, if both ~/.claude.json and ~/.claude/.claude.json exist (or another explicit default-path profile is
//     recorded via launchers/sessions/cdirs alongside ~/.claude.json), two distinct profiles share ~/.claude so an
//     unnamed drop is ambiguous: return "" instead of guessing.
//   - If only ~/.claude/.claude.json exists, return ~/.claude/.claude.json; otherwise return ~/.claude.json.
func (n *Node) claudeConfigPathForDir(dir string) string {
	if dir == "" {
		return ""
	}
	defaultUserDir := realPath(filepath.Join(n.home, ".claude"))
	if realPath(dir) != defaultUserDir {
		return usagequota.ClaudeGlobalConfigPath(n.home, dir)
	}
	defaultFile := usagequota.ClaudeGlobalConfigPath(n.home, "")
	explicitFile := usagequota.ClaudeGlobalConfigPath(n.home, dir)
	if n.explicitPlainClaudeDefaultDir(defaultUserDir) {
		return explicitFile
	}
	hasDefault := codexdiscovery.IsRegularFile(defaultFile)
	hasExplicit := codexdiscovery.IsRegularFile(explicitFile)
	if hasExplicit {
		if hasDefault {
			return ""
		}
		return explicitFile
	}
	if n.hasExplicitClaudeDefaultProfile(defaultUserDir) {
		if hasDefault {
			return ""
		}
		return explicitFile
	}
	return defaultFile
}

func (n *Node) explicitPlainClaudeDefaultDir(defaultUserDir string) bool {
	matchesDefault := func(raw string) bool {
		raw = strings.TrimSpace(raw)
		if raw == "" || raw == "default" {
			return false
		}
		return realPath(proto.ExpandHome(raw, n.home)) == defaultUserDir
	}
	if n.sessionScope != nil && matchesDefault(n.sessionScope.claude) {
		return true
	}
	if matchesDefault(os.Getenv("CLAUDE_CONFIG_DIR")) {
		return true
	}
	if d := n.claudeStartDir.Load(); d != nil && matchesDefault(*d) {
		return true
	}
	return false
}

func (n *Node) hasExplicitClaudeDefaultProfile(defaultUserDir string) bool {
	matchesDefault := func(raw string) bool {
		raw = strings.TrimSpace(raw)
		if raw == "" || raw == "default" {
			return false
		}
		return realPath(proto.ExpandHome(raw, n.home)) == defaultUserDir
	}
	if n.state != nil {
		for _, dir := range n.state.configDirs() {
			if matchesDefault(dir) {
				return true
			}
		}
	}
	if d := n.cdirs; d != nil {
		d.mu.Lock()
		for _, dir := range d.explicit {
			if matchesDefault(dir) {
				d.mu.Unlock()
				return true
			}
		}
		for _, dir := range d.byPID {
			if matchesDefault(dir) {
				d.mu.Unlock()
				return true
			}
		}
		d.mu.Unlock()
	}
	n.managed.mu.Lock()
	for id, l := range n.managed.byID {
		if l.Withheld {
			if pulled, ok := n.managed.full[id]; ok && pulled.Rev == l.Rev {
				l = pulled
			}
		}
		for _, kv := range launcherEnvVars(l.Env) {
			if kv[0] == "CLAUDE_CONFIG_DIR" && matchesDefault(kv[1]) {
				n.managed.mu.Unlock()
				return true
			}
		}
	}
	n.managed.mu.Unlock()
	return false
}
