package node

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/modelhttp/sourceproxy"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy"
	"github.com/nwverse/persona/server/internal/node/agentexec/agy/agygeminidir"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelswitch"
	"github.com/nwverse/persona/server/internal/node/agentexec/usagequota"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
	"github.com/nwverse/persona/server/internal/textfmt"
)

// On-demand warm `agy acp` process reuse for model.run (Antigravity).
//
// Each Node keeps a small pool of warm `agy acp` workers, one per process key (modelpool.ProcKey: the launcher and the
// channel connection it was started for), with five strict zero-side-effect guardrails:
//  1. Fail-closed capability probe: `initialize` must advertise
//     `agentCapabilities._meta.antigravity.systemPrompt.append == true`; per-request system prompts travel
//     exclusively in `session/new._meta.antigravity.systemPrompt.append` (never AGENTS.md or agent.md body).
//  2. Two-stage slash-command fallback: static built-in commands (`plan`, `grill-me`, `learn`) unioned with
//     `available_commands_update` are matched with path-safe boundaries both before acquiring the worker and
//     after `session/new` (before `session/prompt`); matches close/clean the empty session and fall back to
//     `modelRunAgyCold` (`--disable-slash-commands`).
//  3. Isolated HOME, per-session disk cleanup, and ordered teardown: workerDir (`persona-check-*`) holds an
//     empty-body zero-tool agent.md, isolated HOME with 0600 strict settings.json, immediate deletion of
//     brain/<sid>, conversations/<sid>.db*, and annotations/<sid>.pbtxt after every `session/close`, and
//     strict teardown ordering (close stdin -> SIGTERM grace -> SIGKILL -> Wait + SweepGroup -> RemoveAll).
//  4. Zero-tool enforcement and security fail-closed: `mcpServers: []`; any `session/request_permission`,
//     `elicitation/create`, unexpected server request, or non-`manage_task` `tool_call` is refused and
//     immediately destroys the worker.
//  5. Per-process isolation, caps, destroy-on-anomaly, and rotation: a request whose process key's worker is busy
//     falls back immediately to `modelRunAgyCold` without blocking; workers of different process keys coexist (at
//     most modelpool.DefaultMaxWorkers; a new key evicts the least recently used idle worker, and goes cold when
//     every worker is busy); a change of the sign-in, settings, or data root behind a key, any error, timeout,
//     cancellation, or crash destroys that key's worker; idle workers auto-evict after the pool TTL and rotate
//     after the request cap; Node.Serve closes the pool on exit.
//
// The scheduling state machine and the worker process/turn engine live in
// server/internal/node/agentexec/modelpool; this file owns only the Node-coupled key construction, launcher/channel
// resolution, isolated-directory preparation and command building, and supplies node text redaction through a
// narrow Port.
//
// The model and effort are not part of the process key: each request sets them on its own session
// (`session/set_model`, `session/set_config_option`), so one worker serves every model of its channel. A managed
// launcher's channel (base URL, key, proxy, environment, and the provider they imply) reaches its worker only
// through that process's environment and its own isolated settings.json; the machine's agy settings.json never names it.

// The process/warm/start key value types and their string forms live in modelpool (ProcKey, WarmKey, Launch); this file
// only builds them from the Node's launcher/channel resolution.

// agyOutputSanitizer adapts node's checkOutput/redactCheck/clipText policy to the modelpool OutputSanitizer Port.
type agyOutputSanitizer struct{}

func (agyOutputSanitizer) SummarizeOutput(s string) string { return checkOutput(s) }

func (agyOutputSanitizer) RedactAndClip(s string, n int) string {
	return textfmt.ClipText(redactCheck(s), n)
}

// agyModelRuns answers this node's Antigravity requests (agentexec.ModelInvoker) and is the only owner of its warm
// workers.
type agyModelRuns struct {
	n *Node
	// keychain reads the confirmed sign-in of the macOS keychain.
	keychain func(context.Context) string

	mu   sync.Mutex
	warm *agyModelRunPool
}

func newAgyModelRuns(n *Node) *agyModelRuns {
	return &agyModelRuns{n: n, keychain: agy.ConfirmedKeychainStamp}
}

func (n *Node) agyRuns() *agyModelRuns {
	n.modelAdapterTable()
	return n.adapters.agy
}

// Invoke reuses the on-demand warm `agy acp` worker when all zero-side-effect guardrails hold and transparently falls
// back to modelRunAgyCold otherwise.
func (r *agyModelRuns) Invoke(ctx context.Context, req agentexec.ModelInvokeRequest) (proto.ModelRunAnswer, error) {
	n, p := r.n, req.Params
	if id, profile := strings.CutPrefix(p.Launcher, agyProfilePrefix); profile {
		var done func()
		ctx, done = n.trackAgyProfileCall(ctx, id)
		defer done()
		defer n.noteAgyProfileUse(p.Launcher) // its quota is read again shortly (usagewindows_agy_afteruse.go)
	} else if n.launcherRemoteAgent(p.Launcher) {
		// Its agy runs on remote agents, in a terminal pane only; a one-shot request has no pane, and `agy -p` and
		// `agy acp` refuse --remote-agent (proto.Launcher.RemoteAgent).
		return proto.ModelRunAnswer{}, refusal("agy_remote_agent_pane_only",
			fmt.Sprintf("launcher %s runs Antigravity on remote agents in a terminal pane only; pick another launcher for model requests", p.Launcher), nil)
	}
	if ans, handled, err := r.modelRunAgyWarm(ctx, p, req.VerifiedRuntime, req.Timeout); handled {
		return ans, err
	}
	return r.modelRunAgyCold(ctx, p, req.VerifiedRuntime, req.Timeout)
}

