package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/proto"
)

// Translate only settings that can be preserved on the server that will own the
// thread. For example, a profile or a provider wrapper can change its identity.
func codexStartParams(argv []string, cwd string, e modelExecution) (params map[string]any, endpoint string) {
	argv = withoutCodexDefaultModel(argv)
	if e.Model == "default" {
		e.Model = ""
	}
	if len(argv) == 0 || filepath.Base(argv[0]) != "codex" {
		return nil, ""
	}
	params = map[string]any{"cwd": cwd}
	var addDirs []string
	config := make(map[string]any)
	var roMask uint8
	for i := 1; i < len(argv); i++ {
		flag, value, inline := strings.Cut(argv[i], "=")
		switch flag {
		case "--no-alt-screen":
			continue
		case "--dangerously-bypass-approvals-and-sandbox", "--yolo":
			params["sandbox"], params["approvalPolicy"] = "danger-full-access", "never"
		case "--model", "-m", "--sandbox", "-s", "--ask-for-approval", "-a", "--remote", "--add-dir", "-c", "--config":
			if !inline {
				i++
				if i == len(argv) {
					return nil, ""
				}
				value = argv[i]
			}
			switch flag {
			case "--model", "-m":
				params["model"] = value
			case "--sandbox", "-s":
				params["sandbox"] = value
			case "--ask-for-approval", "-a":
				params["approvalPolicy"] = value
			case "--remote":
				endpoint = value
			case "--add-dir":
				if !filepath.IsAbs(value) {
					return nil, ""
				}
				addDirs = append(addDirs, value)
			case "-c", "--config":
				if bit := codexReadOnlyNetworkConfigBit(value); bit != 0 {
					if err := setSourceOverride(config, value); err != nil {
						return nil, ""
					}
					roMask |= bit
					continue
				}
				key, _, _ := strings.Cut(value, "=")
				if strings.TrimSpace(key) != "developer_instructions" {
					return nil, ""
				}
				override := map[string]any{}
				if err := setSourceOverride(override, value); err != nil {
					return nil, ""
				}
				instructions, ok := override["developer_instructions"].(string)
				if !ok {
					return nil, ""
				}
				params["developerInstructions"] = instructions
			}
		default:
			return nil, ""
		}
	}
	if roMask != 0 {
		// Only forward a complete, intact read-only networked permissions profile,
		// and never alongside an explicit --sandbox flag (which overrides default_permissions).
		if roMask != codexReadOnlyNetworkConfigAllBits || params["sandbox"] != nil {
			return nil, ""
		}
	}
	if len(addDirs) != 0 {
		if endpoint != "" || !filepath.IsAbs(cwd) {
			return nil, ""
		}
		// This replaces the runtime workspace roots. Include cwd and let Codex
		// apply its configured sandbox settings, including its own write roots.
		params["runtimeWorkspaceRoots"] = append([]string{cwd}, addDirs...)
	}
	if e.Model != "" {
		params["model"] = e.Model
	}
	if e.ServiceTier != "" {
		params["serviceTier"] = e.ServiceTier
	}
	if e.Effort != "" {
		config["model_reasoning_effort"] = e.Effort
	}
	if len(config) != 0 {
		params["config"] = config
	}
	return params, endpoint
}

func shouldPrepareCodexThread(argv []string, cwd string, runs modelExecution, dedicatedInstructions bool) bool {
	if runs.Model != "" && runs.Model != "default" || runs.Effort != "" || runs.ServiceTier != "" || dedicatedInstructions {
		return true
	}
	params, _ := codexStartParams(argv, cwd, runs)
	for _, key := range []string{"model", "sandbox", "approvalPolicy", "developerInstructions", "config"} {
		if _, ok := params[key]; ok {
			return true
		}
	}
	return false
}

func codexStartPreservesWriteAccess(params map[string]any, sandbox json.RawMessage) bool {
	roots, _ := params["runtimeWorkspaceRoots"].([]string)
	mode, explicit := params["sandbox"].(string)
	readOnlyConfig := codexStartHasReadOnlyNetworkConfig(params)
	if len(roots) == 0 && !explicit && !readOnlyConfig {
		return true
	}
	var policy struct {
		Type          string   `json:"type"`
		WritableRoots []string `json:"writableRoots"`
	}
	if err := json.Unmarshal(sandbox, &policy); err != nil {
		return false
	}
	switch policy.Type {
	case "readOnly":
		return (mode == "read-only" || readOnlyConfig) && len(roots) == 0
	case "dangerFullAccess":
		return !readOnlyConfig && (!explicit || mode == "danger-full-access")
	case "workspaceWrite":
		if readOnlyConfig || (explicit && mode != "workspace-write") {
			return false
		}
		if len(roots) == 0 {
			return true
		}
		for _, dir := range roots[1:] {
			if sameDir(dir, roots[0]) { // workspace-write always includes cwd
				continue
			}
			if !slices.ContainsFunc(policy.WritableRoots, func(root string) bool {
				return filepath.IsAbs(root) && sameDir(root, dir)
			}) {
				return false
			}
		}
		return true
	default:
		return false
	}
}

