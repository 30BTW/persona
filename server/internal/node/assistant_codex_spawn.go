package node

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync/atomic"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
)

// codexArgs are app-server's own flags: the persona MCP server (its session is the conversation's key until the
// thread exists) with a timeout long enough for ask_user, nothing else; sandbox and approvals go with each thread
// and turn.
func codexArgs(bin, key string, windows ...int) []string {
	return codexArgsForHome(bin, key, "", true, windows...)
}

func (n *Node) codexAssistantArgs(key, home, cwd string, windows ...int) ([]string, bool) {
	personaMCPOnly := n.hubSupportsPersonaContracts()
	args := codexArgsForHome(n.bin, key, home, !personaMCPOnly, windows...)
	return append(args, "-c", "features.mcp_tool_list_changed=true"), personaMCPOnly
}

// codexArgsForHome: windows[0] is a compact limit to pass (a managed launcher's declared one, #3066, capped for the
// main conversation, #7314); none or 0 passes none, and Codex compacts by its config or its model's default.
func codexArgsForHome(bin, key, home string, legacyMCP bool, windows ...int) []string {
	q := func(s string) string { b, _ := json.Marshal(s); return string(b) } // a JSON string is a TOML basic string
	mcpEnv := "{PERSONA_ASSISTANT=" + q("1") + ",PERSONA_SESSION_ID=" + q(key)
	if home != "" {
		mcpEnv += ",PERSONA_HOME=" + q(home)
	}
	mcpEnv += "}"
	args := []string{
		"-c", "mcp_servers.persona.command=" + q(bin),
		"-c", `mcp_servers.persona.args=["mcp"]`,
		"-c", "mcp_servers.persona.env=" + mcpEnv,
		"-c", fmt.Sprintf("mcp_servers.persona.tool_timeout_sec=%d", codexToolTimeout),
		"-c", "mcp_servers.persona.startup_timeout_sec=30",
		// Commands get the process's environment like Claude's Bash does: the default excludes (*KEY*, *TOKEN*…)
		// would strip the credentials of a gate that still puts them there (auth env, gateproxy.go), and its command
		// would fail.
		"-c", "shell_environment_policy.inherit=" + q("all"),
		"-c", "shell_environment_policy.ignore_default_excludes=true",
		// The assistant's memory is the one the app's "Memory" page shows, shared with Claude (codexMemoryPrompt); Codex's
		// own (~/.codex/memories) is one store for every Codex on the machine, so it stays off here.
		"-c", "features.memories=false",
	}
	if len(windows) > 0 && windows[0] > 0 {
		args = append(args, "-c", fmt.Sprintf("model_auto_compact_token_limit=%d", windows[0]))
	}
	if legacyMCP {
		return compat.CodexMCPAliases(args)
	}
	return args
}

// codexAppServerScript starts an unmanaged Codex for Assistant or model discovery.
// An absolute executable bypasses the shell function that forwards the subcommand and configuration.
func (n *Node) codexAppServerScript(name string) string {
	if argv, ok := n.codexArgv(name); ok && len(argv) == 1 && filepath.IsAbs(argv[0]) {
		return scriptPath(argv[0]) + ` app-server "$@"`
	}
	return codexShell(n.launcherForScript(name))
}

// codexShell runs the launcher with `codex` turned into `codex <its flags> app-server <ours>`: the launcher's
// function sets what it sets (env, -c model_provider, -m …) exactly as when it starts the TUI.
// Use alias-safe definitions and calls: zsh expands aliases while parsing the script.
func codexShell(launcher string) string { return codexShellWith(launcher, "app-server") }

// codexShellWith is codexShell for another subcommand of the launcher's codex (`debug models`,
// assistant_fallback_window.go).
func codexShellWith(launcher, sub string) string {
	if runtime.GOOS == "windows" {
		if sub != "" {
			return powerShellCodexPrelude + launcher + " " + sub
		}
		return powerShellCodexPrelude + launcher
	}
	return `__persona_args=("$@")
function __persona_codex {
  if [[ -n "${PERSONA_MODEL_SOURCE_BIN-}" && -n "${PERSONA_MODEL_SOURCE_HOSTS-}" ]]; then
    "${PERSONA_MODEL_SOURCE_BIN}" model-source codex "$@" ` + sub + ` "${__persona_args[@]}"
  else
    builtin command codex "$@" ` + sub + ` "${__persona_args[@]}"
  fi
}
if [[ -n "${ZSH_VERSION-}" ]] && (( $+functions[codex] )); then
  # Keep a user-defined codex() launcher intact while routing its final command through the app-server wrapper.
  # Copy it through the functions table: functions -c needs zsh 5.8, and a subscript never expands aliases.
  functions[__persona_user_codex]=$functions[codex]
  function codex { __persona_user_codex "$@"; }
else
  function codex { __persona_codex "$@"; }
fi
function command { if [[ "$1" == codex ]]; then shift; __persona_codex "$@"; else builtin command "$@"; fi; }
` + launcher
}

