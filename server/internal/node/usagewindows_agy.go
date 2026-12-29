package node

import (
	"context"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sync/errgroup"

	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/profile"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/quota"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/usagedir"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota/orchestrator"
	"github.com/nwverse/persona/server/internal/proto"
)

const (
	agyStatusTimeout  = quota.StatusTimeout
	agyStatusCacheTTL = 5 * time.Minute
	agyUsageParallel  = 3
)

type agyUsageProbe struct {
	next   time.Time
	failed bool
}

type agyUsageLauncher struct {
	name       string
	path       string
	profileID  string
	profileEnv map[string]string
	// usageRoot is the folder of usage-only directories (usagedir.Folder in the node's data directory), "" for none.
	usageRoot string
	// gemini is the ~/.gemini this launcher's agy uses when it is known: a profile's, or the one a wrapper's agy
	// process was seen with in its last ACP probe. "" reads the quota where the launcher's agy would anyway.
	gemini string
}

func (l agyUsageLauncher) sourceKey() string {
	if l.profileID != "" {
		return agyProfileScope(l.profileID)
	}
	return proto.AgyLauncherUsageSource(l.name)
}

func agyWrapperStateKey(launcher agyUsageLauncher) string {
	return launcher.name + "\x00" + launcher.path
}

// agyUsageLaunchers uses the existing launcher discovery. A cached list without wrappers needs no background shell scan.
func (n *Node) agyUsageLaunchers(ctx context.Context) []proto.Launcher {
	launcherCache.Lock()
	cached := launcherCache.list
	launcherCache.Unlock()
	if cached == nil {
		ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		list, _ := n.launchers(ctx)
		return list
	}
	for _, l := range cached {
		if usagequota.IsAgyWrapperLauncher(l) {
			return n.cachedLaunchers()
		}
	}
	return n.withAgyProfileLaunchers(nil)
}