// CheckOrchestrator: the roles belong to an Orchestrator model.
func (r *agyModelRuns) CheckOrchestrator(p proto.ModelRunParams) error {
	if p.Model != "" && !proto.IsOrchestratorModelID(p.Model) {
		return fmt.Errorf("model.run: orchestrator settings require an Orchestrator model")
	}
	return nil
}

func (r *agyModelRuns) agyPool() *agyModelRunPool {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.warm == nil {
		r.warm = newAgyModelRunPool()
	}
	return r.warm
}

func (r *agyModelRuns) close() {
	r.mu.Lock()
	p := r.warm
	r.warm = nil
	r.mu.Unlock()
	if p != nil {
		p.Close()
	}
}

// stopProfile ends the warm worker of an account that is being drained.
func (r *agyModelRuns) stopProfile(id string) {
	r.mu.Lock()
	p := r.warm
	r.mu.Unlock()
	if p != nil {
		p.StopProfile(agyProfileScope(id))
	}
}

// agyWarmKeyFor is the key a request's worker has and how to start one, and the request with a managed launcher's
// default model filled in. ok is false for a request that must run cold.
func (r *agyModelRuns) agyWarmKeyFor(ctx context.Context, p proto.ModelRunParams, builtinAgyBacked bool) (key modelpool.WarmKey, launch modelpool.Launch, req proto.ModelRunParams, ok bool, err error) {
	n := r.n
	req = p
	if err := ctx.Err(); err != nil {
		return key, launch, req, false, err
	}
	var proc modelpool.ProcKey
	provider := ""
	realDataRoot, sourceHome := n.agyDataRoot(), n.home
	profileStamp := ""
	var profileID, profileBin string
	var managedEnv []string
	if id, profile := strings.CutPrefix(p.Launcher, agyProfilePrefix); profile {
		env, err := enabledAgyProfileEnv(n.home, id)
		if err != nil {
			return modelpool.WarmKey{}, modelpool.Launch{}, p, false, err
		}
		bin := n.builtinAgyExecutable()
		if bin == "" {
			return modelpool.WarmKey{}, modelpool.Launch{}, p, false, nil
		}
		profileStamp, _, err = readAgyProfileSignIn(n.home, id)
		if err != nil {
			return modelpool.WarmKey{}, modelpool.Launch{}, p, false, err
		}
		proc = modelpool.NewProcKey(agyProfileScope(id), sha256.Sum256([]byte(bin)))
		profileID, profileBin = id, bin
		realDataRoot, sourceHome = env["ANTIGRAVITY_CLI_CONFIG_DIR"], ""
	} else if l, env, prov, managed := n.agyManagedChannel(ctx, p.Launcher); managed {
		// A launcher's extra arguments go before agy's subcommand in `personad launch`; with them its process is not
		// the plain `agy acp` a worker runs, so it stays cold.
		if len(l.Args) > 0 {
			return modelpool.WarmKey{}, modelpool.Launch{}, p, false, nil
		}
		provider = prov
		env, _ = sourceproxy.ApplyLazyEnv(n.sourceProxyLazy(), env, modelRunSource(p.Purpose))
		proc = modelpool.NewProcKey("managed:"+l.Name, modelpool.ChannelFingerprint(provider, env, l.Headers))
		managedEnv = slices.Clone(env)
		if managedEnv == nil {
			managedEnv = []string{}
		}
		// The launcher's model is its default, as `personad launch` gives it when the request names none; the model is
		// set per session, never part of the process.
		if req.Model == "" {
			req.Model = l.Model
		}
	} else if _, isManaged := n.managedLauncher(p.Launcher); isManaged {
		return modelpool.WarmKey{}, modelpool.Launch{}, p, false, nil
	} else if builtinAgyBacked {
		bin := n.builtinAgyExecutable()
		if bin == "" {
			return modelpool.WarmKey{}, modelpool.Launch{}, p, false, nil
		}
		proc = modelpool.NewProcKey("builtin:"+bin, [32]byte{})
	} else {
		proc = modelpool.NewProcKey("shell:"+n.launcherForScript(p.Launcher), [32]byte{})
	}

	if managedEnv != nil {
		realDataRoot, sourceHome = n.agyDataRootForEnv(managedEnv)
	}
	settingsJSON, err := modelpool.AgyModelRunSettingsFrom(realDataRoot, provider, nil, nil)
	if err != nil {
		return modelpool.WarmKey{}, modelpool.Launch{}, p, false, err
	}
	launch = modelpool.NewLaunch(settingsJSON, managedEnv, sourceHome, profileID, profileBin)
	signInStamp := profileStamp
	if profileID == "" && provider == "" {
		// agy's own sign-in: another account replaces the worker; agy's hourly refresh of the same account's token or
		// moving the same account between token file and keychain does not (#20670).
		confirmed := true
		signInStamp = agy.EffectiveSignInStampWith(filepath.Join(realDataRoot, agy.LegacyTokenFile), managedEnv, agyRuntimeGOOS, func() string {
			stamp := r.keychain(ctx)
			confirmed = stamp != "" || agyRuntimeGOOS != "darwin"
			return stamp
		})
		if !confirmed || ctx.Err() != nil {
			return key, launch, req, false, ctx.Err()
		}
	}
	key = modelpool.NewWarmKey(proc, provider, sha256.Sum256(settingsJSON), signInStamp, realDataRoot)
	return key, launch, req, true, nil
}