func (n *Node) spawnCodex(id, cwd, launcher string, resume, spare bool, options ...modelExecution) (*assistantProc, error) {
	return n.spawnCodexWithMode(id, cwd, launcher, resume, spare, "", options...)
}

// codexAssistantCommand is the command that runs the Codex assistant's app-server with launcher in shell.
func (n *Node) codexAssistantCommand(shell, launcher string, args []string) *exec.Cmd {
	env := identity.Environment(withoutEnv(os.Environ(), []string{categoriesEnv}), "PERSONA_ASSISTANT=1")
	if runtime.GOOS == "windows" {
		command := n.launcherForScript(launcher) + " app-server"
		if provider, ok := n.managedLauncher(launcher); ok && provider.AgentType() == "codex" {
			catalog, _ := n.codexCatalogFor(provider)
			managed := managedEnv(provider)
			prefix := launchArgv("codex", nil, provider.Args, launcherDefaultEffort(provider), provider.Model, managed, catalog)
			args = append(append(prefix[1:], args...), "app-server")
			env = identity.Environment(withoutEnv(env, envClearFor(provider)), managed...)
			command = "& 'codex'"
			env = append(env, powerShellManagedEnvironment(managed))
		}
		line := command + localShellArgs(args)
		if launcher == "codex" {
			line = powerShellCodexCommand(command, args)
		}
		if provider, ok := n.managedLauncher(launcher); ok && provider.AgentType() == "codex" {
			line = powerShellCodexCommand(command, args)
		}
		cmd := exec.Command(shell, "-NoLogo", "-NonInteractive", "-Command", powerShellProcessScript(line))
		cmd.Env = withOpGuardEnv(env, n.dir)
		return cmd
	}
	var script string
	if provider, ok := n.managedLauncher(launcher); ok && provider.AgentType() == "codex" {
		catalog, _ := n.codexCatalogFor(provider)
		managed := managedEnv(provider)
		prefix := launchArgv("codex", nil, provider.Args, launcherDefaultEffort(provider), provider.Model, managed, catalog)
		// Keep the assistant's MCP and provider flags before app-server. Running
		// personad launch here bypasses the shell's codex wrapper and starts a TUI.
		args = append(append(prefix[1:], args...), "app-server")
		script = `if [[ -n "${PERSONA_MODEL_SOURCE_BIN-}" && -n "${PERSONA_MODEL_SOURCE_HOSTS-}" ]]; then "${PERSONA_MODEL_SOURCE_BIN}" model-source codex "$@"; else builtin command codex "$@"; fi`
		env = identity.Environment(withoutEnv(env, envClearFor(provider)), managed...)
		var proxies []string
		for _, assignment := range managed {
			key, _, _ := strings.Cut(assignment, "=")
			if len(otherSpelling(key)) > 0 {
				proxies = append(proxies, assignment)
			}
		}
		if len(proxies) > 0 {
			// The interactive shell can export a proxy or bypass list of its own. Restore the managed values after its rc files.
			carriers, extraEnv := codexShellEnvCarriers(proxies)
			env = append(env, extraEnv...)
			args = append(carriers, args...)
			script = codexShellRestoreEnv + script
		}
	} else {
		script = n.codexAppServerScript(launcher)
	}

	cmd := exec.Command(shell, append([]string{shellFlag(shell), script, "persona"}, args...)...)
	cmd.Env = withOpGuardEnv(env, n.dir)
	return cmd
}

func (n *Node) spawnCodexWithMode(id, cwd, launcher string, resume, spare bool, mode string, options ...modelExecution) (*assistantProc, error) {
	return n.spawnAssistantAppServer("codex", id, cwd, launcher, resume, spare, mode, options...)
}

