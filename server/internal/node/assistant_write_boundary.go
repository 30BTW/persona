package node

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/assistant/writeboundary"
	"github.com/nwverse/persona/server/internal/assistant/writeboundary/ossandbox"
	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
)

const assistantWriteBoundaryReason = "write_boundary"

func (n *Node) writeBoundaryMain(id string) (sessionState, bool) {
	if n.state == nil || id == "" {
		return sessionState{}, false
	}
	st, _ := n.state.get(n.canonicalAssistantSession(id))
	return st, st.IsMain && st.Origin != originInbox && st.Guest == nil && !st.SegmentRetired && !n.isRemoteRuntimeSession(id)
}

func (n *Node) writeBoundaryRoots(cfg proto.AssistantWriteBoundary, cwd string) []string {
	roots := append([]string{n.assistantDirOf(".persona/assistant")}, cfg.WritableRoots...)
	if cwd != "" {
		roots = append(roots, n.memoryDir(cwd), filepath.Join(cwd, "memory"))
	}
	return roots
}

func (n *Node) mainWriteBoundary(cfg proto.AssistantLark, cwd string) writeboundary.Boundary {
	mode := cfg.WriteBoundary.Mode
	roots := n.writeBoundaryRoots(cfg.WriteBoundary, cwd)
	if n.assistantLarkInvalid() {
		mode, roots = proto.AssistantWriteEnforce, nil
	}
	return writeboundary.New(string(mode), n.home, roots)
}

func (n *Node) fileBoundaryDecision(ctx context.Context, session, cwd, tool string, raw json.RawMessage, explicitPaths []string) writeboundary.Decision {
	st, main := n.writeBoundaryMain(session)
	if !main {
		return writeboundary.Decision{}
	}
	cfg := n.assistantLark(ctx)
	if cfg.WriteBoundary.IsZero() {
		return writeboundary.Decision{}
	}
	boundary := n.mainWriteBoundary(cfg, st.Cwd)
	if explicitPaths != nil {
		return boundary.CheckPaths(cwd, explicitPaths)
	}
	return boundary.CheckTool(tool, cwd, raw)
}

// resolveWriteBoundary returns false for a decision that should flow through
// the existing permissions. A confirmation never creates an Always grant.
func (n *Node) resolveWriteBoundary(ctx context.Context, ix proto.Interaction, decision writeboundary.Decision) (proto.Resolution, bool, error) {
	if decision.Action() != writeboundary.Confirm && decision.Action() != writeboundary.Deny {
		return proto.Resolution{}, false, nil
	}
	action := "deny"
	if decision.Action() == writeboundary.Confirm {
		action = "confirm"
	}
	n.logf("assistant_write_boundary action=%s kind=%q session=%s", action, decision.Kind(), short(ix.SessionID))
	refused := proto.Resolution{Allow: proto.Bool(false), Reason: assistantWriteBoundaryReason, Message: decision.Reason()}
	mode, _ := n.modesOf(ix.SessionID)
	if decision.Action() == writeboundary.Deny || ix.ContinueApprovalID != "" || mode == proto.ModePlan {
		return refused, true, nil
	}
	ix.Kind, ix.Summary = proto.IxPermission, i18n.T(i18n.From(ctx), "node-write-boundary.confirm")
	ix.AlwaysKeys, ix.AlwaysLabel, ix.EditableText, ix.WriteOperation = nil, "", "", true
	resp, ok, err := n.ask(ctx, ix)
	if err != nil || !ok || resp.Allow == nil || !*resp.Allow {
		return refused, true, err
	}
	return proto.Resolution{Allow: proto.Bool(true)}, true, nil
}

func (n *Node) writeBoundaryBash(cfg proto.AssistantLark, session, cwd, command string) writeboundary.Decision {
	if cfg.WriteBoundary.IsZero() {
		return writeboundary.Decision{}
	}
	st, main := n.writeBoundaryMain(session)
	if !main {
		return writeboundary.Decision{}
	}
	return n.mainWriteBoundary(cfg, st.Cwd).CheckCommand(cwd, command)
}

type runtimeMainConversationKey struct{}

type runtimeWriteProfile struct {
	active     bool
	sandbox    []string
	generation int64
}

func (p runtimeWriteProfile) apply(params map[string]any, h *runtimeConn) {
	params["assistant_write_boundary"] = p.active
	if len(p.sandbox) > 0 {
		params["assistant_sandbox"] = p.sandbox
	}
	if h.supportsWriteProfiles() && p.generation > 0 {
		params["assistant_write_generation"] = p.generation
	}
}

func (h *runtimeConn) supportsWriteProfiles() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.AssistantWriteProfiles && !h.hello.Caps.RemoteAgent && h.daemon == ""
}