// modelRunAgyWarm attempts to answer an Antigravity model.run request via the warm `agy acp` worker of its process
// key. handled == false means the caller should transparently fall back to modelRunAgyCold.
func (r *agyModelRuns) modelRunAgyWarm(ctx context.Context, p proto.ModelRunParams, builtinAgyBacked bool, timedOut error) (ans proto.ModelRunAnswer, handled bool, err error) {
	if !p.Orchestrator.Empty() {
		return proto.ModelRunAnswer{}, false, nil
	}
	key, launch, p, ok, keyErr := r.agyWarmKeyFor(ctx, p, builtinAgyBacked)
	if keyErr != nil {
		return proto.ModelRunAnswer{}, true, keyErr
	}
	if !ok {
		return proto.ModelRunAnswer{}, false, nil
	}
	// Guardrail ④ parity: when both Model and Effort are given and conflict (e.g. `gemini-4-hydrogen-low` + `medium`),
	// fall back to cold CLI so conflict errors match `--model ... conflicts with --effort=...` identically.
	// Best-effort optional effort (e.g. DisableThinking / "off" -> "low") yields to the model's built-in suffix instead.
	if p.Model != "" && p.Effort != "" {
		if me := agyModelEffort(p.Model); me != "" && !strings.EqualFold(me, p.Effort) {
			if p.EffortOptional {
				p.Effort = ""
			} else {
				return proto.ModelRunAnswer{}, false, nil
			}
		}
	}

	pool := r.agyPool()
	launcherKey := key.Proc().LauncherKey()
	binary := sync.OnceValue(func() [32]byte {
		target, err := r.agyWarmTarget(p, builtinAgyBacked, launch)
		if err != nil {
			return [32]byte{}
		}
		path := target.Bin()
		if path == "" {
			probeCtx, cancel := agygeminidir.ProbeContext(ctx)
			defer cancel()
			path, _ = shellAgentPath(probeCtx, p.Launcher)
		}
		return modelpool.AgyBinaryFingerprint(path)
	})
	if pool.StillUnsupported(launcherKey, binary) {
		return proto.ModelRunAnswer{}, false, nil
	}
	worker, toDestroy, acquireGen, acquired := pool.acquire(key, p.Prompt)
	if !acquired {
		return proto.ModelRunAnswer{}, false, nil
	}
	if toDestroy != nil {
		toDestroy.Destroy()
	}

	keepWorker := false
	countRequest := false
	defer func() {
		pool.Pool.Release(key.Proc(), acquireGen, worker, keepWorker, countRequest)
	}()

	if worker == nil {
		generation := binary()
		var startOutcome agyWarmStartOutcome
		worker, startOutcome, err = r.startAgyWarmWorker(ctx, p, builtinAgyBacked, key, launch, pool.Grace())
		switch startOutcome {
		case agyWarmStartOK:
			if !pool.Pool.SetActive(key.Proc(), acquireGen, worker) {
				// Pool closed or profile drained concurrently during startup.
				return proto.ModelRunAnswer{}, false, nil
			}
		case agyWarmStartUnsupported:
			pool.MarkUnsupported(launcherKey, generation)
			return proto.ModelRunAnswer{}, false, nil
		case agyWarmStartFallbackNoCache:
			return proto.ModelRunAnswer{}, false, nil
		case agyWarmStartTimeout:
			return proto.ModelRunAnswer{}, true, timedOut
		case agyWarmStartError:
			return proto.ModelRunAnswer{}, true, err
		}
	} else if !pool.Pool.SetActive(key.Proc(), acquireGen, worker) {
		return proto.ModelRunAnswer{}, false, nil
	}

	ans, fallback, keep, counted, turnErr := worker.RunTurn(ctx, p, timedOut, func(cmds []string) {
		pool.RecordCommands(key.Proc().LauncherKey(), cmds)
	})
	keepWorker = keep
	countRequest = counted
	if fallback {
		return proto.ModelRunAnswer{}, false, nil
	}
	return ans, true, turnErr
}

type agyWarmStartOutcome int

const (
	agyWarmStartOK agyWarmStartOutcome = iota
	agyWarmStartUnsupported
	agyWarmStartFallbackNoCache
	agyWarmStartTimeout
	agyWarmStartError
)