func (n *Node) readyStartRemote(home, endpoint string) *codexRemote {
	n.codices.mu.Lock()
	var remote *codexRemote
	for _, c := range n.codices.remotes {
		if c.spec.Home == home && c.spec.Endpoint == endpoint {
			remote = c
			break
		}
	}
	n.codices.mu.Unlock()
	if remote != nil {
		remote.mu.Lock()
		defer remote.mu.Unlock()
		if remote.ready {
			return remote
		}
	}
	return nil
}

func codexDaemonNeedsStart(ctx context.Context, socket string) bool {
	path, err := codexSocketPath(socket)
	if err != nil {
		return errors.Is(err, os.ErrNotExist) // the recognized Codex alias has lost its target
	}
	if _, err := os.Lstat(path); err != nil {
		return errors.Is(err, os.ErrNotExist)
	}
	if err := privateSocket(path); err != nil {
		return false
	}
	conn, err := (&net.Dialer{Timeout: time.Second}).DialContext(ctx, "unix", path)
	if err != nil {
		// Only try Codex's serialized start on a refused connection. It handles a stale socket
		// itself or waits for an already-starting daemon; never remove the socket or restart it here.
		return codexSocketRefused(err)
	}
	conn.Close()
	return false
}

func (n *Node) startEffortRemote(ctx context.Context, home, endpoint, exe string, pane []string) *codexRemote {
	home = canonicalCodexHome(home, n.home)
	if home == "" {
		return nil
	}
	socket := filepath.Join(home, "app-server-control", "app-server-control.sock")
	local := endpoint == "" || endpoint == "unix://" || endpoint == "unix://"+socket
	if local {
		endpoint = "unix://" + socket
	}
	if c := n.readyStartRemote(home, endpoint); c != nil {
		return c
	}
	cfg := n.codexInventory()
	if !local || n.sessionScope != nil || cfg.Discovery != nil && !*cfg.Discovery {
		return nil
	}
	if codexDaemonNeedsStart(ctx, socket) {
		daemonDir := n.codexDaemonDir()
		if daemonDir == "" {
			return nil
		}
		cmd := exec.CommandContext(ctx, exe, "app-server", "daemon", "start")
		var daemonExtraEnv []string
		if runtime.GOOS != "windows" {
			// Load the launcher's shell environment, then restore the selected Codex home and the
			// 1Password CLI guard after interactive rc files run.
			shell := codexStartShellProgram()
			script := `builtin cd -- "$1" || exit; shift; ` + codexShellRestoreEnv + opGuardShellRestorePathSnippet + `exec "$1" app-server daemon start`
			restore := []string{"CODEX_HOME=" + home}
			if opGuardActive(n.dir) {
				restore = append(restore, opGuardEnvList(n.dir)...)
				restore = append(restore, opGuardBinCarrierEnv+"="+opGuardBinDir(n.dir))
			}
			carriers, extraEnv := codexShellEnvCarriers(restore)
			daemonExtraEnv = extraEnv
			args := append([]string{shellFlag(shell), script, "persona-codex-daemon", daemonDir}, carriers...)
			args = append(args, exe)
			cmd = exec.CommandContext(ctx, shell, args...)
		}
		cmd.Dir = daemonDir
		env := append(append(cmd.Environ(), pane...), codexStartMarker, "CODEX_HOME="+home)
		env = withOpGuardEnv(env, n.dir)
		cmd.Env = append(env, daemonExtraEnv...)
		cmd.WaitDelay = time.Second
		if err := cmd.Run(); err != nil {
			return nil
		}
	}
	if _, _, err := validateCodexEndpoint(endpoint); err != nil {
		return nil
	}
	n.discoverCodex()
	// The node's regular inventory loop owns this connection beyond the start.
	for ctx.Err() == nil {
		if c := n.readyStartRemote(home, endpoint); c != nil {
			return c
		}
		sleepCtx(ctx, 100*time.Millisecond)
	}
	return nil
}

