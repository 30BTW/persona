package node

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/nwverse/persona/server/internal/assistantskills"
	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/extension/sandbox"
	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/node/turnresume"
	"github.com/nwverse/persona/server/internal/noderunner"
	"github.com/nwverse/persona/server/internal/osproc"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/rpc"
)

const assistantShellReady = "__PERSONA_ASSISTANT_SHELL_READY__"

// An assistant process that exits within assistantEarlyExit of starting failed to start: its last assistantStderrTail
// stderr lines go to the log.
const (
	assistantGroupSweep = time.Second
)

// assistantStartWait: how long a send that started a fresh process waits for its first output before answering. A
// launcher that cannot start (its node socket gone, a shell error) exits within a second or two; the message written
// to it is lost, so the send fails with what it printed instead of leaving the message at "Delivering" for good.
var assistantStartWait = 8 * time.Second

// A launcher whose command is missing for a moment is started again a few times before the send fails (#2581):
// Claude Code's auto-updater reinstalls it with npm, which moves the old install away and writes the new one about
// 2.5 s later, and a machine with old long-running claude processes reinstalls every minute or two. A start in that
// window got "command not found: claude" and the user saw "send to claude: write |1: file already closed".
var (
	assistantStartRetries    = 3
	assistantStartRetryDelay = 2 * time.Second
)

// assistantHasResumeTranscript also checks the selected Claude profile when discovery misses it.
func (n *Node) assistantHasResumeTranscript(id, configDir string, checkClaudeProfile bool) bool {
	if n.transcriptPath(id) != "" {
		return true
	}
	if !checkClaudeProfile || !n.claudeResumeFallback(id, configDir, true) {
		return false
	}
	n.logf("assistant %s: resuming Claude using a transcript found directly in its profile", short(id))
	return true
}

// claudeResumeFallback checks the start's profile against discovery policy. A scoped node also needs positive
// transcript evidence for its own working directory, including when Claude reports a collision.
func (n *Node) claudeResumeFallback(id, configDir string, requireTranscript bool) bool {
	if configDir == "" || !validID(id) {
		return false
	}
	dir := n.assistantConfigPath(configDir)
	if n.sessionScope != nil {
		return sessionScopeWithin(n.sessionScope.claude, filepath.Join(dir, "projects")) &&
			nodekit.ClaudeProfileHasTranscript(dir, id, n.scopedTranscriptAllows)
	}
	var blocked []string
	if d := n.cdirs; d != nil {
		d.mu.Lock()
		blocked = slices.Clone(d.blocked)
		d.mu.Unlock()
	}
	def := n.expandClaudeDir(n.defaultClaudeDir())
	// An unavailable real path leaves the spelling for the exclusion checks.
	real, _ := filepath.EvalSymlinks(dir)
	defReal, _ := filepath.EvalSymlinks(def)
	localProfile := filepath.Dir(dir) == filepath.Join(n.dir, "profiles")
	return !n.claudeProfileExcluded(dir, real, def, defReal, blocked, n.lazyOwnPersona(), localProfile) &&
		(!requireTranscript || nodekit.ClaudeProfileHasTranscript(dir, id, nil))
}

// assistantStartupRefusal is for startup failures before assistantSend calls the input writer.
func assistantStartupRefusal(err error) error {
	var coded *rpc.Error
	if errors.As(err, &coded) && coded.Code != "" {
		return err
	}
	var data map[string]any
	if errors.Is(err, errAssistantOriginUnknown) {
		data = map[string]any{"reason": assistantwire.ReasonOriginUnavailable}
	}
	return host.Mark(refusal(assistantwire.CodeAssistantStartFailed, err.Error(), data), err)
}

// spawnAssistant starts the conversation's process for its launcher's agent: claude -p (spawnClaude) or codex
// app-server (spawnCodex). A new Codex conversation (id "") gets its id from Codex.
func (n *Node) spawnAssistant(id, cwd, launcher string, resume, spare bool, options ...modelExecution) (*nodeassistant.Process, error) {
	return n.spawnAssistantWith(id, cwd, launcher, resume, spare, spawnRound{}, options...)
}