func (r *agyModelRuns) startAgyWarmWorker(
	ctx context.Context,
	p proto.ModelRunParams,
	builtinAgyBacked bool,
	key modelpool.WarmKey,
	launch modelpool.Launch,
	stopGrace time.Duration,
) (*modelpool.AgyWorker, agyWarmStartOutcome, error) {
	workerDir, err := modelpool.NewRunDir()
	if err != nil {
		return nil, agyWarmStartError, err
	}
	cleanupDir := true
	defer func() {
		if cleanupDir {
			_ = os.RemoveAll(workerDir)
		}
	}()

	wsDir := filepath.Join(workerDir, "ws")
	agentDir := filepath.Join(wsDir, ".agents", "agents", modelpool.AgyModelRunAgentName)
	if err := os.MkdirAll(agentDir, 0o700); err != nil {
		return nil, agyWarmStartError, err
	}
	if _, err := writeTempFile(agentDir, "agent.md", modelpool.AgyWarmAgentMarkdown()); err != nil {
		return nil, agyWarmStartError, err
	}

	target, err := r.agyWarmTarget(p, builtinAgyBacked, launch)
	if err != nil {
		return nil, agyWarmStartFallbackNoCache, nil
	}
	iso, err := agygeminidir.Prepare(workerDir, key.RealDataRoot(), launch.SourceHome(), agy.SignInFiles, agygeminidir.Takes(ctx, target, runAgyGeminiDirProbe))
	if err != nil {
		return nil, agyWarmStartError, err
	}
	isoData := iso.DataDir()
	// `agy acp` ignores the top-level --settings, so the worker's settings live in its own data directory.
	if err := os.WriteFile(filepath.Join(isoData, "settings.json"), launch.SettingsJSON(), 0o600); err != nil {
		return nil, agyWarmStartError, err
	}

	cmd, err := r.buildAgyWarmCmd(p, builtinAgyBacked, launch, wsDir, iso)
	if err != nil {
		return nil, agyWarmStartFallbackNoCache, nil
	}

	w := modelpool.NewAgyWorker(key,
		modelpool.WithAgyDirs(workerDir, wsDir, iso.Home(), isoData),
		modelpool.WithAgyStopGrace(stopGrace),
		modelpool.WithAgyOutputSanitizer(agyOutputSanitizer{}),
	)
	if err := w.Start(cmd); err != nil {
		return nil, agyWarmStartFallbackNoCache, nil
	}
	cleanupDir = false

	initRaw, initRPCErr, initErr := w.Call(ctx, "initialize", map[string]any{
		"protocolVersion":    1,
		"clientCapabilities": map[string]any{},
		"clientInfo":         map[string]any{"name": "persona", "version": "model-run"},
	}, w.StartupAuthCh())
	if initErr != nil || initRPCErr != nil {
		authHit := w.SawStartupAuth()
		w.Destroy()
		stderr := w.StderrText()
		if authHit || modelpool.AgyAuthError(initRPCErr.Code(), initRPCErr.Message(), initRPCErr.Data()) || modelpool.IsAgyLoggedOut(stderr) {
			return nil, agyWarmStartFallbackNoCache, nil
		}
		if modelpool.AgyTimeout(ctx, initErr) {
			return nil, agyWarmStartTimeout, nil
		}
		if iso.ByFlag() && agygeminidir.Refused(stderr) {
			// An agy older than the cached probe answer: ask it again; this request runs cold.
			agygeminidir.Forget(target)
			return nil, agyWarmStartFallbackNoCache, nil
		}
		if modelpool.AgyPermanentUnsupported(initRPCErr.Code(), initRPCErr.Message(), stderr) {
			return nil, agyWarmStartUnsupported, nil
		}
		if w.ISOHome() != "" && (initRPCErr == nil || initRPCErr.Code() == modelpool.RPCCodeStdoutClosed) && modelpool.IsAgyBinaryNotFound(w.WaitError(), stderr, w.ISOHome()) {
			return nil, agyWarmStartError, agyIsolatedHomeNotFoundError(p.Launcher, w.WaitError(), stderr)
		}
		// Transient I/O, crash, or non-capability RPC failures fall back without permanently disabling warm reuse.
		return nil, agyWarmStartFallbackNoCache, nil
	}

	// Guardrail ①: strictly verify native per-session systemPrompt.append capability.
	appendCapable, authMethodIDs, err := modelpool.ParseWarmInitialize(initRaw)
	if err != nil || !appendCapable {
		w.Destroy()
		return nil, agyWarmStartUnsupported, nil
	}
	w.MarkInitialized()

	// Guardrail ③: authenticate with gemini-api-key when the launcher's channel is the Gemini provider and initialize
	// offers it; agy reads the key from this process's environment.
	if w.Key().Provider() == agyGeminiProvider && slices.Contains(authMethodIDs, "gemini-api-key") {
		_, authRPCErr, authErr := w.Call(ctx, "authenticate", map[string]any{"methodId": "gemini-api-key"}, nil)
		if authErr != nil {
			w.Destroy()
			if modelpool.AgyTimeout(ctx, authErr) {
				return nil, agyWarmStartTimeout, nil
			}
			return nil, agyWarmStartError, errors.New("model.run: " + checkOutput(cmp.Or(w.StderrText(), authErr.Error())))
		}
		if authRPCErr != nil {
			w.Destroy()
			if modelpool.AgyAuthError(authRPCErr.Code(), authRPCErr.Message(), authRPCErr.Data()) {
				return nil, agyWarmStartError, &rpc.Error{Code: proto.CodeModelRunLoggedOut, Message: "model.run: " + p.Launcher + " is not logged in here"}
			}
			return nil, agyWarmStartError, errors.New("model.run: " + checkOutput(authRPCErr.Error()))
		}
	}

	return w, agyWarmStartOK, nil
}