type codexPreparedThread struct {
	server      *codexRemote
	raw, public string
	path        string
}

func (t *codexPreparedThread) attachArgs(argv []string) []string {
	args := []string{argv[0], "--remote", t.server.spec.Endpoint}
	if slices.Contains(argv, "--no-alt-screen") {
		args = append(args, "--no-alt-screen")
	}
	return append(args, "resume", t.raw)
}

func (t *codexPreparedThread) discard() {
	c := t.server
	c.mu.Lock()
	if c.discardedStarts == nil {
		c.discardedStarts = map[string]time.Time{}
	}
	c.discardedStarts[t.raw] = time.Now()
	delete(c.threads, t.raw)
	c.mu.Unlock()
	r := c.n.codices
	r.mu.Lock()
	delete(r.threads, codexSourceID(c.spec.Home, t.raw, r.config.LegacyHome))
	r.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	params := map[string]any{"threadId": t.raw}
	_ = c.wire.call(ctx, "thread/unsubscribe", params, nil)
	// A history read can leave an empty rollout. Use Codex's reversible archive
	// operation so that the abandoned start is also removed from active history.
	if codexRolloutExists(t.path) {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if err := c.wire.call(ctx, "thread/archive", params, nil); err != nil {
			c.n.logf("codex %s: archive unused thread: %v", t.raw, err)
		}
	}
	c.n.notifyCodex()
}

func codexRolloutExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.Mode().IsRegular() && info.Size() > 0
}

