package orchestrator

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/profile"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/quota"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/usagedir"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	agyStatusTimeout  = quota.StatusTimeout
	agyStatusCacheTTL = 5 * time.Minute
	agyUsageParallel  = 3
)

// agyUsageLaunchers returns the current launcher list and the path-source scripts map.
func (w *Windows) agyUsageLaunchers(ctx context.Context) ([]proto.Launcher, map[string]string) {
	launchers, scripts := w.sources.usageLaunchers(ctx)
	return launchers, scripts
}

// collectAgyWrapperUsage polls due wrappers outside the usage lock. Empty or failed reads back off, invalidate cached
// wrapper identity, and retain the last sample. Manual refreshes bypass interval/backoff throttling and re-verify cached
// wrapper identities via ACP GetUserStatus. Scheduled rounds that observe distinct Antigravity AccountKeys sharing
// identical non-empty timed window ResetsAt values (to the second) run at most one bounded ACP recheck pass.
func (w *Windows) collectAgyWrapperUsage(
	ctx context.Context,
	previous map[string]agyProbeState,
	existing map[string]proto.UsageNodeAccount,
	found map[string]proto.UsageNodeAccount,
	force bool,
) map[string]agyProbeState {
	if ctx.Err() != nil {
		return nil
	}
	launchers, scripts := w.agyUsageLaunchers(ctx)
	if len(launchers) == 0 || ctx.Err() != nil {
		return nil
	}

	now := w.nowTime()
	usageRoot := ""
	if w.Dir() != "" {
		usageRoot = filepath.Join(w.Dir(), usagedir.Folder)
		usagedir.Sweep(usageRoot, now)
	}
	allWrappers := make(map[string]agyLauncher)
	var due []agyLauncher
	for _, l := range launchers {
		if !usagequota.IsAgyWrapperLauncher(l) && l.Source != proto.AgyProfileSource {
			continue
		}
		target := agyLauncher{name: l.Name, usageRoot: usageRoot}
		if l.Source == proto.AgyProfileSource {
			target.profileID = string(l.ProfileID)
		} else if l.Source == "path" {
			target.path = scripts[l.Name]
		}
		sourceKey := target.sourceKey()
		if _, seen := allWrappers[sourceKey]; seen {
			continue
		}
		allWrappers[sourceKey] = target
		if !force && now.Before(previous[l.Name].next) {
			continue
		}
		due = append(due, target)
	}
	if len(due) == 0 || ctx.Err() != nil {
		return nil
	}

	updates := make(map[string]agyProbeState)
	failedSources := make(map[string]bool)
	var mu sync.Mutex
	probeTargets := func(targets []agyLauncher, forceIdentity bool) {
		var probes errgroup.Group
		probes.SetLimit(agyUsageParallel)
		for _, target := range targets {
			if ctx.Err() != nil {
				break
			}
			target := target
			probes.Go(func() error {
				if ctx.Err() != nil {
					return nil
				}
				if forceIdentity || previous[target.name].failed {
					w.agyWrapper.InvalidateIdentity(agyWrapperStateKey(target))
				}
				started := w.nowTime()
				probeCtx, cancel := context.WithTimeout(ctx, AgyProbeTimeout)
				defer cancel()
				var account proto.UsageNodeAccount
				switch {
				case target.profileID != "":
					account = w.probeAgyProfileUsage(probeCtx, target)
				case w.agyProbe != nil:
					account = w.agyProbe(probeCtx, target)
				default:
					account = w.probeAgyWrapperUsage(probeCtx, target)
				}
				if ctx.Err() != nil {
					return nil
				}
				mu.Lock()
				defer mu.Unlock()
				sourceKey := target.sourceKey()
				if probeCtx.Err() != nil || len(account.Windows) == 0 {
					w.agyWrapper.InvalidateIdentity(agyWrapperStateKey(target))
					updates[target.name] = agyProbeState{next: started.Add(AgyErrorBackoff), failed: true}
					failedSources[sourceKey] = true
					delete(found, sourceKey)
					return nil
				}
				updates[target.name] = agyProbeState{next: started.Add(AgyMinInterval)}
				delete(failedSources, sourceKey)
				account.SourceKey = sourceKey
				account.Launchers = []string{target.name}
				found[sourceKey] = account
				return nil
			})
		}
		_ = probes.Wait()
	}

	probeTargets(due, force)
	if ctx.Err() != nil {
		return nil
	}
	if !force {
		if colliding := collidingAgyWrapperTargets(existing, found, allWrappers, failedSources, w.nowTime()); len(colliding) > 0 {
			probeTargets(colliding, true)
			if ctx.Err() != nil {
				return nil
			}
		}
	}
	return updates
}