// agyWarmTarget is the agy buildAgyWarmCmd starts, for the folder-flag probe.
func (r *agyModelRuns) agyWarmTarget(p proto.ModelRunParams, builtinAgyBacked bool, launch modelpool.Launch) (agygeminidir.Target, error) {
	n := r.n
	switch {
	case launch.ProfileID() != "":
		return agygeminidir.Binary(launch.ProfileBin()), nil
	case launch.ManagedEnv() != nil:
		bin, err := agentExecutable(agyAgent)
		return agygeminidir.Binary(bin), err
	case builtinAgyBacked:
		if bin := n.builtinAgyExecutable(); bin != "" {
			return agygeminidir.Binary(bin), nil
		}
		return agygeminidir.Target{}, fmt.Errorf("model.run: %s CLI executable not found", p.Launcher)
	}
	return agygeminidir.Shell(n.launcherForScript(p.Launcher)), nil
}

func (r *agyModelRuns) buildAgyWarmCmd(p proto.ModelRunParams, builtinAgyBacked bool, launch modelpool.Launch, wsDir string, iso agygeminidir.Isolation) (*exec.Cmd, error) {
	n := r.n
	acpArgs := append(append([]string{"acp"}, iso.ACPArgs()...),
		"--agent", modelpool.AgyModelRunAgentName,
		"--include-default-customizations=false",
		"--disable-telemetry",
	)
	if launch.ProfileID() != "" {
		cmd := exec.Command(launch.ProfileBin(), acpArgs...)
		cmd.Dir = wsDir
		cmd.Env = agyProfileIsolatedEnv(cmd.Environ(), iso, launch.ProfileID())
		return cmd, nil
	}
	if launch.ManagedEnv() != nil {
		// A managed launcher: the agy `personad launch` would exec, with the launcher's channel environment in this
		// process only (what the launcher sets replaces the node's, as `personad launch` does). Its provider is in the
		// worker's own settings.json.
		bin, err := agentExecutable(agyAgent)
		if err != nil {
			return nil, err
		}
		cmd := exec.Command(bin, acpArgs...)
		cmd.Dir = wsDir
		managedEnv := launch.ManagedEnv()
		base := append(withoutEnv(os.Environ(), envNames(managedEnv)), managedEnv...)
		cmd.Env = agyWarmProcessEnv(base, iso)
		return cmd, nil
	}
	if builtinAgyBacked {
		bin := n.builtinAgyExecutable()
		if bin == "" {
			return nil, fmt.Errorf("model.run: %s CLI executable not found", p.Launcher)
		}
		cmd := exec.Command(bin, acpArgs...)
		cmd.Dir = wsDir
		cmd.Env = agyWarmProcessEnv(os.Environ(), iso)
		return cmd, nil
	}

	// Shell/PATH launcher: start via loginShell so ~/.zshrc / ~/.bashrc PATH, aliases, and functions resolve under
	// the user's real HOME, then unset ANTIGRAVITY_CLI_CONFIG_DIR and hand `agy acp` its folder: by flag on its
	// command line (a wrapper passes it on with the rest), or, for an agy without the flag, by switching HOME (and
	// USERPROFILE on Windows) right before invoking it.
	launcher := n.launcherForScript(p.Launcher)
	if runtime.GOOS == "windows" {
		script := launcher + localShellArgs(acpArgs)
		if !iso.ByFlag() {
			script = localEnvironment("HOME", iso.Home(), localEnvironment("USERPROFILE", iso.Home(), script))
		}
		script = localEnvironment("AGY_CLI_DISABLE_AUTO_UPDATE", "true", localUnset("ANTIGRAVITY_CLI_CONFIG_DIR", script))
		script = agy.PowerShellFileSignIn(iso.DataDir(), script)
		return loginShell(context.Background(), localDirectoryCommand(wsDir, script)), nil
	}
	var envExports strings.Builder
	envExports.WriteString("export AGY_CLI_DISABLE_AUTO_UPDATE=true")
	if !iso.ByFlag() {
		envExports.WriteString(" HOME=" + scriptPath(iso.Home()))
	}
	if a := agy.FileSignInAssignment(iso.DataDir()); a != "" {
		envExports.WriteString(" " + a)
	}
	script := "cd " + scriptPath(wsDir) +
		" && unset ANTIGRAVITY_CLI_CONFIG_DIR && " +
		envExports.String() + " && " +
		launcher + localShellArgs(acpArgs)
	return loginShell(context.Background(), script), nil
}