func (n *Node) runtimeWriteBoundary(ctx context.Context, h *runtimeConn, cwd string, main bool) (runtimeWriteProfile, error) {
	if !main {
		return runtimeWriteProfile{}, nil
	}
	n.assistantLark(ctx)
	n.mu.Lock()
	cfg, generation := n.larkCfg.WriteBoundary, n.larkWriteGeneration
	n.mu.Unlock()
	profile := runtimeWriteProfile{active: !cfg.IsZero(), generation: generation}
	if !profile.active {
		return profile, nil
	}
	if h == nil {
		return profile, errors.New("main conversation write policy requires a connected runtime")
	}
	h.mu.Lock()
	supported := h.hello.Caps.AssistantWriteBoundary
	h.mu.Unlock()
	if h.agent() != agyAgent || !h.assistantEnvironment() || !supported {
		return profile, errors.New("main conversation write boundary requires a compatible local Antigravity runtime")
	}
	var err error
	profile.sandbox, err = n.agyWriteSandbox(cfg, cwd)
	return profile, err
}

func (n *Node) agyWriteSandbox(cfg proto.AssistantWriteBoundary, cwd string) ([]string, error) {
	if !cfg.OSSandbox || cfg.IsZero() {
		return nil, nil
	}
	var engineRoots []string
	for _, dir := range n.knownAgyDirs() {
		for _, name := range []string{"brain", "conversations", "logs", "tmp"} {
			engineRoots = append(engineRoots, filepath.Join(dir, name))
		}
	}
	return n.writeSandboxPrefix(cfg, cwd, engineRoots)
}

func (n *Node) runtimeWriteProfilesConnected() bool {
	if n.runtimes == nil {
		return false
	}
	n.runtimes.mu.Lock()
	defer n.runtimes.mu.Unlock()
	for _, h := range n.runtimes.conns {
		if h.supportsWriteProfiles() && h.agent() == agyAgent && h.assistantEnvironment() {
			return true
		}
	}
	return false
}

