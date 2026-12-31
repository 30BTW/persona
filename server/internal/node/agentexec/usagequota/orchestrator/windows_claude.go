package orchestrator

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	// Embed IANA time zones so /usage reset lines parse on platforms without a system zone database.
	_ "time/tzdata"

	"golang.org/x/sync/errgroup"

	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/proto"
)

const claudeUsagePollParallel = 4

// collectClaudeCLIUsage polls each eligible Claude config directory outside the quota lock and returns updated
// probe timestamps alongside any collected accounts written into found.
func (w *Windows) collectClaudeCLIUsage(
	ctx context.Context,
	dirs []string,
	prevProbes map[string]claudeProbeState,
	found map[string]proto.UsageNodeAccount,
) map[string]claudeProbeState {
	if len(dirs) == 0 || ctx.Err() != nil {
		return nil
	}
	now := w.nowTime().UTC()
	singleDirStatusFresh := len(dirs) == 1 && usagequota.HasFreshClaudeStatusFile(found, now)

	type target struct {
		dir             string
		real            string
		noPrintFallback bool
	}
	var targets []target
	for _, dir := range dirs {
		real := w.realPath(dir)
		prev, seen := prevProbes[real]
		active := seen && w.claudeDirActiveSince(dir, real, prev.at)
		if !usagequota.ShouldProbeClaudeDir(now, prev.at, prev.hasWindows, prev.nextReset, seen, active, singleDirStatusFresh) {
			continue
		}
		targets = append(targets, target{dir: dir, real: real, noPrintFallback: prev.noPrintFallback})
	}
	if len(targets) == 0 {
		return nil
	}
	defaultUserDir := w.realPath(filepath.Join(w.Home(), ".claude"))
	inheritedConfigDir := strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR"))
	inheritedIsDefault := inheritedConfigDir != "" && w.realPath(proto.ExpandHome(inheritedConfigDir, w.Home())) == defaultUserDir

	type probeResult struct {
		real    string
		account proto.UsageNodeAccount
		probe   claudeProbeState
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
			env := usagequota.ClaudeUsageEnv(w.sources.seedEnv(), configDir)
			// The directory's own settings, not the env's: a default ~/.claude probed with CLAUDE_CONFIG_DIR unset is
			// still read from its own settings.json.
			settings := w.ports.claudeSettings(t.dir)
			deps := NewClaudeUsageDeps(
				w.nowTime,
				w.claudeCommandFn,
				w.ports.writeTempFile,
				w.ports.killGroupOnCancel,
				w.ports.msysCmdLine,
			)
			acct, ok, modelTurn := ReadClaudeCLIUsage(deps, ctx, configDir, env, settings, !t.noPrintFallback)
			if ctx.Err() != nil {
				return nil // canceled by disable/shutdown; do not record a probe timestamp
			}
			finishedAt := w.nowTime().UTC()
			res := probeResult{
				real: t.real,
				ran:  true,
				probe: claudeProbeState{
					at:              finishedAt,
					hasWindows:      ok && len(acct.Windows) > 0,
					nextReset:       usagequota.EarliestReset(acct.Windows),
					noPrintFallback: t.noPrintFallback || modelTurn,
				},
			}
			if ok && len(acct.Windows) > 0 {
				local := ReadClaudeLocalPlan(usagequota.ClaudeGlobalConfigPath(w.Home(), configDir))
				usagequota.ApplyClaudeLocalPlan(&acct, local.Plan(), local.FromDisplayName(), local.AccountKey())
				source := usagequota.ClaudeUsagePrefix + usagequota.HashKey(t.real)
				res.account = proto.UsageNodeAccount{UsageAccount: acct, AccountKey: local.AccountKey(), SourceKey: source}
			}
			results[i] = res
			return nil
		})
	}
	_ = reads.Wait()

	updates := map[string]claudeProbeState{}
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

// claudeDirActiveSince reports whether Claude Code is currently running in real or modified its local activity
// files (history.jsonl, sessions/, projects/) after since.
func (w *Windows) claudeDirActiveSince(dir, real string, since time.Time) bool {
	for _, pidDir := range w.sources.claudeProcessDirs() {
		if pidDir == "" {
			continue
		}
		if w.realPath(proto.ExpandHome(pidDir, w.Home())) == real {
			return true
		}
	}
	if !w.sources.dirReadable(dir) {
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

// claudeCommand builds the subprocess that runs the built-in claude launcher for one probe; tests replace it.
func (w *Windows) defaultClaudeCommand(ctx context.Context, configDir string, env []string, args []string, withEndMarker bool) (*exec.Cmd, error) {
	if w.ports.claudeCommand != nil {
		if cmd, err := w.ports.claudeCommand(ctx, configDir, env, args, withEndMarker); cmd != nil || err != nil {
			return cmd, err
		}
	}
	shell, err := w.ports.interactiveShell()
	if err != nil {
		return nil, err
	}
	script := usagequota.ClaudeUsageShellScript(configDir, withEndMarker, w.ports.scriptPath)
	cmd := exec.CommandContext(ctx, shell, append([]string{"-ic", script, "persona"}, args...)...)
	if runtime.GOOS == "windows" {
		command := w.ports.commandInProfile("& 'claude'", configDir, w.ports.powerShellQuote) + w.ports.localShellArgs(args)
		if withEndMarker {
			command += "; $personaUsageExit = $LASTEXITCODE; [Console]::Out.WriteLine(" + w.ports.powerShellQuote("\n"+usagequota.ClaudeUsageEndMarker+"\n") + "); $global:LASTEXITCODE = $personaUsageExit"
		}
		cmd = w.ports.loginShell(ctx, command)
	}
	cmd.Env = env
	return cmd, nil
}