// agyWarmProcessEnv is a warm worker's environment. The filtering/HOME core lives
// in modelpool; node adds the file sign-in assignment from the isolation data dir.
func agyWarmProcessEnv(base []string, iso agygeminidir.Isolation) []string {
	return agy.WithFileSignIn(modelpool.WarmProcessEnv(base, !iso.ByFlag(), iso.Home()), iso.DataDir())
}

// agyDataRootForEnv resolves the effective Antigravity data directory and home directory for a managed launcher's
// environment overrides; the precedence core lives in modelpool. The Node supplies its home and data-root fallback.
func (n *Node) agyDataRootForEnv(env []string) (dataRoot, sourceHome string) {
	return modelpool.AgyDataRootForEnv(env, n.home, n.agyDataRoot())
}

// modelRunAgyCold executes a single isolated turn via `agy --input-format stream-json --output-format stream-json`.
func (r *agyModelRuns) modelRunAgyCold(ctx context.Context, p proto.ModelRunParams, builtinAgyBacked bool, timedOut error) (proto.ModelRunAnswer, error) {
	n := r.n
	dir, err := modelpool.NewRunDir()
	if err != nil {
		return proto.ModelRunAnswer{}, err
	}
	defer os.RemoveAll(dir)

	realDataRoot, sourceHome := n.agyDataRoot(), n.home
	provider := ""
	profileID, profile := strings.CutPrefix(p.Launcher, agyProfilePrefix)
	if profile {
		env, err := enabledAgyProfileEnv(n.home, profileID)
		if err != nil {
			return proto.ModelRunAnswer{}, err
		}
		realDataRoot, sourceHome = env["ANTIGRAVITY_CLI_CONFIG_DIR"], ""
	} else if _, managedEnv, selected, managed := n.agyManagedChannel(ctx, p.Launcher); managed {
		provider = selected
		realDataRoot, sourceHome = n.agyDataRootForEnv(managedEnv)
	}
	var agyCatalog []proto.AgentModel
	if !p.Orchestrator.Empty() {
		if c, err := n.launcherModels(ctx, p.Launcher, agyAgent, false); err == nil {
			agyCatalog = c.Models
		} else if c, ok := n.agyRuntimeModels(); ok {
			agyCatalog = c.Models
		}
	}
	settingsPath, err := modelpool.WriteAgyModelRunFiles(dir, realDataRoot, p.System, provider, p.Orchestrator, agyCatalog)
	if err != nil {
		return proto.ModelRunAnswer{}, err
	}
	// Pass the user prompt via NDJSON on stdin (`--input-format stream-json`) so prompt text never appears on argv or
	// in process listings (`ps`), avoids ARG_MAX limits on large payloads, and guarantees a single turn (1 line + EOF).
	if profile {
		return r.modelRunAgyProfileCold(ctx, p, profileID, dir, realDataRoot, settingsPath, timedOut)
	}
	inPath, err := writeTempFile(dir, "input.ndjson", string(agentexec.AgyModelRunInput(p.Prompt)))
	if err != nil {
		return proto.ModelRunAnswer{}, err
	}

	launcherCmd := n.launcherForScript(p.Launcher)
	target := agygeminidir.Shell(launcherCmd)
	if builtinAgyBacked {
		bin := n.builtinAgyExecutable()
		if bin == "" {
			return proto.ModelRunAnswer{}, fmt.Errorf("model.run: %s CLI executable not found", p.Launcher)
		}
		target = agygeminidir.Binary(bin)
		launcherCmd = scriptPath(bin)
		if runtime.GOOS == "windows" {
			launcherCmd = "& " + launcherCmd
		}
	}

	runCold := func(iso agygeminidir.Isolation, includeEffort bool) (proto.ModelRunAnswer, bool, error) {
		params := p
		if !includeEffort {
			params.Effort = ""
		}
		args := append(iso.TopArgs(), agentexec.AgyModelRunArgs(params, settingsPath, modelpool.AgyModelRunAgentName)...)
		for i, arg := range args {
			if arg == settingsPath || arg == iso.GeminiDir() {
				args[i] = scriptPath(arg)
			} else {
				args[i] = localShellQuote(arg)
			}
		}
		// The login shell sources ~/.zshrc with the user's HOME; agy gets its own folder by flag (or a replaced HOME on
		// its invocation only), so it reads no global hooks/MCP/skills from ~/.gemini/config and persists nothing into
		// the real ~/.gemini/antigravity-cli. The updater stays off (matching modelRunAgyWarm), so cold runs never spawn
		// `agy --bg-updater` and `agy --version` child processes.
		script := "cd " + scriptPath(dir) + " && export AGY_CLI_DISABLE_AUTO_UPDATE=true"
		if a := agy.FileSignInAssignment(iso.DataDir()); a != "" {
			script += " " + a
		}
		script += " && "
		if !iso.ByFlag() {
			script += "HOME=" + scriptPath(iso.Home()) + " "
		}
		script += launcherCmd + " " + strings.Join(args, " ") + " < " + scriptPath(inPath)
		runCtx, cancelRun := context.WithCancelCause(ctx)
		defer cancelRun(nil)

		cmd := loginShell(runCtx, script)
		src := modelRunSource(p.Purpose)
		if runtime.GOOS == "windows" {
			input, openErr := os.Open(inPath)
			if openErr != nil {
				return proto.ModelRunAnswer{}, false, openErr
			}
			defer input.Close()
			cmd = loginShell(runCtx, agy.PowerShellFileSignIn(iso.DataDir(), localEnvironment("AGY_CLI_DISABLE_AUTO_UPDATE", "true", launcherCmd+" "+strings.Join(args, " "))))
			cmd.Dir, cmd.Stdin = dir, input
			env := append(withoutEnv(cmd.Environ(), []string{"AGY_CLI_DISABLE_AUTO_UPDATE"}), "AGY_CLI_DISABLE_AUTO_UPDATE=true")
			if !iso.ByFlag() {
				env = append(withoutEnv(env, []string{"HOME", "USERPROFILE"}), "HOME="+iso.Home(), "USERPROFILE="+iso.Home())
			}
			cmd.Env = agy.WithFileSignIn(env, iso.DataDir())
		}
		if srcEnv := modelswitch.ModelSourceEnvironment(src, n.bin); len(srcEnv) > 0 {
			cmd.Env = append(cmd.Environ(), srcEnv...)
		}
		if env, ok := sourceproxy.ApplyLazyEnv(n.sourceProxyLazy(), cmd.Environ(), src); ok {
			cmd.Env = env
		}
		killGroupOnCancel(cmd)
		return runAgyModelCommandInDetailed(runCtx, cancelRun, cmd, p, iso.Home(), timedOut)
	}

	return runAgyColdIsolated(ctx, p, dir, realDataRoot, sourceHome, target, runCold)
}