// collectAgyWrapperUsage polls due wrappers outside the usage lock. Empty or failed reads back off, invalidate cached
// wrapper identity, and retain the last sample. Manual refreshes bypass interval/backoff throttling and re-verify
// wrapper identities via ACP GetUserStatus. Scheduled rounds that observe distinct Antigravity AccountKeys sharing
// identical non-empty timed window ResetsAt values (to the second) run at most one bounded ACP recheck pass.
func (n *Node) collectAgyWrapperUsage(
	ctx context.Context,
	previous map[string]agyUsageProbe,
	existing map[string]proto.UsageNodeAccount,
	found map[string]proto.UsageNodeAccount,
	force bool,
) map[string]agyUsageProbe {
	if ctx.Err() != nil {
		return nil
	}
	launchers := n.agyUsageLaunchers(ctx)
	if len(launchers) == 0 || ctx.Err() != nil {
		return nil
	}
	launcherCache.Lock()
	scripts := maps.Clone(launcherCache.scripts)
	launcherCache.Unlock()

	now := n.usageNow()
	usageRoot := ""
	if n.dir != "" {
		usageRoot = filepath.Join(n.dir, usagedir.Folder)
		usagedir.Sweep(usageRoot, now)
	}
	allWrappers := make(map[string]agyUsageLauncher)
	var due []agyUsageLauncher
	for _, l := range launchers {
		if !usagequota.IsAgyWrapperLauncher(l) && l.Source != agyProfileSource {
			continue
		}
		target := agyUsageLauncher{name: l.Name, usageRoot: usageRoot}
		if l.Source == agyProfileSource {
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

	updates := make(map[string]agyUsageProbe)
	failedSources := make(map[string]bool)
	var mu sync.Mutex
	probeTargets := func(targets []agyUsageLauncher, forceIdentity bool) {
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
					n.usageWin.agyWrapper.InvalidateIdentity(agyWrapperStateKey(target))
				}
				started := n.usageNow()
				probeCtx, cancel := context.WithTimeout(ctx, orchestrator.AgyProbeTimeout)
				defer cancel()
				var account proto.UsageNodeAccount
				switch {
				case target.profileID != "":
					account = n.probeAgyProfileUsage(probeCtx, target)
				case n.usageWin.agyProbe != nil:
					account = n.usageWin.agyProbe(probeCtx, target)
				default:
					account = n.probeAgyWrapperUsage(probeCtx, target)
				}
				if ctx.Err() != nil {
					return nil
				}
				mu.Lock()
				defer mu.Unlock()
				sourceKey := target.sourceKey()
				if probeCtx.Err() != nil || len(account.Windows) == 0 {
					n.usageWin.agyWrapper.InvalidateIdentity(agyWrapperStateKey(target))
					updates[target.name] = agyUsageProbe{next: started.Add(orchestrator.AgyErrorBackoff), failed: true}
					failedSources[sourceKey] = true
					delete(found, sourceKey)
					return nil
				}
				updates[target.name] = agyUsageProbe{next: started.Add(orchestrator.AgyMinInterval)}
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
		if colliding := collidingAgyWrapperTargets(existing, found, allWrappers, failedSources, n.usageNow()); len(colliding) > 0 {
			probeTargets(colliding, true)
			if ctx.Err() != nil {
				return nil
			}
		}
	}
	return updates
}

func (n *Node) probeAgyProfileUsage(ctx context.Context, launcher agyUsageLauncher) proto.UsageNodeAccount {
	ctx, done := n.trackAgyProfileCall(ctx, launcher.profileID)
	defer done()
	var empty proto.UsageNodeAccount
	env, err := enabledAgyProfileEnv(n.home, launcher.profileID)
	if err != nil {
		return empty
	}
	launcher.path, launcher.profileEnv, launcher.gemini = n.builtinAgyExecutable(), env, filepath.Join(env["HOME"], ".gemini")
	if launcher.path == "" {
		return empty
	}
	before, email, signedIn, err := profile.ReadSignInAccount(n.home, launcher.profileID)
	if err != nil || !signedIn {
		return empty
	}
	var account proto.UsageNodeAccount
	var status int
	if n.usageWin.agyCLIProbe != nil {
		account, status = n.usageWin.agyCLIProbe(ctx, launcher)
	} else {
		account, status = orchestrator.ProbeAgyWrapperCLI(
			n.agyUsageDeps(launcher), ctx, &n.usageWin.agyWrapper, agyWrapperStateKey(launcher), launcher.usageRoot, launcher.gemini,
		)
	}
	if after, _, _, err := profile.ReadSignInAccount(n.home, launcher.profileID); status != quota.CLIStatusRead || err != nil || before != after {
		return empty
	}
	account.AccountKey, account.AccountLabel = profile.UsageAccount(before, email)
	return account
}

func (n *Node) filterAgyProfileUsage(view map[string]proto.UsageNodeAccount) {
	var eligible map[string]bool
	for source := range view {
		if !strings.HasPrefix(source, agyProfileSource+":") {
			continue
		}
		if eligible == nil {
			eligible = make(map[string]bool)
			for _, profile := range n.withAgyProfileLaunchers(nil) {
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
	wrappers map[string]agyUsageLauncher,
	failedSources map[string]bool,
	now time.Time,
) []agyUsageLauncher {
	names := make(map[string]string, len(wrappers))
	for source, l := range wrappers {
		names[source] = l.name
	}
	colliding := usagequota.CollidingAgyWrapperTargets(existing, found, names, failedSources, now)
	out := make([]agyUsageLauncher, 0, len(colliding))
	for _, source := range colliding {
		if l, ok := wrappers[source]; ok {
			out = append(out, l)
		}
	}
	return out
}

// agyUsageDeps binds the orchestrator driver's narrow host ports to the node
// clock and process seams; both wrapper probe entry points share it.
func (n *Node) agyUsageDeps(launcher agyUsageLauncher) orchestrator.AgyUsageDeps {
	return orchestrator.NewAgyUsageDeps(
		n.usageNow,
		func(ctx context.Context, dir string, args []string, shellArgs string) *exec.Cmd {
			return agyWrapperCommand(ctx, launcher, dir, args, shellArgs)
		},
		killGroupOnCancel,
		msysCmdLine,
		scriptPath,
		readAgyWrapperGemini,
	)
}

func (n *Node) probeAgyWrapperUsage(ctx context.Context, launcher agyUsageLauncher) proto.UsageNodeAccount {
	key := agyWrapperStateKey(launcher)
	deps := n.agyUsageDeps(launcher)
	return n.usageWin.agyWrapper.ProbeWrapper(
		ctx,
		key,
		launcher.gemini,
		n.usageNow,
		func(ctx context.Context, gemini string) (proto.UsageNodeAccount, int) {
			if n.usageWin.agyCLIProbe != nil {
				l := launcher
				l.gemini = gemini
				return n.usageWin.agyCLIProbe(ctx, l)
			}
			return orchestrator.ProbeAgyWrapperCLI(deps, ctx, &n.usageWin.agyWrapper, key, launcher.usageRoot, gemini)
		},
		func(ctx context.Context) (proto.UsageNodeAccount, usagequota.AgyIdentity, bool) {
			if n.usageWin.agyACPProbe != nil {
				return n.usageWin.agyACPProbe(ctx, launcher)
			}
			return orchestrator.ProbeAgyWrapperACP(deps, ctx, &n.usageWin.agyWrapper, key, launcher.profileEnv == nil)
		},
	)
}

// readAgyWrapperGemini is the ~/.gemini the agy processes below pid (a wrapper's ACP probe) use
// (usagedir.GeminiBelow); "" where it can't be told (Windows has no environment reader).
func readAgyWrapperGemini(ctx context.Context, pid int) string {
	procs, err := listProcs(ctx)
	if err != nil {
		return ""
	}
	parents, names := map[int]int{}, map[int]string{}
	for p, info := range procs {
		parents[p], names[p] = info.ppid, info.cmd
	}
	args := func(p int) []byte {
		raw, _ := os.ReadFile(filepath.Join("/proc", strconv.Itoa(p), "cmdline")) // macOS: procEnvBytes starts with it
		return raw
	}
	return usagedir.GeminiBelow(pid, parents, names, args, procEnvBytes, agyRootsMaxProcs)
}

// agyUsageCommand runs the launcher's ACP worker in dir.
func agyUsageCommand(ctx context.Context, launcher agyUsageLauncher, logPath, dir string) *exec.Cmd {
	return agyWrapperCommand(ctx, launcher, dir, []string{"acp", "--log-file", logPath}, "acp --log-file "+scriptPath(logPath))
}

// agyWrapperCommand runs the launcher with args in dir: directly when it is a script on PATH, else through the login
// shell with shellArgs, the same words quoted for it. Dir is set before the environment is read, so a changed
// environment still carries PWD=dir.
func agyWrapperCommand(ctx context.Context, launcher agyUsageLauncher, dir string, args []string, shellArgs string) *exec.Cmd {
	if launcher.profileEnv != nil {
		cmd := exec.CommandContext(ctx, launcher.path, args...)
		cmd.Dir = dir
		cmd.Env = agyProfileProcessEnv(cmd.Environ(), launcher.profileEnv)
		return cmd
	}
	var cmd *exec.Cmd
	if launcher.path != "" && runtime.GOOS != "windows" {
		cmd = exec.CommandContext(ctx, launcher.path, args...)
	} else {
		command := shellQuote(launcher.name)
		if launcher.path != "" {
			command = scriptPath(launcher.path)
		}
		if runtime.GOOS == "windows" {
			name := launcher.name
			if launcher.path != "" {
				name = launcher.path
			}
			cmd = loginShell(ctx, "& "+powerShellQuote(name)+localShellArgs(args))
		} else {
			cmd = loginShell(ctx, command+" "+shellArgs)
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

type agyUsageOrigin struct {
	companion, worker int
}

type agyUsageIdentity struct {
	origin agyUsageOrigin
	at     time.Time
	value  usagequota.AgyIdentity
}

// Bind this lookup to the exact anonymous report. A newer report, account switch
// or disabled collector must not be overwritten by the asynchronous answer.
func (n *Node) backfillAgyUsage(probe *agyUsageIdentity, sampledAt time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), agyStatusTimeout)
	defer cancel()
	status := n.usageWin.agyLocalStatus
	if status == nil {
		status = probeLocalAgyUserStatus
	}
	id, ok := status(ctx, probe.origin)
	if !ok || ctx.Err() != nil || id.Name == "" && id.AccountKey == "" {
		return
	}
	st := &n.usageWin
	st.mu.Lock()
	const base = "runtime:" + agyRuntimeID
	a, exists := st.accounts[base]
	if st.off || st.agyIdentity != probe || !exists || !a.SampledAt.Equal(sampledAt) || usagequota.HasBuiltinAgyNamedOrKeyedEntry(st.accounts) {
		st.mu.Unlock()
		return
	}
	probe.value = id
	usagequota.ApplyAgyIdentity(&a.UsageAccount, id)
	if id.AccountKey != "" {
		a.AccountKey, a.SourceKey = id.AccountKey, base+":"+id.AccountKey
	}
	accounts := st.copyAccounts()
	delete(accounts, base)
	accounts[a.SourceKey] = a
	st.setAccounts(accounts, st.at)
	st.builtinAgyInferred = true
	st.mu.Unlock()
	n.persistUsageWindows()
}

func probeLocalAgyUserStatus(ctx context.Context, origin agyUsageOrigin) (usagequota.AgyIdentity, bool) {
	procs, err := agyListProcs(ctx)
	if err != nil || procs[origin.worker].cmd != agyAgent || !procUnder(procs, origin.worker, origin.companion) {
		return usagequota.AgyIdentity{}, false
	}
	for pid, process := range procs {
		if pid != origin.worker && process.cmd == agyAgent && procUnder(procs, pid, origin.companion) {
			return usagequota.AgyIdentity{}, false
		}
	}
	token := agyServerToken(ctx, origin.worker)
	client := quota.NativeHTTPClient()
	for _, l := range agyListeners(ctx, origin.worker) {
		if ctx.Err() != nil {
			break
		}
		if l.pid != origin.worker || l.addr != "127.0.0.1" {
			continue
		}
		if us, ok := quota.QueryUserStatusPort(ctx, client, l.port, token); ok {
			return usagequota.AgyIdentity{
				Name: us.Name, Plan: us.Plan, AccountKey: usagequota.AgyAccountKey(us.Email),
			}, true
		}
	}
	return usagequota.AgyIdentity{}, false
}

func parseAgyUserStatusJSON(payload []byte) (usagequota.AgyIdentity, bool) {
	us, ok := quota.ParseUserStatusJSON(payload)
	if !ok {
		return usagequota.AgyIdentity{}, false
	}
	return usagequota.AgyIdentity{
		Name: us.Name, Plan: us.Plan, AccountKey: usagequota.AgyAccountKey(us.Email),
	}, true
}