// spawnAssistantWith is spawnAssistant for a round of the background supervisor too (round, assistant_round.go): a Claude
// process resumed at its anchor with the round's tools. Only Claude takes a round (superviseRound).
func (n *Node) spawnAssistantWith(id, cwd, launcher string, resume, spare bool, round spawnRound, options ...modelExecution) (*nodeassistant.Process, error) {
	done, err := n.reload.enter()
	if err != nil {
		return nil, err
	}
	defer done()
	agent := n.agentOf(launcher)
	if isGuest, isRoom, guestKind, guestTools, _ := n.guestSessionInfo(id, cwd); isGuest {
		if sessionassistant.CheckGuestToolsForKind(guestKind, guestTools) != nil {
			if isRoom {
				return nil, errRoomRecord
			}
			return nil, errGuestAgent
		}
		if err := n.checkGuestCwd(isRoom, cwd); err != nil {
			return nil, err
		}
		if agent != "claude" {
			// A guest (a meeting's room too) runs on Claude Code only, whatever starts its process: on a launcher
			// that runs another agent by now it would get that agent's tools and the owner's setup. assistant.send
			// refuses it before this; a compaction (assistant_compact.go) resumes a process that is not running
			// through here alone.
			return nil, errGuestAgent
		}
	} else if (executionOption(options).Visitor || n.isVisitorSession(id)) && agent != "claude" {
		n.logVisitorWithoutIsolation(id, cmp.Or(agent, launcher))
	}
	if agent == traexAgent {
		// The main-repo TRAE app-server launch is retired; active TRAE runs on the runtime/remote-driver extension.
		// Refuse instead of falling through to the Claude spawner, which would start the wrong agent on this id.
		return nil, unsupportedAgentTypeError(traexAgent)
	}
	if rt, ok := runnerRuntimes[agent].(codexRunner); ok {
		// Codex runs its app-server through its runtime adapter, hosted in a runner with runner hosting on
		// (sessionhost_codex.go).
		return rt.spawn(n, id, cwd, launcher, resume, spare, "", options...)
	}
	if id == "" {
		id = newUUID()
	}
	return n.spawnClaudeWith(id, cwd, launcher, resume, spare, round, options...)
}

// visitorMCPAndTools returns the isolated MCP and tool flags for a visitor-tree conversation: Persona's MCP server
// alone with --strict-mcp-config, no built-in tools (--tools ""), and only Persona MCP tools allowed.
func (n *Node) visitorMCPAndTools(id string) []string {
	return nodekit.VisitorMCPFlags(n.bin, nodekit.AssistantMCPEnv(id, n.dir), n.assistantTools())
}

// claudeAssistantMCPFlags: direct is a conversation under the direct prompt profile (direct_prompt.go): Claude Code's
// whole built-in tool set in place of the assistant's list. A guest, a supervision round and an Inbox conversation keep
// theirs; the MCP servers, permission and deny rules are the same.
func (n *Node) claudeAssistantMCPFlags(id, cwd string, toolSet string, inbox bool, mounts assistantwire.AssistantMCPMounts, direct bool) ([]string, bool) {
	if isGuest, _, kind, guestTools, _ := n.guestSessionInfo(id, cwd); isGuest { // assistant_guest.go: nothing else of the below
		st, _ := n.state.get(id)
		return nodekit.GuestMCPFlags(n.bin, nodekit.AssistantMCPEnv(id, n.dir), kind,
			meetingGuestDefaultBuiltinTools, meetingGuestWebReadBuiltinTools, guestTools,
			sessionassistant.MeetingWebReadAllowed(kind, st.GuestWebRead), kind == guestMeeting), false
	}
	if n.isVisitorSession(id) {
		return n.visitorMCPAndTools(id), false
	}
	inbox = toolSet == "" && inbox
	builtins := assistantBuiltinTools
	var extensions []proto.AssistantMCPServer
	var inboxRead, inboxDeny []string
	if toolSet == "" {
		if inbox {
			builtins = assistantInboxBuiltinTools
			inboxRead, inboxDeny = n.inboxReadRules(), n.inboxSecretDenyRules() // inbox_policy.go
		} else if direct {
			builtins = directBuiltinTools
		}
		extensions = n.assistantLark(context.Background()).MCPServers // assistant_mcp.go
	} else {
		builtins = roundBuiltinTools
	}
	return nodeassistant.BuildClaudeMCPFlags(n.bin, n.dir, id, cwd, toolSet, inbox, mounts,
		builtins, n.assistantTools(), extensions, inboxRead, inboxDeny, n.healthDenyRules(cwd)) // healthdeny.go
}

func claudeShellBuiltins(goos, tools string) string { return nodekit.ClaudeShellBuiltins(goos, tools) }