// runAgyColdIsolated prepares the run's agy folder (by flag when the agy takes it), runs, repeats once without the
// optional effort agy refused, and once under a replaced HOME when the agy refused the folder flag.
func runAgyColdIsolated(ctx context.Context, p proto.ModelRunParams, dir, realDataRoot, sourceHome string, target agygeminidir.Target,
	run func(iso agygeminidir.Isolation, includeEffort bool) (proto.ModelRunAnswer, bool, error)) (proto.ModelRunAnswer, error) {
	byFlag := agygeminidir.Takes(ctx, target, runAgyGeminiDirProbe)
	return modelpool.RunAgyColdIsolated(ctx, p, byFlag, agygeminidir.ErrRefused,
		func(byFlag bool) (agygeminidir.Isolation, error) {
			return agygeminidir.Prepare(dir, realDataRoot, sourceHome, agy.SignInFiles, byFlag)
		},
		func() { agygeminidir.Forget(target) },
		run,
	)
}

// runAgyGeminiDirProbe asks the target's agy for its `acp --help` (agygeminidir.Takes), a shell launcher through the
// login shell as a run starts it.
func runAgyGeminiDirProbe(ctx context.Context, t agygeminidir.Target) (string, bool) {
	pctx, cancel := agygeminidir.ProbeContext(ctx)
	defer cancel()
	cmd := loginShell(pctx, "export AGY_CLI_DISABLE_AUTO_UPDATE=true && "+t.Command()+" acp --help </dev/null")
	if t.Bin() != "" {
		cmd = exec.CommandContext(pctx, t.Bin(), "acp", "--help")
		cmd.Env, cmd.Dir = append(withoutEnv(os.Environ(), []string{"AGY_CLI_DISABLE_AUTO_UPDATE"}), "AGY_CLI_DISABLE_AUTO_UPDATE=true"), os.TempDir()
	} else if runtime.GOOS == "windows" {
		cmd = loginShell(pctx, localEnvironment("AGY_CLI_DISABLE_AUTO_UPDATE", "true", t.Command()+" acp --help"))
	}
	killGroupOnCancel(cmd)
	return agygeminidir.Run(pctx, cmd)
}

func (r *agyModelRuns) modelRunAgyProfileCold(ctx context.Context, p proto.ModelRunParams, id, dir, realDataRoot, settingsPath string, timedOut error) (proto.ModelRunAnswer, error) {
	n := r.n
	bin := n.builtinAgyExecutable()
	if bin == "" {
		return proto.ModelRunAnswer{}, errors.New("model.run: Antigravity CLI executable not found")
	}
	run := func(iso agygeminidir.Isolation, includeEffort bool) (proto.ModelRunAnswer, bool, error) {
		params := p
		if !includeEffort {
			params.Effort = ""
		}
		runCtx, cancel := context.WithCancelCause(ctx)
		defer cancel(nil)
		cmd := exec.CommandContext(runCtx, bin, append(iso.TopArgs(), agentexec.AgyModelRunArgs(params, settingsPath, modelpool.AgyModelRunAgentName)...)...)
		cmd.Dir = dir
		cmd.Stdin = bytes.NewReader(agentexec.AgyModelRunInput(p.Prompt))
		cmd.Env = agyProfileIsolatedEnv(cmd.Environ(), iso, id)
		killGroupOnCancel(cmd)
		return runAgyModelCommandInDetailed(runCtx, cancel, cmd, p, iso.Home(), timedOut)
	}
	return runAgyColdIsolated(ctx, p, dir, realDataRoot, "", agygeminidir.Binary(bin), run)
}