func (w *Windows) probeAgyProfileUsage(ctx context.Context, launcher agyLauncher) proto.UsageNodeAccount {
	ctx, done := w.sources.trackProfileCall(ctx, launcher.profileID)
	defer done()
	var empty proto.UsageNodeAccount
	env, err := w.sources.profileEnv(launcher.profileID)
	if err != nil {
		return empty
	}
	launcher.path, launcher.profileEnv, launcher.gemini = w.sources.builtinAgyPath(), env, filepath.Join(env["HOME"], ".gemini")
	if launcher.path == "" {
		return empty
	}
	before, email, signedIn, err := profile.ReadSignInAccount(w.Home(), launcher.profileID)
	if err != nil || !signedIn {
		return empty
	}
	var account proto.UsageNodeAccount
	var status int
	if w.agyCLIProbe != nil {
		account, status = w.agyCLIProbe(ctx, launcher)
	} else {
		account, status = ProbeAgyWrapperCLI(
			w.agyUsageDeps(launcher), ctx, &w.agyWrapper, agyWrapperStateKey(launcher), launcher.usageRoot, launcher.gemini,
		)
	}
	if after, _, _, err := profile.ReadSignInAccount(w.Home(), launcher.profileID); status != quota.CLIStatusRead || err != nil || before != after {
		return empty
	}
	account.AccountKey, account.AccountLabel = profile.UsageAccount(before, email)
	return account
}

// filterAgyProfileUsage drops managed-profile readings whose profile is no longer in the launcher catalog.
func (w *Windows) filterAgyProfileUsage(view map[string]proto.UsageNodeAccount) {
	var eligible map[string]bool
	for source := range view {
		if !strings.HasPrefix(source, proto.AgyProfileSource+":") {
			continue
		}
		if eligible == nil {
			eligible = make(map[string]bool)
			for _, profile := range w.sources.profileLaunchers() {
				eligible[profile.QuotaScope] = true
			}
		}
		if !eligible[source] {
			delete(view, source)
		}
	}
}

func collidingAgyWrapperTargets(
	existing, found map[string]proto.UsageNodeAccount,
	wrappers map[string]agyLauncher,
	failedSources map[string]bool,
	now time.Time,
) []agyLauncher {
	names := make(map[string]string, len(wrappers))
	for source, l := range wrappers {
		names[source] = l.name
	}
	colliding := usagequota.CollidingAgyWrapperTargets(existing, found, names, failedSources, now)
	out := make([]agyLauncher, 0, len(colliding))
	for _, source := range colliding {
		if l, ok := wrappers[source]; ok {
			out = append(out, l)
		}
	}
	return out
}

// agyUsageDeps binds the orchestrator driver's narrow host ports to the node clock and process seams.
func (w *Windows) agyUsageDeps(launcher agyLauncher) AgyUsageDeps {
	return NewAgyUsageDeps(
		w.nowTime,
		func(ctx context.Context, dir string, args []string, shellArgs string) *exec.Cmd {
			return w.agyWrapperCommand(ctx, launcher, dir, args, shellArgs)
		},
		w.ports.killGroupOnCancel,
		w.ports.msysCmdLine,
		w.ports.scriptPath,
		w.ports.agyWrapperGemini,
	)
}