// assistantCLICommand is the command that runs the conversation's claude on the CLI: an interactive shell so ~/.zshrc
// defines the launcher function, "$@" passing our flags through; itself: Claude Code's executable past a `claude` alias
// or function instead (claudeItself). In the agent sandbox when it is on (agentsandbox.go). A managed launcher's shell
// is not wrapped: it runs `personad launch`, which fetches the launcher's settings outside the sandbox and wraps only
// the agent it execs (launchExec).
func (n *Node) assistantCLICommand(shell, launcher, cwd string, itself bool, args, env []string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		env = osproc.PowerShellEnvironment(shell, env)
		env = append(withoutEnv(env, []string{claude.PowerShellToolEnv}), claude.PowerShellToolEnv+"=1")
	}
	command := n.launcherCommandIn(launcher, envValue(env, "CLAUDE_CONFIG_DIR"), scriptPath)
	if itself {
		command = commandInProfile(localClaudeCommand(), envValue(env, "CLAUDE_CONFIG_DIR"), scriptPath)
	}
	// Restore command gates after shell startup resets PATH. SessionStart does
	// the same for Bash tool calls after Claude restores its shell snapshot.
	prefix := ""
	if bin := envValue(env, "PERSONA_ASSISTANT_BIN"); bin != "" && envValue(env, "PERSONA_ASSISTANT") == "1" {
		prefix = "export PATH=" + scriptPath(bin) + `:"$PATH"; `
		if runtime.GOOS == "windows" {
			prefix = "$env:PATH = " + powerShellQuote(bin+string(os.PathListSeparator)) + " + $env:PATH; "
		}
	}
	// Clear the shell default after login scripts as well as in the runner
	// environment. A forced effort otherwise overrides every session control.
	env = withoutEnv(env, []string{assistantEffortEnv})
	if runtime.GOOS == "windows" {
		prefix += "$env:CLAUDE_CODE_EFFORT_LEVEL = $null; "
	} else {
		prefix += "unset CLAUDE_CODE_EFFORT_LEVEL; "
	}
	argv := append([]string{shell, shellFlag(shell), prefix + `echo ` + assistantShellReady + `; ` + command + ` "$@"`, "persona"}, args...)
	if runtime.GOOS == "windows" {
		argv = shellCLICommand(context.Background(), shell, prefix+"[Console]::Out.WriteLine("+powerShellQuote(assistantShellReady)+"); "+command, args).Args
	}
	if _, managed := n.managedLauncher(launcher); !managed {
		base := env
		argv, env, _ = wrapAgent("assistant", n.home, n.dir, cwd, settingsArgs(args),
			func() *sandbox.StatusReason { return claudeInnerReason(args, base, cwd, n.home, n.claudeConfigDirs()) }, argv, env, n.logger.Printf)
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = cwd, env
	return cmd
}

func (n *Node) spawnClaude(id, cwd, launcher string, resume, spare bool, options ...modelExecution) (*nodeassistant.Process, error) {
	return n.spawnClaudeWith(id, cwd, launcher, resume, spare, spawnRound{}, options...)
}

func (n *Node) spawnClaudeWith(id, cwd, launcher string, resume, spare bool, round spawnRound, options ...modelExecution) (*nodeassistant.Process, error) {
	return n.spawnClaudeWithOS(runtime.GOOS, id, cwd, launcher, resume, spare, round, options...)
}