func (n *Node) spawnAssistantAppServer(agent, id, cwd, launcher string, resume, spare bool, mode string, options ...modelExecution) (*assistantProc, error) {
	execution := executionOption(options)
	if agent == traexAgent && (spare || !traexAssistantOrigin(execution.Origin, execution.OriginKnown)) {
		return nil, errTraexAssistantOrigin
	}
	if err := execution.check(agent); err != nil {
		return nil, err
	}
	var source codexSource
	if agent == "codex" && (resume || id != "") {
		if !resume {
			return nil, errCodexAssistantThreadUnresolved
		}
		st, _ := n.state.get(id)
		var err error
		if cwd, err = n.codexAssistantResumeDir(id, st); err != nil {
			return nil, err
		}
		var ok bool
		source, ok = n.codexAssistantResumeSource(id, nil)
		if !ok {
			return nil, errCodexAssistantThreadUnresolved
		}
	}
	if err := n.prepareAssistantCwd(cwd, execution.Strict); err != nil {
		return nil, err
	}
	var catalog string
	if id != "" {
		catalog = n.launchCatalog(context.Background(), id, cwd, "", false)
	}
	procOrigin := execution.Origin
	if procOrigin == "" && !execution.OriginKnown && id != "" {
		procOrigin = n.assistantOrigin(id)
	}
	var root, memDir string
	if procOrigin == originInbox {
		root = n.realDir(cwd)
	} else {
		root, memDir = n.codexDirs(cwd)
	}
	key := "proc-" + randHex(8)
	shell, err := interactiveShell()
	if err != nil {
		return nil, err
	}
	compaction := n.assistantCompactionPolicy(launcher, cwd, "", execution)
	args, personaMCPOnly := n.codexAssistantArgs(key, n.dir, cwd, compaction.codexLimit())
	var writePolicy proto.AssistantWriteBoundary
	if agent == "codex" && procOrigin != originInbox {
		writePolicy = n.launchWritePolicy(context.Background(), id, execution)
		if !writePolicy.IsZero() {
			args = append(args, n.codexBoundaryArgs(key)...)
		}
	}
	if instructions := n.assistantCompactInstructions(id); instructions != "" {
		args = append(args, codexCompactPromptArgs(instructions)...)
	}
	var cmd *exec.Cmd
	if agent == traexAgent {
		args, personaMCPOnly = n.traexAssistantArgs(key, execution.Effort)
		cmd = n.traexAssistantCommand(shell, launcher, args)
	} else {
		cmd = n.codexAssistantCommand(shell, launcher, args)
		if source.home != "" {
			cmd.Env = identity.Environment(cmd.Env, "CODEX_HOME="+source.home)
		}
	}
	cmd.Dir = root
	gateEnv, releaseGates, nameGates := n.assistantLarkEnvNamed(cwd, id) // its addresses at the gate proxy go with the process
	categories := categoriesFromEnv(gateEnv)
	started := false
	defer func() {
		if !started {
			releaseGates()
		}
	}()
	// The app-server runs in a runner named by its process key (sessionhost_codex.go): it outlives this node
	// process, and a hot update hands it to the next one instead of stopping it.
	var runner *runnerProcess
	var proc atomic.Pointer[assistantProc]
	if runner, err = n.prepareCodexRunner(key, id, agent); err != nil {
		return nil, err
	}
	defer runner.abort()
	runner.retire = codexRunnerRetire(n.dir, &proc)
	gateEnv = runnerGateEnv(gateEnv, runner.endpoints().GateBase, n.gateProxyAddr())
	cmd.Env = identity.Environment(cmd.Env, gateEnv...)
	cmd.Env = identity.Environment(cmd.Env, modelSourceEnvironment(sourceSession(assistantModelSource(execution), id), n.bin)...)
	if agent == "codex" {
		cmd, err = n.confineCodexStart(writePolicy, cwd, cmd)
		if err != nil {
			return nil, err
		}
	}
	cmd.SysProcAttr = osproc.SessionGroupAttr()
	msysCmdLine(cmd)
	instructions := instructionsDigest(cwd)
	var stdin io.WriteCloser
	var stdout, stderr io.ReadCloser
	wait := runner.wait
	launchCtx, launchCancel := context.WithTimeout(context.Background(), 30*time.Second)
	if err = runner.start(launchCtx, noderunner.CommandSpec(cmd)); err != nil {
		launchCancel()
		return nil, fmt.Errorf("start %s: %w", launcher, err)
	}
	launchCancel()
	stdin, stdout, stderr = runner, runner.stdout, runner.stderr
	cmd.Process, _ = os.FindProcess(runner.childPID)
	started = true
	p := &assistantProc{runner: runner, id: id, agent: agent, launcher: launcher, cwd: cwd, cmd: cmd, stdin: stdin, exited: make(chan struct{}), exitDone: make(chan struct{}),
		stderrDone: make(chan struct{}),
		born:       time.Now(), lastActive: time.Now(), model: execution, fingerprint: n.executionFingerprint(launcher, execution), procKey: n.processKey(launcher, execution),
		catalogDigest: catalog, instructions: instructions, personaMCPOnly: personaMCPOnly, categories: categories, origin: procOrigin,
		pidStart: assistantPIDStart(cmd), writeLaunchPolicy: writePolicy}
	proc.Store(p)
	c := &codexConn{n: n, p: p, key: key, memDir: memDir, pending: map[int64]chan codexReply{}, asks: map[string]context.CancelFunc{}, files: map[string][]string{},
		nameGates: nameGates, resumeSource: source}
	p.cx = c
	trackCodexProtocol(c)
	n.mu.Lock()
	n.akeys[key] = p
	n.mu.Unlock()
	go n.watchCodexStderr(p, agent, key, stderr)
	p.owner.Store(n)
	liveAssistants.Store(p, struct{}{})
	go c.read(stdout)
	go n.watchCodexExit(p, c, key, wait, releaseGates)

	ctx, cancel := context.WithTimeout(context.Background(), codexStartTimeout)
	defer cancel()
	if err := c.start(ctx, id, root, resume, mode); err != nil {
		p.stop()
		return nil, fmt.Errorf("%s（%s app-server）没有启动起来: %w", launcher, agent, err)
	}
	// A new thread receives its session ID in c.start.
	if id == "" {
		digest := n.launchCatalog(ctx, p.id, cwd, "", false)
		p.mu.Lock()
		p.catalogDigest = digest
		p.mu.Unlock()
	}
	if !spare {
		n.mu.Lock()
		n.procs[p.id] = p
		n.mu.Unlock()
		if agent == "codex" { // with its thread id, a new thread's too (write_boundary_starts.go)
			n.recordWriteBoundaryStart(p.id, execution.IsMain, procOrigin == originInbox, writePolicy)
		}
	}
	return p, nil
}