func runAgyModelCommandInDetailed(ctx context.Context, cancel context.CancelCauseFunc, cmd *exec.Cmd, p proto.ModelRunParams, isoHome string, timedOut error) (proto.ModelRunAnswer, bool, error) {
	deps := modelpool.NewAgyRunDeps(
		checkOutput,
		func(s string) string { return textfmt.ClipText(redactCheck(s), 400) },
		agygeminidir.Refused,
		agygeminidir.ErrRefused,
		agyIsolatedHomeNotFoundError,
	)
	return modelpool.RunAgyModelCommandInDetailed(ctx, cancel, cmd, p, isoHome, timedOut, deps)
}

func agyIsolatedHomeNotFoundError(launcher string, runErr error, output string) error {
	detail := checkOutput(output)
	if detail == "" && runErr != nil {
		detail = textfmt.ClipText(redactCheck(runErr.Error()), 140)
	} else if detail != "" {
		detail = textfmt.ClipText(detail, 140)
	}
	return modelpool.AgyIsolatedHomeNotFoundError(launcher, detail)
}

// CheckRun probes an Antigravity launcher through the isolated model.run path (HOME=isoHome, strict zero-tool
// settings) so background model_config.* tests expose wrapper or isolation failures instead of returning a false
// positive from an unisolated interactive probe.
func (r *agyModelRuns) CheckRun(ctx context.Context, name, model, prompt string) proto.LauncherCheck {
	n := r.n
	_, managed := n.managedLauncher(name)
	rt := n.runtimeOf(name)
	builtinAgyBacked := false
	quotaScope := ""
	if id, profile := strings.CutPrefix(name, agyProfilePrefix); profile {
		quotaScope = agyProfileScope(id)
	} else if rt != nil && !managed {
		if !n.isBuiltinAgyRuntime(rt) {
			return proto.LauncherCheck{
				Agent: agyAgent,
				Error: fmt.Sprintf("%s runs on runtime %s, which can't answer model.run requests", name, rt.label()),
			}
		}
		builtinAgyBacked = true
		rt.mu.Lock()
		runtimeName := rt.hello.Runtime
		rt.mu.Unlock()
		quotaScope = n.runtimeQuotaScope(runtimeName, name)
	} else if !managed {
		for _, l := range usagequota.LauncherQuotaScopes(n.cachedLaunchers(), realPath) {
			if l.Name == name {
				quotaScope = l.QuotaScope
				break
			}
		}
	}

	ctx, cancel := context.WithTimeout(ctx, launcherCheckDeadline(ctx))
	defer cancel()
	timedOut := &rpc.Error{
		Code:    proto.CodeModelRunTimeout,
		Message: fmt.Sprintf("no answer in %s", launcherCheckTimeout.Round(time.Second)),
	}
	start := time.Now()
	ans, err := r.Invoke(ctx, agentexec.ModelInvokeRequest{Params: proto.ModelRunParams{
		Launcher: name,
		Model:    model,
		Prompt:   prompt,
		Purpose:  "launcher.check",
	}, Timeout: timedOut, VerifiedRuntime: builtinAgyBacked})
	res := proto.LauncherCheck{
		Agent:      agyAgent,
		QuotaScope: quotaScope,
		Millis:     int(time.Since(start).Milliseconds()),
	}
	if err != nil {
		if errors.Is(err, timedOut) || ctx.Err() != nil {
			res.Error = timedOut.Message
			return res
		}
		msg := strings.TrimPrefix(err.Error(), "model.run: ")
		res.Error = checkOutput(msg)
		if res.Error == "" {
			res.Error = textfmt.ClipText(redactCheck(msg), 400)
		}
		return res
	}
	answer := textfmt.ClipText(textfmt.StripTerminalEscapes(ans.Text), 200)
	if answer == "" {
		res.Error = "empty answer"
		return res
	}
	res.OK = true
	res.Model = ans.Model
	res.Answer = answer
	return res
}

// ---- Node-side modelpool scheduling handle and key adapters (folded from modelrun_pool_shim.go, W9-B3b). ----

// agyModelRunPool is the node-side handle to the modelpool scheduling state machine. The pool core owns slot
// selection, LRU rotation, request-count cooldown and idle-generation eviction; its key types are the shared
// modelpool values.
type agyModelRunPool struct {
	*modelpool.Pool
}

func newAgyModelRunPool() *agyModelRunPool { return &agyModelRunPool{Pool: modelpool.NewPool()} }

func agyWarmWorkerFromMP(w modelpool.Worker) *modelpool.AgyWorker {
	if w == nil {
		return nil
	}
	return w.(*modelpool.AgyWorker)
}

func (p *agyModelRunPool) acquire(key modelpool.WarmKey, prompt string) (*modelpool.AgyWorker, *modelpool.AgyWorker, uint64, bool) {
	reused, victim, gen, acquired := p.Pool.Acquire(key, prompt)
	return agyWarmWorkerFromMP(reused), agyWarmWorkerFromMP(victim), gen, acquired
}