// A nil thread and nil error allow terminal fallback. An ambiguous creation error
// stops the start: retrying could create a second conversation.
func (n *Node) prepareCodexEffort(ctx context.Context, launch host.Launcher, argv []string, cwd string, e modelExecution) (*codexPreparedThread, error) {
	if n.codices == nil {
		return nil, nil
	}
	params, endpoint := codexStartParams(argv, cwd, e)
	if params == nil {
		return nil, nil
	}
	if owner, ok := launch.(interface{ Kind() string }); ok && owner.Kind() == host.Orca && endpoint == "" {
		return nil, nil
	}
	pane := codexPaneEnv(launch)
	exe, home, _ := n.codexStartCLI(ctx, argv, pane, nil, cwd)
	if exe == "" || !sameDir(home, n.codexHome()) {
		return nil, nil
	}
	// Process-specific attribution headers depend on environment bindings that a
	// shared daemon cannot inherit. Preserve that launcher's native configuration.
	if sourced, _ := codexModelSource(argv, append(os.Environ(), modelSourceEnvironment(e.Source, n.bin)...), cwd, n.home); len(sourced) != len(argv) {
		return nil, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	c := n.startEffortRemote(ctx, home, endpoint, exe, pane)
	if c == nil {
		return nil, nil
	}
	// The app-server accepts even efforts outside its model catalog in thread/start
	// and settings/update. Validate the selected model when the catalog knows it.
	var models map[string]codexModelEfforts
	if e.Effort != "" {
		models = c.startEffortModels(ctx)
		if model, _ := params["model"].(string); model != "" {
			if err := checkCodexStartEffort(models, model, e.Effort); err != nil {
				return nil, err
			}
		}
	}
	var reply struct {
		Thread      remoteThreadData
		ServiceTier json.RawMessage `json:"serviceTier"`
		Model       string
		Effort      string          `json:"reasoningEffort"`
		Sandbox     json.RawMessage `json:"sandbox"`

		ApprovalPolicy json.RawMessage `json:"approvalPolicy"`
	}
	err := c.wire.call(ctx, "thread/start", params, &reply)
	var re *codexError
	if errors.As(err, &re) && re.Code == -32601 {
		return nil, nil // the server has no thread/start method
	}
	if err != nil {
		return nil, err
	}
	if !validID(reply.Thread.ID) {
		return nil, errors.New("Codex thread/start returned no valid thread ID")
	}
	t := &codexPreparedThread{server: c, raw: reply.Thread.ID, path: reply.Thread.Path}
	keep := false
	defer func() {
		if !keep {
			t.discard()
		}
	}()
	if e.Effort != "" {
		if err := checkCodexStartEffort(models, reply.Model, e.Effort); err != nil {
			return nil, err
		}
	}
	if reply.Thread.Ephemeral {
		return nil, errors.New("Codex app-server created an ephemeral thread that cannot be resumed")
	}
	// Check effective permissions before resuming so terminal fallback can preserve the flags.
	if wantApproval, explicit := params["approvalPolicy"].(string); !codexStartPreservesWriteAccess(params, reply.Sandbox) ||
		explicit && compactJSON(reply.ApprovalPolicy) != string(rawJSON(wantApproval)) {
		return nil, nil
	}
	tier := codexServiceTier(reply.ServiceTier)
	if e.ServiceTier != "" && e.ServiceTier != tier {
		return nil, nil
	}
	needsSettingsMaterialize := false
	if reply.Thread.Path != "" && !codexRolloutExists(reply.Thread.Path) {
		// Codex 0.169+ defers the rollout until the first turn. A full read of a
		// paginated thread writes its initial history before listing turns. On
		// 0.169.1+ that listing returns -32601 (list_turns is not supported yet)
		// until settings are written to the materialized thread. Confirm the file
		// before applying settings.
		if reply.Thread.HistoryMode == "paginated" {
			err := c.wire.call(ctx, "thread/read", map[string]any{"threadId": t.raw, "includeTurns": true}, nil)
			var readErr *codexError
			if err != nil {
				if errors.As(err, &readErr) && readErr.Code == -32601 && strings.Contains(readErr.Message, "list_turns") {
					needsSettingsMaterialize = true
				} else {
					return nil, err
				}
			}
		}
		if !codexRolloutExists(reply.Thread.Path) {
			if endpoint != "" {
				return nil, errors.New("Codex app-server did not persist the new thread for resume")
			}
			return nil, nil
		}
	}
	effort := reply.Effort
	if e.Effort != "" {
		err = c.wire.call(ctx, "thread/settings/update", map[string]any{"threadId": t.raw, "effort": e.Effort}, nil)
		switch {
		case errors.As(err, &re) && re.Code == -32601:
			// Older servers can confirm the start configuration in the creation reply,
			// unless paginated bootstrap still requires a settings event before resume.
			if needsSettingsMaterialize {
				return nil, nil
			}
		case err == nil || (errors.As(err, &re) && re.Code == -32602):
			// An acknowledgement has no settings. Read the live thread before opening
			// the pane, including after a rejection that may have partially applied.
			var read struct {
				Thread remoteThreadData
			}
			if err := c.wire.call(ctx, "thread/read", map[string]any{"threadId": t.raw, "includeTurns": false}, &read); err != nil || read.Thread.ID != t.raw {
				return nil, nil
			}
			effort = read.Thread.Effort
		default:
			return nil, nil
		}
		if effort != e.Effort {
			return nil, nil
		}
	} else if needsSettingsMaterialize {
		// When starting without an explicit effort on a paginated thread whose
		// materialization hit -32601 (list_turns), TUI bootstrap thread/resume also
		// fails with -32601 until a non-empty thread/settings/update writes a
		// thread_settings_applied event. Re-apply the thread's active model (or
		// effort) without overriding configured defaults.
		update := map[string]any{"threadId": t.raw}
		switch {
		case reply.Model != "":
			update["model"] = reply.Model
		case reply.Effort != "":
			update["effort"] = reply.Effort
		default:
			return nil, nil
		}
		if err := c.wire.call(ctx, "thread/settings/update", update, nil); err != nil {
			return nil, nil
		}
	}
	threadPath := stripWinExtendedPath(reply.Thread.Path)
	t.public = n.registerCodex(c.spec.Home, t.raw, threadPath)
	if t.public == "" || n.codexBlocked(t.public) {
		return nil, nil
	}
	c.mu.Lock()
	thread := c.threads[t.raw]
	thread.id, thread.publicID, thread.cwd, thread.path = t.raw, t.public, cwd, threadPath
	thread.model, thread.effort, thread.joined, thread.status = reply.Model, effort, true, proto.StatusDone
	thread.serviceTier = tier
	thread.created = time.Now()
	thread.revision++
	if thread.files == nil {
		thread.files = map[string][]string{}
	}
	c.threads[t.raw] = thread
	c.mu.Unlock()
	keep = true
	return t, nil
}

func (c *codexRemote) startEffortModels(ctx context.Context) map[string]codexModelEfforts {
	c.mu.Lock()
	models := c.models
	c.mu.Unlock()
	if models == nil {
		// The connection's asynchronous model/list may still be in flight.
		ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
		defer cancel()
		models, _ = readCodexModels(ctx, c.wire.call)
	}
	return models
}

func checkCodexStartEffort(models map[string]codexModelEfforts, model, effort string) error {
	if m, ok := models[model]; ok && !slices.Contains(m.levels, effort) {
		return fmt.Errorf("Codex model %q does not support effort %q (available: %s)", model, effort, strings.Join(m.levels, ", "))
	}
	return nil
}