func (w *Windows) probeAgyWrapperUsage(ctx context.Context, launcher agyLauncher) proto.UsageNodeAccount {
	key := agyWrapperStateKey(launcher)
	deps := w.agyUsageDeps(launcher)
	return w.agyWrapper.ProbeWrapper(
		ctx,
		key,
		launcher.gemini,
		w.nowTime,
		func(ctx context.Context, gemini string) (proto.UsageNodeAccount, int) {
			if w.agyCLIProbe != nil {
				l := launcher
				l.gemini = gemini
				return w.agyCLIProbe(ctx, l)
			}
			return ProbeAgyWrapperCLI(deps, ctx, &w.agyWrapper, key, launcher.usageRoot, gemini)
		},
		func(ctx context.Context) (proto.UsageNodeAccount, usagequota.AgyIdentity, bool) {
			if w.agyACPProbe != nil {
				return w.agyACPProbe(ctx, launcher)
			}
			return ProbeAgyWrapperACP(deps, ctx, &w.agyWrapper, key, launcher.profileEnv == nil)
		},
	)
}

// agyUsageCommand runs the launcher's ACP worker in dir.
func (w *Windows) agyUsageCommand(ctx context.Context, launcher agyLauncher, logPath, dir string) *exec.Cmd {
	return w.agyWrapperCommand(ctx, launcher, dir, []string{"acp", "--log-file", logPath}, "acp --log-file "+w.ports.scriptPath(logPath))
}

// agyWrapperCommand runs the launcher with args in dir: directly when it is a script on PATH, else through the login
// shell with shellArgs, the same words quoted for it. Dir is set before the environment is read.
func (w *Windows) agyWrapperCommand(ctx context.Context, launcher agyLauncher, dir string, args []string, shellArgs string) *exec.Cmd {
	if launcher.profileEnv != nil {
		cmd := exec.CommandContext(ctx, launcher.path, args...)
		cmd.Dir = dir
		cmd.Env = profile.ProcessEnv(cmd.Environ(), launcher.profileEnv)
		return cmd
	}
	var cmd *exec.Cmd
	if launcher.path != "" && runtime.GOOS != "windows" {
		cmd = exec.CommandContext(ctx, launcher.path, args...)
	} else {
		command := osproc.ShellQuote(launcher.name)
		if launcher.path != "" {
			command = w.ports.scriptPath(launcher.path)
		}
		if runtime.GOOS == "windows" {
			name := launcher.name
			if launcher.path != "" {
				name = launcher.path
			}
			cmd = w.ports.loginShell(ctx, "& "+w.ports.powerShellQuote(name)+w.ports.localShellArgs(args))
		} else {
			cmd = w.ports.loginShell(ctx, command+" "+shellArgs)
		}
	}
	cmd.Dir = dir
	const configDir = "ANTIGRAVITY_CLI_CONFIG_DIR"
	dataDir := os.Getenv(configDir)
	if dataDir != "" && !filepath.IsAbs(dataDir) {
		if abs, err := filepath.Abs(dataDir); err == nil {
			dataDir = abs
			cmd.Env = append(cmd.Environ(), configDir+"="+abs)
		}
	}
	if dataDir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return cmd
		}
		dataDir = filepath.Join(home, ".gemini", "antigravity-cli")
	}
	if env := cmd.Environ(); agy.KeepsFileSignIn(env, dataDir) {
		cmd.Env = append(env, agy.FileSignInEnv+"=1")
	}
	return cmd
}

// parseAgyUserStatusJSON parses the user-status payload for tests and the HTTP fallback.
func parseAgyUserStatusJSON(payload []byte) (usagequota.AgyIdentity, bool) {
	us, ok := quota.ParseUserStatusJSON(payload)
	if !ok {
		return usagequota.AgyIdentity{}, false
	}
	return usagequota.AgyIdentity{
		Name: us.Name, Plan: us.Plan, AccountKey: usagequota.AgyAccountKey(us.Email),
	}, true
}