func (n *Node) refreshRuntimeWriteProfiles(cfg proto.AssistantWriteBoundary, generation int64) {
	if n.state == nil || !n.runtimeWriteProfilesConnected() {
		return
	}
	n.state.mu.Lock()
	main := make(map[string]sessionState)
	for id, st := range n.state.Sessions {
		if st.IsMain && st.RuntimeAssistant && st.Origin != originInbox && st.Guest == nil && !st.SegmentRetired {
			main[id] = st
		}
	}
	n.state.mu.Unlock()
	for id, st := range main {
		h := n.runtimes.ownerOf(id)
		if h == nil || !h.supportsWriteProfiles() || h.agent() != agyAgent || !h.assistantEnvironment() {
			continue
		}
		policy := runtimeWriteProfile{active: !cfg.IsZero(), generation: generation}
		var err error
		policy.sandbox, err = n.agyWriteSandbox(cfg, n.runtimeAssistantCwd(id, "", st))
		params := map[string]any{"session_id": id, "assistant": true}
		policy.apply(params, h)
		if err != nil {
			params["assistant_write_blocked"] = true
			n.logf("main conversation %s: could not refresh Antigravity write sandbox: %v", short(id), err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		err = h.peer.Call(ctx, "session.modes", params, nil)
		cancel()
		if err != nil {
			n.logf("main conversation %s: Antigravity write policy refresh: %v", short(id), err)
		}
	}
}

func (n *Node) writeSandboxPrefix(cfg proto.AssistantWriteBoundary, cwd string, engineRoots []string) ([]string, error) {
	if cfg.IsZero() || !cfg.OSSandbox {
		return nil, nil
	}
	if runtime.GOOS != "darwin" && runtime.GOOS != "linux" {
		return nil, fmt.Errorf("assistant write sandbox is unavailable on %s", runtime.GOOS)
	}
	if n.assistantLarkInvalid() {
		return nil, errors.New("main conversation write policy is unavailable")
	}
	tmp := filepath.Join(cwd, ".persona-runtime-tmp")
	roots := append(n.writeBoundaryRoots(cfg, cwd), tmp)
	// Runtime-owned state paths are specific to the engine. They are never
	// passed to the application-level write allowlist.
	roots = append(roots, engineRoots...)
	canonical := writeboundary.CanonicalRoots(n.home, roots)
	if len(canonical) == 0 {
		return nil, errors.New("main conversation write sandbox has no writable directories")
	}
	for _, dir := range canonical {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return nil, fmt.Errorf("prepare main conversation write sandbox: %w", err)
		}
	}
	prefix, err := ossandbox.Prefix(n.bin, canonical)
	if err != nil {
		return nil, err
	}
	return append([]string{"/usr/bin/env", "TMPDIR=" + tmp}, prefix...), nil
}

func (n *Node) assistantWriteLaunchPolicy(ctx context.Context, execution modelExecution) proto.AssistantWriteBoundary {
	if !execution.IsMain || execution.Origin == originInbox {
		return proto.AssistantWriteBoundary{}
	}
	cfg := n.assistantLark(ctx).WriteBoundary
	if cfg.IsZero() {
		return proto.AssistantWriteBoundary{}
	}
	// Confirm, enforce and the L1 allowlist are all read by the hook on use.
	// Restart only for changes to the registered hooks or the OS profile.
	cfg.Mode = proto.AssistantWriteEnforce
	if !cfg.OSSandbox {
		cfg.WritableRoots = nil
	}
	return cfg
}

const claudeWriteMatcher = "^(Edit|Write|MultiEdit|NotebookEdit|edit_file|write_file|PowerShell)$"

func (n *Node) claudeWriteBoundarySettings(cwd, base string) (string, error) {
	settings := map[string]any{}
	if base != "" {
		var err error
		settings, err = readLauncherSettings(base, cwd, n.home)
		if err != nil {
			return "", fmt.Errorf("read main conversation settings for the write boundary: %w", err)
		}
	}
	if settings["disableAllHooks"] == true || settings["allowManagedHooksOnly"] == true {
		return "", errors.New("main conversation settings prevent the write boundary hook from running")
	}
	command := rootAssign(n.dir, shellQuote) + shellQuote(n.bin) + " hook"
	entry := map[string]any{"matcher": claudeWriteMatcher, "hooks": []any{claudeNodeHook(runtime.GOOS, n.bin, n.dir, command, 86400)}}
	settings = mergeClaudeSettings(settings, map[string]any{"hooks": map[string]any{"PreToolUse": []any{entry}}})
	out, err := marshalJSON(settings)
	if err != nil {
		return "", err
	}
	return writeModelSettings(n.dir, "assistant-write-boundary", out)
}

func (n *Node) confineClaudeStart(cfg proto.AssistantWriteBoundary, cwd string, cmd *exec.Cmd) (*exec.Cmd, error) {
	if !cfg.OSSandbox {
		return cmd, nil
	}
	config := firstNonEmpty(envValue(cmd.Env, "CLAUDE_CONFIG_DIR"), n.defaultClaudeDir())
	roots := []string{filepath.Join(config, "projects", memoryKey(cwd))}
	for _, name := range []string{"debug", "session-env", "shell-snapshots", "todos", "tasks", "plans", "telemetry"} {
		roots = append(roots, filepath.Join(config, name))
	}
	prefix, err := n.writeSandboxPrefix(cfg, cwd, roots)
	if err != nil {
		return nil, err
	}
	return wrapAssistantWriteSandbox(prefix, cmd), nil
}

func wrapAssistantWriteSandbox(prefix []string, cmd *exec.Cmd) *exec.Cmd {
	argv := append(slices.Clone(prefix), cmd.Path)
	argv = append(argv, cmd.Args[1:]...)
	wrapped := exec.Command(argv[0], argv[1:]...)
	wrapped.Dir, wrapped.Env = cmd.Dir, cmd.Env
	return wrapped
}

func (n *Node) confineCodexStart(config proto.AssistantWriteBoundary, cwd string, cmd *exec.Cmd) (*exec.Cmd, error) {
	if !config.OSSandbox {
		return cmd, nil
	}
	home := firstNonEmpty(envValue(cmd.Env, "CODEX_HOME"), n.codexHome())
	var private []string
	if home != "" {
		for _, path := range []string{"sessions", "archived_sessions", "logs", "log", "tmp", "shell_snapshots", "memories", "sqlite"} {
			private = append(private, filepath.Join(home, path))
		}
		sqlite := filepath.Join(home, "sqlite")
		cmd.Env = append(withoutEnv(cmd.Env, []string{"CODEX_SQLITE_HOME"}), "CODEX_SQLITE_HOME="+sqlite)
	}
	prefix, err := n.writeSandboxPrefix(config, cwd, private)
	if err != nil {
		return nil, err
	}
	return wrapAssistantWriteSandbox(prefix, cmd), nil
}

func codexBoundaryPolicy(roots []string) map[string]any {
	return map[string]any{"type": "workspaceWrite", "writableRoots": roots, "networkAccess": true,
		"excludeTmpdirEnvVar": true, "excludeSlashTmp": true}
}

func (n *Node) codexBoundaryRoots(ctx context.Context, isMain bool, cwd string) ([]string, error) {
	if !isMain {
		return nil, nil
	}
	cfg := n.assistantLark(ctx).WriteBoundary
	if cfg.IsZero() || !cfg.OSSandbox {
		return nil, nil
	}
	if n.assistantLarkInvalid() {
		return nil, errors.New("main conversation write policy is unavailable")
	}
	roots := writeboundary.CanonicalRoots(n.home, n.writeBoundaryRoots(cfg, cwd))
	realCwd, err := filepath.EvalSymlinks(cwd)
	if err != nil || !slices.ContainsFunc(roots, func(root string) bool {
		return realCwd == root || strings.HasPrefix(realCwd, root+string(filepath.Separator))
	}) {
		// Codex always adds its turn CWD in workspace-write; fail closed if
		// an external launcher would implicitly grant another directory.
		return nil, errors.New("main conversation must start from a writable assistant directory")
	}
	return roots, checkCodexSandboxRootLinks(ctx, roots)
}