func (n *Node) spawnClaudeWithOS(goos, id, cwd, launcher string, resume, spare bool, round spawnRound, options ...modelExecution) (*nodeassistant.Process, error) {
	if goos == "windows" {
		home, _ := os.UserHomeDir()
		cwd = claudeHomeStartDirectory(goos, "claude", cwd, home, n.assistantDirOf(".persona/assistant"))
	}
	if round.anchor != "" {
		isGuest, _, _, _, _ := n.guestSessionInfo(id, cwd)
		if !resume || spare || isGuest {
			return nil, errors.New("a supervision round resumes a Claude conversation")
		}
	}
	execution := executionOption(options)
	startCtx := nodekit.StartContext(execution.StartupContext)
	if err := startCtx.Err(); err != nil {
		if proto.IsExternalLauncher(launcher) {
			return nil, externalAdapterError(startCtx, err)
		}
		return nil, err
	}
	if err := execution.check("claude"); err != nil {
		return nil, err
	}
	resolvedModel, err := n.resolveClaudeModelArg(startCtx, launcher, execution.Model)
	if err != nil {
		return nil, err
	}
	if err := n.checkExternalAssistant(startCtx, id, launcher, execution, spare); err != nil {
		return nil, err
	}
	isGuest, isRoom, guestKind, guestTools, _ := n.guestSessionInfo(id, cwd)
	visitor := !isGuest && (execution.Visitor || n.isVisitorSession(id))
	router := !isGuest && !visitor && (execution.IsRouter() || n.isRouterSession(id))
	if visitor && (spare || round.anchor != "") {
		return nil, nodekit.ErrVisitorWarm
	}
	if router && (spare || round.anchor != "") {
		return nil, refusal(assistantwire.CodeRouterRuntimeUnsupported, "router session cannot use a warm spare or supervision round", nil)
	}
	if visitor && proto.IsExternalLauncher(launcher) {
		n.logVisitorWithoutIsolation(id, launcher)
	}
	if isGuest {
		if sessionassistant.CheckGuestToolsForKind(guestKind, guestTools) != nil {
			if isRoom {
				return nil, errRoomRecord // a meeting's room never runs with the assistant's tools
			}
			return nil, errGuestAgent
		}
		if err := n.checkGuestCwd(isRoom, cwd); err != nil {
			return nil, err
		}
	}
	if err := n.prepareAssistantCwd(cwd, execution.Strict); err != nil {
		return nil, err
	}
	catalog := n.launchCatalog(startCtx, id, cwd, round.toolSet, isGuest, !isGuest && !visitor && !execution.TurnResumeToolsDisabled)
	guest := isGuest // a guest, a meeting's room too (assistant_guest.go)
	isolated := guest || visitor
	var writePolicy proto.AssistantWriteBoundary
	if !isolated {
		writePolicy = n.launchWritePolicy(startCtx, id, execution)
	}
	execution.ConfigDir, err = n.assistantProfileSelection(context.Background(), id, launcher, execution.ConfigDir, resume)
	if err != nil {
		return nil, err
	}
	configDir := n.assistantConfigDir(launcher, execution.ConfigDir)
	configPath := n.assistantConfigPath(execution.ConfigDir)
	if isolated {
		// Guests and visitors never load owner source settings; only create their private profile.
		if err := os.MkdirAll(configPath, 0o700); err != nil {
			return nil, err
		}
	} else if err := n.prepareAssistantProfile(configPath); err != nil {
		return nil, err
	}
	args := []string{"-p", "--input-format", "stream-json", "--output-format", "stream-json", "--verbose",
		"--include-partial-messages"}
	args, err = nodeassistant.AppendSystemPromptArgs(args, goos, n.localSystemLayer(cwd, execution), isolated, n.taskInstructionFile)
	if err != nil {
		return nil, err
	}
	// Persona's hooks: a plugin, or in --settings for a claude that loads none (hooksplugin.go).
	settings, hooks := n.claudeStartSettings(startCtx, launcher, "assistant", cwd, configPath)
	if !isolated {
		var sourceErr error
		settings, sourceErr = n.sourceClaudeSettings(startCtx, launcher, cwd, settings, configPath, sourceSession(assistantModelSource(execution), id))
		if sourceErr != nil {
			return nil, sourceErr
		}
	}
	compaction := n.assistantCompactionPolicy(launcher, cwd, settings, execution)
	// The direct prompt profile (direct_prompt.go); never a guest's, visitor's or supervision round's process.
	procOrigin := execution.Origin
	if procOrigin == "" && !execution.OriginKnown && id != "" {
		procOrigin = n.assistantOrigin(id)
	}
	compaction.direct = nodekit.DirectRole(execution.IsMain, execution.SupervisionRole, execution.DirectLeader, procOrigin == originInbox) && !isolated && !router && round.toolSet == "" && n.preparedPrompt(cwd).direct
	if hooks == "" && n.launcherOwnSettings(startCtx, launcher) != "" {
		compaction.ownSettings = ""
	}
	toolSearch := n.assistantToolSearch(launcher, execution.Model, compaction)
	if visitor {
		toolSearch = toolSearchStart{env: "false", forceOff: true}
	}
	compaction.toolSearchOff = toolSearch.forceOff
	if toolSearch.forceOff && !visitor {
		n.logger.Printf("assistant %s: starts with every tool loaded: %s refused tool search for model %q", short(id), launcher, execution.Model)
	}
	// The node resolves the original upstream before substituting the local endpoint.
	// A launcher/policy overriding our final settings simply never reaches it.
	startedCacheProxy := false
	var runner *nodeassistant.Runner
	var cacheProxy nodeassistant.WarmProxy
	var cacheNoProxyUpper, cacheNoProxyLower string
	runner, cacheProxy, cacheNoProxyUpper, cacheNoProxyLower, err = n.prepareClaudeRunner(startCtx, id, launcher, cwd, settings, configPath, compaction, execution, spare || isolated || round.anchor != "")
	if err != nil {
		return nil, err
	}
	defer func() {
		runner.Abort()
	}()
	if cacheProxy != nil {
		compaction.cacheProxyBase = cacheProxy.BaseURL()
		compaction.cacheProxyNoProxyUpper = cacheNoProxyUpper
		compaction.cacheProxyNoProxyLower = cacheNoProxyLower
	}
	defer func() {
		if cacheProxy != nil && !startedCacheProxy {
			cacheProxy.Close()
		}
	}()
	var settingsErr error
	settings, settingsErr = n.assistantCompactionSettings(id, cwd, settings, compaction)
	if settingsErr != nil {
		return nil, settingsErr
	}
	if n.guestKindOf(id) == guestMeeting && !guest {
		return nil, errRoomRecord // a meeting's room never runs with the assistant's tools
	}
	if guest { // none of the owner's Claude Code setup (assistant_guest.go)
		if settings, settingsErr = n.guestSettingsFile(id, cwd, configPath, settings, hooks == ""); settingsErr != nil {
			return nil, settingsErr
		}
		settings, settingsErr = n.sourceClaudeSettingsFor(startCtx, launcher, cwd, settings, configPath, sourceSession(assistantModelSource(execution), id), true)
		if settingsErr != nil {
			return nil, settingsErr
		}
		args = append(args, sessionassistant.GuestSettingArgs()...)
	} else if visitor { // none of the owner's Claude Code setup, CLAUDE.md, rules, or auto-memory
		if settings, settingsErr = n.visitorSettingsFile(id, cwd, configPath, settings, hooks == ""); settingsErr != nil {
			return nil, settingsErr
		}
		settings, settingsErr = n.sourceClaudeSettingsFor(startCtx, launcher, cwd, settings, configPath, sourceSession(assistantModelSource(execution), id), true)
		if settingsErr != nil {
			return nil, settingsErr
		}
		args = append(args, nodekit.VisitorSettingArgs()...)
	}
	if !writePolicy.IsZero() {
		settings, settingsErr = n.claudeWriteBoundarySettings(cwd, settings)
		if settingsErr != nil {
			return nil, settingsErr
		}
	}
	var fixedEffort string
	if !isolated && !proto.IsExternalLauncher(launcher) {
		fixedEffort = n.fixedAssistantEffort(cwd, configPath, settings, compaction)
		_, wanted := n.tuiStartModes(id, "", execution)
		if err := checkFixedAssistantEffort(fixedEffort, wanted); err != nil {
			return nil, err
		}
	}
	if settings != "" {
		args = append(args, "--settings", settings)
	}
	if hooks != "" {
		args = append(args, "--plugin-dir", hooks)
	}
	// The no-ask rules' key from the same state the rules below come from (assistantTools), before anything later in
	// the start syncs the skills: a copy that sync repairs then changes the key, and the next message starts again with
	// the rule (instructionsStale). A guest gets none of those rules.
	noAskSkills, noAsk := "", ""
	if !isolated {
		noAskSkills = n.assistantSkillsDir()
		noAsk = assistantskills.NoAskKey(noAskSkills)
	}
	// procOrigin is resolved above (it also feeds compaction.direct).
	var mounts assistantwire.AssistantMCPMounts
	privateMCP := false
	if execution.TurnResumeToolsDisabled {
		args = append(args, turnresume.ClaudeToolArgs()...)
	} else if visitor || router {
		args = append(args, n.visitorMCPAndTools(id)...)
	} else {
		mounts = n.preparedMCPMounts(cwd)
		var mcpFlags []string
		mcpFlags, privateMCP = n.claudeAssistantMCPFlags(id, cwd, round.toolSet, procOrigin == originInbox, mounts, compaction.direct)
		args = append(args, mcpFlags...)
	}
	model := resolvedModel
	if execution.Model == "" && resume && execution.Fingerprint != "" && !guest {
		// The model configuration names none: the launcher's default, not the model the session ran on last
		// (assistant_resume_model.go). A guest keeps what it started on.
		model = n.claudeModelArg(launcher, n.resumeModel(launcher, cwd, settings, configPath))
	}
	// bypassPermissions only takes as a flag at start; the other modes are set with a control request (syncAssistantModes).
	var startMode, wantMode string
	if !spare && !isolated && !router {
		if wantMode, _ = n.modesOf(id); wantMode == proto.ModeBypass {
			startMode = wantMode
		}
	}
	args = append(args, nodeassistant.ClaudeStartArgs(model, startMode, resume, id, round.anchor)...)
	// Tool search by where the requests go (toolSearchFor, #10365): personad mcp marks the Persona tools used all the
	// time alwaysLoad, the rest and other MCP servers' tools wait behind ToolSearch (#5838, #7317). On Anthropic's own
	// API, ENABLE_TOOL_SEARCH=true lifts Claude Code's hold-off for a conversation that ran without ToolSearch (one from
	// before #5839), which would otherwise load every tool until it is compacted. Behind a gateway true would also lift
	// Claude Code's own rule that keeps tool search off there, so a gateway gets false (every tool up front), and a
	// start that cannot tell where its requests go gets nothing: Claude Code decides, as before #7371. A value the
	// node inherited never reaches claude.
	startEnv := []string{"PERSONA_ASSISTANT=1"}
	if procOrigin == originInbox || visitor || n.localMemoryOff(context.Background(), cwd) {
		startEnv = append(startEnv, "CLAUDE_CODE_DISABLE_AUTO_MEMORY=1")
	}
	if toolSearch.env != "" {
		startEnv = append(startEnv, toolSearchEnv+"="+toolSearch.env)
	}
	env := identity.Environment(withoutEnv(os.Environ(), []string{toolSearchEnv, categoriesEnv, categoriesFileEnv}), append(startEnv, compaction.env()...)...)
	env = n.claudeProcessEnv(env, configDir)
	if cacheProxy != nil {
		env = identity.Environment(env,
			"ANTHROPIC_BASE_URL="+cacheProxy.BaseURL(),
			"NO_PROXY="+compaction.cacheProxyNoProxyUpper,
			"no_proxy="+compaction.cacheProxyNoProxyLower,
		)
	}
	var gateEnv []string
	releaseGates := func() {}
	if !isolated {
		gateEnv, releaseGates = n.assistantLarkEnv(cwd, id) // its addresses at the gate proxy go with the process
	}
	categories, categoriesFile := categoriesFromEnv(gateEnv), ""
	if !isolated && !proto.IsExternalLauncher(launcher) {
		categoriesFile = nodeassistant.NewCategoriesFile(n.dir, categories.Value, categories.Known)
		gateEnv = append(gateEnv, categoriesFileEnv+"="+categoriesFile) // "" when it could not be made: a change needs a new process
	}
	cleanupMCP := func() {}
	cleanupAdapter := func() {}
	started := false
	defer func() {
		if !started {
			cleanupMCP()
			cleanupAdapter()
			releaseGates()
			nodeassistant.RemoveCategoriesFile(categoriesFile)
		}
	}()
	if runner != nil {
		gateEnv = nodeassistant.RunnerGateEnv(gateEnv, runner.Endpoints().GateBase, n.gateProxyAddr())
	}
	env = identity.Environment(env, gateEnv...)
	if guest {
		env = withOpGuardEnv(env, n.dir)
	}
	shell, err := interactiveShell()
	if err != nil {
		return nil, err
	}
	if privateMCP {
		args, cleanupMCP, err = nodeassistant.PrivateAssistantMCPFlags(args)
	} else {
		args, cleanupMCP, err = nodeassistant.CLIMCPFlags(args)
	}
	if err != nil {
		return nil, fmt.Errorf("prepare assistant MCP config: %w", err)
	}
	itself := resume && n.claudeItself(id, launcher)
	if itself {
		n.logger.Printf("assistant %s: started on the Agent SDK: resumes with claude itself in its recorded profile, not the claude launcher", short(id))
	}
	var cmd *exec.Cmd
	// Interactive Claude Code in place of claude -p when the setting asks for it (assistant_tui.go): the bridge gets
	// both commands, and runs the print-mode one when the interactive one does not start. Not for an external
	// launcher, whose adapter is the command.
	var tui bool
	var promptSuggestions bool
	// Only a conversation started with the boundary says so in its hooks (nodeclient.Request.WriteBoundary): never one
	// that inherited the variable from the node's own environment.
	env = withoutEnv(env, []string{"PERSONA_MAIN_WRITE_BOUNDARY"})
	if !writePolicy.IsZero() {
		env = append(env, "PERSONA_MAIN_WRITE_BOUNDARY=1")
	}
	var tuiNote, tuiMode, tuiEffort, inputJournal, inputLaunch string
	var tuiLine []byte
	if proto.IsExternalLauncher(launcher) {
		cmd, cleanupAdapter, err = n.externalCLICommand(startCtx, id, launcher, cwd, execution, args, env)
		if err != nil {
			cleanupAdapter = func() {}
			return nil, err
		}
	} else {
		tui, tuiNote = tuiWanted(execution, guest, spare, round, wantMode)
		if n.claudePromptSuggestionsWanted(startCtx, launcher, procOrigin, isolated, router, spare, tui, round, execution) {
			args = append(args, "--prompt-suggestions")
			promptSuggestions = true
		}
		cmd = n.assistantCLICommand(shell, launcher, cwd, itself, args, env)
		if tui {
			tuiMode, tuiEffort = n.tuiStartModes(id, wantMode, execution)
			full := withStartModes(args, tuiMode, tuiEffort)
			interactive := n.assistantCLICommand(shell, launcher, cwd, itself, tuiArgs(full), env)
			inputJournal, inputLaunch = n.tuiInputPath(id), newUUID()
			printCmd := n.assistantCLICommand(shell, launcher, cwd, itself, full, env)
			cmd, tuiLine = n.assistantTUICommand(tuiSpec{Session: id, Cwd: cwd, Resume: resume, AcceptBypass: tuiMode == proto.ModeBypass,
				ConfigDirs: slices.Compact(append([]string{envValue(env, "CLAUDE_CONFIG_DIR")}, n.claudeConfigDirs()...)), SubmitConfirm: execution.TUISubmitConfirm,
				InputJournal: inputJournal, InputLaunch: inputLaunch}, interactive, printCmd)
		}
	}
	cmd, err = n.confineClaudeStart(writePolicy, cwd, cmd)
	if err != nil {
		return nil, err
	}
	cmd.SysProcAttr = osproc.GroupAttr() // so stop() can kill the whole group
	msysCmdLine(cmd)
	var stdin io.WriteCloser
	var stdout, stderr io.ReadCloser
	if runner != nil {
		ctx, cancel := context.WithTimeout(startCtx, 30*time.Second)
		if proto.IsExternalLauncher(launcher) {
			// Its own runtime (external:<adapter id>), handed over with its adapter's target (sessionhost_external.go).
			err = n.startExternalHosted(ctx, runner, id, launcher, cmd)
		} else {
			err = runner.Start(ctx, noderunner.CommandSpec(cmd))
		}
		cancel()
		if err != nil {
			if proto.IsExternalLauncher(launcher) {
				return nil, externalAdapterError(startCtx, err)
			}
			// As a direct start said it, with why the runner could not start the child (noderunner Launch).
			return nil, fmt.Errorf("start %s: %w", launcher, err)
		}
		stdin, stdout, stderr = runner, runner.Stdout(), runner.Stderr()
		cmd.Process, _ = os.FindProcess(runner.Meta().ChildPID)
	}
	started = true
	if tuiLine != nil {
		// The bridge reads its spec before anything else; one that cannot take it is a start that failed (awaitStart).
		_, _ = stdin.Write(tuiLine)
	}
	processExecution := execution
	processExecution.StartupContext = nil // a live or resident process must never keep the completed RPC's context
	processExecution.Visitor = visitor
	if router {
		processExecution.SessionProfile = assistantwire.SessionProfileRouter
	}
	procKey := n.processKey(launcher, processExecution)
	if visitor || router {
		procKey = "" // visitor and router sessions never enter shared process reuse keys
	}
	// Effort is deliberately unconfirmed here: --effort cannot express auto and
	// launcher environment/policy can override a flag. syncAssistantModes must
	// receive its ACK before the user's first input, just as for live changes.
	mode, effort := startMode, ""
	if tui {
		mode, effort = tuiMode, tuiEffort // its start flags: nothing to set by control request (syncAssistantModes)
	}
	p := nodeassistant.NewProcess(agentexec.ProcessStart{ID: agentexec.SessionID(id), Agent: "claude", Launcher: launcher, Cwd: cwd, Cmd: cmd, Stdin: stdin, PIDStart: assistantPIDStart(cmd),
		Born: time.Now(), LastActive: time.Now(), Mode: mode, Effort: effort, CanBypass: startMode == proto.ModeBypass, FixedEffort: fixedEffort,
		Fingerprint: n.executionFingerprint(launcher, processExecution), ProcKey: procKey, CatalogDigest: catalog, MCPRevision: mounts.Revision,
		NoAskSkills: noAskSkills, NoAsk: noAsk, WritePolicy: writePolicy,
		Categories: categories.Value, CategoriesKnown: categories.Known, CategoriesFile: categoriesFile,
		Origin: procOrigin, Guest: guest, Visitor: visitor, Direct: compaction.direct,
		CompactIdleAt: compaction.idle(), DeclaredWindow: compaction.declared(), Endpoint: compaction.endpoint,
		ToolSearchEnv: toolSearch.env, ToolSearchOff: toolSearch.forceOff,
		Round: round.anchor != "" && !round.rewind, RequireInit: round.anchor != "", ToolSet: round.toolSet,
		TUI: tui, TUINote: tuiNote, PromptSuggestions: promptSuggestions, InputJournal: inputJournal, InputLaunch: inputLaunch, ControlWait: n.controlWait, StartupWait: n.startupWait}, agentexec.ProcessRun{}, processExecution.Execution, processExecution.opening)
	p.WatchedOn(runner, cacheProxy, false)
	startedCacheProxy = true
	if cacheProxy != nil && !visitor && !router {
		n.cacheWarmPool().Put(id, cacheProxy, launcher, processExecution.Execution, n.executionFingerprint(launcher, modelExecution{}))
	}
	if !guest && !execution.TurnResumeToolsDisabled && !tui && !proto.IsExternalLauncher(launcher) {
		p.AwaitsTools(n.logf)
	}
	local, isLocal := n.managedLauncher(launcher)
	isLocal = isLocal && local.Local && !tui
	if isLocal && !resume {
		p.OwesFirstTurn(n.localFirstTurnOf(startCtx, launcher, configDir))
	}
	n.bindOwner(p)
	p.Lives()
	if !spare {
		n.publishSession(p)
		if !isolated { // so a node started afresh still knows a protected main one (write_boundary_starts.go)
			n.recordWriteBoundaryStart(id, execution.IsMain, execution.Origin == originInbox, writePolicy)
		}
	}
	stderrLogger := n.logger
	if runner != nil {
		stderrLogger = log.New(io.Discard, "", 0)
	}
	go p.WatchStderr(stderrLogger, stderr)
	go n.readAssistant(p, stdout)
	go n.watchClaudeExit(p, cmd, cacheProxy, cleanupMCP, cleanupAdapter, releaseGates)
	if proto.IsExternalLauncher(launcher) {
		if err := p.ConfirmExternalInitialize(startCtx, 5*time.Second,
			externalAdapterGroupSweep+externalAdapterPipeGrace,
			func(err error) error { return externalAdapterError(startCtx, err) }, n.logger); err != nil {
			return nil, err
		}
	}
	if isLocal {
		if err := n.awaitLocalLauncher(startCtx, p, resume); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// watchClaudeExit waits for a Claude process (direct or runner-hosted, started here or adopted from an earlier node
// process) to end and takes it out of the node's tables, then releases what its start held.
func (n *Node) watchClaudeExit(p *nodeassistant.Process, cmd *exec.Cmd, cacheProxy nodeassistant.WarmProxy, cleanupMCP, cleanupAdapter, releaseGates func()) {
	defer p.ExitHandled()
	id, launcher, runner := p.ID(), p.StartedWith().Launcher, p.RunnerProc()
	var waitErr error
	if runner != nil {
		waitErr = runner.Wait()
	} else {
		waitErr = cmd.Wait()
	}
	// Out of the tables before anything slower: the pid is free for the system to reuse from here on.
	// A retry that recycles its tripped proxy is already taking over this turn.
	owner, wasSpare, recovery := n.detachReaped(p, id, "", func() bool { return !p.Stopped() || !p.CacheWarmTripped() })
	if cacheProxy != nil {
		cacheProxy.CloseListener()
	}
	if proto.IsExternalLauncher(launcher) {
		if !osproc.SweepGroup(cmd.Process.Pid, externalAdapterGroupSweep) {
			n.logger.Printf("assistant %s: external process group cleanup budget exhausted", short(id))
		}
	} else if runner == nil && p.Stopped() {
		osproc.SweepGroup(cmd.Process.Pid, assistantGroupSweep)
	}
	cleanupMCP()
	cleanupAdapter()
	releaseGates()
	nodeassistant.RemoveCategoriesFile(p.StartedWith().CategoriesFile)
	p.Ended()
	n.retireAuthority(true, p, false) // kept by a handover while its group was being swept
	if wasSpare {
		return
	}
	if recovery != nil {
		owner.finishAssistantRecoveryOnExit(p, recovery, waitErr)
		return
	}
	o := ownerOf(p, owner)
	o.recordAssistantExitError(id, p, waitErr)
	o.emitLive(p, "")
	o.notifySessions()
	if p.StartedWith().TUI || p.StartedWith().Round { // a supervision round runs without the bridge that replays what waits
		go o.recoverTUIInputs(o.firstPromptParent, id)
	}
}

const assistantEffortEnv = "CLAUDE_CODE_EFFORT_LEVEL"

// The shell default is removed from our child. Do not change managed, project,
// profile or launcher settings; refuse a choice that cannot take effect there.
func (n *Node) fixedAssistantEffort(cwd, configPath, settings string, c assistantCompaction) string {
	var probe Probe
	if c.probe != nil {
		probe = *c.probe
	}
	layers, _ := claudeEnvLayers(probe, settings, configPath, cwd, n.home)
	for _, layer := range layers {
		if v, ok := layer[assistantEffortEnv]; ok {
			return v
		}
	}
	return ""
}

func checkFixedAssistantEffort(fixed, want string) error {
	return nodeassistant.CheckFixedAssistantEffort(fixed, want)
}

// A local launcher (proto.ManagedLauncher.Local) is registered as Claude Code, but what it runs is the computer's own
// program or script, which only a start can tell about. So a conversation on one is checked twice: the program answers
// the initialize request before the first message goes in, and a new conversation's first turn leaves its record in
// the configuration directory the node chose.

// localAnswerWait is how long a local launcher's program has to answer initialize: its script runs first (sourced
// files, version managers), so longer than an external adapter's.
var localAnswerWait = 30 * time.Second

// localFirstTurnOf is the check for a new conversation of launcher whose process was given configDir ("" for Claude
// Code's default): the directory this conversation was started in, whatever the launcher is registered with.
func (n *Node) localFirstTurnOf(ctx context.Context, launcher, configDir string) (dir, note string) {
	dir = cmp.Or(configDir, filepath.Join(n.home, ".claude"))
	return dir, i18n.T(i18n.From(ctx), "node-assistant-start.local_config_dir",
		i18n.Args{"launcher": launcher, "dir": dir})
}

// awaitLocalLauncher checks a local launcher's program answers initialize
// before the first message; see node/assistant.AwaitLocalLauncher.
func (n *Node) awaitLocalLauncher(ctx context.Context, p *nodeassistant.Process, resume bool) error {
	return p.AwaitLocalLauncher(ctx, localAnswerWait, assistantStopWait, resume, n.logger)
}

// assistantStopWait bounds the wait for a stopped process to be reaped: stop gives a shell this long before SIGKILL.
const assistantStopWait = 7 * time.Second