// watchCodexStderr keeps the last lines an app-server printed on stderr (what a failed start said) and logs its errors,
// until its stderr ends.
func (n *Node) watchCodexStderr(p *assistantProc, agent, key string, stderr io.Reader) {
	defer close(p.stderrDone)
	var tail []string
	logLines(stderr, func(l string) {
		if strings.Contains(l, "ERROR") && !strings.Contains(l, "unrecognized configuration") {
			n.logger.Printf("assistant %s %s: %s", agent, key, l)
		}
		if clean := strings.TrimSpace(ansiRe.ReplaceAllString(l, "")); clean != "" {
			if tail = append(tail, clean); len(tail) > assistantStderrTail {
				tail = tail[1:]
			}
			p.mu.Lock()
			p.stderrTail = append([]string(nil), tail...)
			p.mu.Unlock()
		}
	})
}

// watchCodexExit waits for an app-server conversation's process (its own child, or the app-server in a runner,
// started here or taken over from an earlier node process) to end, takes it out of the node's tables and releases
// what its start held. A runner handed over to the next node process never ends here: its wait never returns.
func (n *Node) watchCodexExit(p *assistantProc, c *codexConn, key string, wait func() error, releaseGates func()) {
	defer close(p.exitDone)
	waitErr := wait()
	// Out of the tables before anything slower: the pid is free for the system to reuse from here on.
	// A replaced process's late exit is not confused with the current one (detachReaped checks the table).
	owner, wasSpare, recovery := n.detachReaped(p, p.id, key, nil)
	if p.runner == nil && p.stopped.Load() {
		osproc.SweepGroup(p.cmd.Process.Pid, assistantGroupSweep)
	}
	releaseGates()
	c.mu.Lock()
	c.closed = true
	for _, cancel := range c.asks {
		cancel()
	}
	c.mu.Unlock()
	forgetCodexLedger(c)
	liveAssistants.Delete(p)
	close(p.exited)
	if n.keeper != nil {
		n.keeper.forget(p) // kept by a handover while its group was being swept
	}
	if wasSpare || p.id == "" {
		return
	}
	if recovery != nil {
		owner.finishAssistantRecoveryOnExit(p, recovery)
		return
	}
	o := p.ownerOr(owner)
	o.recordAssistantExitError(p.id, p, waitErr)
	o.emitDelta(p.id, "")
	o.notifySessions()
}

// codexDirs is the workspace and the memory directory (made if missing) as Codex gets them, symlinks resolved: both
// are writable roots, and its macOS sandbox refuses one with a symlink in it (~/.persona → .persona, a ~/.claude kept in
// dotfiles), turning every command down before it runs. Only Codex sees the real paths; the session keeps its cwd.
func (n *Node) codexDirs(cwd string) (root, memDir string) {
	memDir = n.memoryForUse(cwd)
	if err := os.MkdirAll(memDir, 0o700); err != nil {
		n.logger.Printf("assistant codex: memory dir: %v", err)
	}
	return n.realDir(cwd), n.realDir(memDir)
}

func (n *Node) realDir(dir string) string {
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		n.logger.Printf("assistant codex: resolve %s: %v", dir, err)
		return dir
	}
	return real
}

// Codex uses this prompt for both manual and automatic compaction; JSON strings are valid TOML basic strings.
func codexCompactPromptArgs(instructions string) []string {
	raw, _ := json.Marshal(instructions)
	return []string{"-c", "compact_prompt=" + string(raw)}
}
