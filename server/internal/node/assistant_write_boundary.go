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

	"github.com/nwverse/persona/server/internal/i18n"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
	"github.com/nwverse/persona/server/internal/writeboundary/ossandbox"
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

// mainWriteBoundaryKnown is the main conversation's boundary for a policy read together with whether it is current
// (assistantLarkKnown): one that is not (invalidated, or kept from an earlier connection) enforces with no writable
// roots, decided from that same read rather than a later look at the invalidation flag.
func (n *Node) mainWriteBoundaryKnown(cfg proto.AssistantLark, cwd string, known bool) writeboundary.Boundary {
	if !known {
		return writeboundary.New(string(proto.AssistantWriteEnforce), n.home, nil)
	}
	return writeboundary.New(string(cfg.WriteBoundary.Mode), n.home, n.writeBoundaryRoots(cfg.WriteBoundary, cwd))
}

// protectedHook: the hook handled on ctx says its conversation was started with the main conversation's write boundary
// (nodeclient.Request.WriteBoundary, from PERSONA_MAIN_WRITE_BOUNDARY), or ctx carries a Codex process's word for it
// (withWriteBoundaryVouched). It only ever makes a check stricter.
func protectedHook(ctx context.Context) bool {
	if vouched, _ := ctx.Value(writeBoundaryVouchedKey{}).(bool); vouched {
		return true
	}
	hc := hookCallOf(ctx)
	return hc != nil && hc.sent.WriteBoundary
}

type writeBoundaryVouchedKey struct{}

// withWriteBoundaryVouched marks a check made for a Codex process started with the write boundary
// (assistantProc.writeLaunchPolicy): its conversation is checked as the main one, the way protectedHook says for
// Claude's hook, even while the node's state or policy cannot say so.
func withWriteBoundaryVouched(ctx context.Context) context.Context {
	return context.WithValue(ctx, writeBoundaryVouchedKey{}, true)
}

// codexBoundaryApplies says a main Codex process runs under the write boundary: the node's policy has it on, or the
// process was started with it (launched) and the node has no policy to say it is off now.
func (n *Node) codexBoundaryApplies(ctx context.Context, launched proto.AssistantWriteBoundary) bool {
	cfg, known := n.assistantLarkKnown(ctx)
	return !cfg.WriteBoundary.IsZero() || (!known && !launched.IsZero())
}

// writeBoundaryTarget: session is a conversation the write boundary applies to, and its own directory (its memory is
// writable under it): the main conversation by this node's session state, or one the hook on ctx vouches for while
// that state does not say so (not loaded, or the main mark lost when this node adopted the conversation). A vouched
// conversation with no directory on record gets none, so only the assistant directory and the configured roots are
// writable for it. vouched says only the hook says so: the boundary may then refuse, never let through (tighten).
func (n *Node) writeBoundaryTarget(ctx context.Context, session string) (cwd string, vouched, ok bool) {
	st, main := n.writeBoundaryMain(session)
	if main {
		return st.Cwd, false, true
	}
	if protectedHook(ctx) {
		return st.Cwd, true, true
	}
	return "", false, false
}

// tighten is d for a conversation only its hook vouches for: an explicit allow becomes no decision (the usual
// permissions), so the hook's word can only make a check stricter.
func tighten(d writeboundary.Decision, vouched bool) writeboundary.Decision {
	if vouched && d.Action() == writeboundary.Allow {
		return writeboundary.Decision{}
	}
	return d
}

// unknownPolicyBoundary is the boundary a protected conversation gets while the node has no policy to go by
// (assistantLarkKnown false and none kept): enforce with no writable roots, as for an invalidated policy, so a
// read-only command still passes. check runs it; a refusal says the operation cannot be verified now.
func (n *Node) unknownPolicyBoundary(ctx context.Context, check func(writeboundary.Boundary) writeboundary.Decision) writeboundary.Decision {
	d := check(writeboundary.New(string(proto.AssistantWriteEnforce), n.home, nil))
	if d.Action() == writeboundary.Confirm || d.Action() == writeboundary.Deny {
		return d.AsDenied().WithReason(unknownPolicyReason(ctx))
	}
	return d
}

func (n *Node) fileBoundaryDecision(ctx context.Context, session, cwd, tool string, raw json.RawMessage, explicitPaths []string) writeboundary.Decision {
	convCwd, vouched, ok := n.writeBoundaryTarget(ctx, session)
	if !ok {
		return writeboundary.Decision{}
	}
	cfg, known := n.assistantLarkKnown(ctx)
	// No current policy, and one held (invalidated, kept, or taken from the record) or a hook that says the
	// conversation was started with the boundary: its writes are refused as unverifiable.
	if !known && (!cfg.WriteBoundary.IsZero() || protectedHook(ctx)) {
		return tighten(n.unknownPolicyBoundary(ctx, func(b writeboundary.Boundary) writeboundary.Decision {
			if explicitPaths != nil {
				return b.CheckPaths(cwd, explicitPaths)
			}
			return b.CheckTool(tool, cwd, raw)
		}), vouched)
	}
	if cfg.WriteBoundary.IsZero() {
		return writeboundary.Decision{}
	}
	boundary := n.mainWriteBoundaryKnown(cfg, convCwd, known)
	if explicitPaths != nil {
		return tighten(boundary.CheckPaths(cwd, explicitPaths), vouched)
	}
	return tighten(boundary.CheckTool(tool, cwd, raw), vouched)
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

// writeBoundaryBash is the boundary's decision on a shell command; known says cfg is a fetched, current policy
// (assistantLarkKnown).
func (n *Node) writeBoundaryBash(ctx context.Context, cfg proto.AssistantLark, known bool, session, cwd, command string) writeboundary.Decision {
	convCwd, vouched, ok := n.writeBoundaryTarget(ctx, session)
	if !ok {
		return writeboundary.Decision{}
	}
	if !known && (!cfg.WriteBoundary.IsZero() || protectedHook(ctx)) { // as fileBoundaryDecision
		return tighten(n.unknownPolicyBoundary(ctx, func(b writeboundary.Boundary) writeboundary.Decision { return b.CheckCommand(cwd, command) }), vouched)
	}
	if cfg.WriteBoundary.IsZero() {
		return writeboundary.Decision{}
	}
	return tighten(n.mainWriteBoundaryKnown(cfg, convCwd, known).CheckCommand(cwd, command), vouched)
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
	policy, _ := n.assistantWriteLaunchPolicyKnown(ctx, execution)
	return policy
}

// assistantWriteLaunchPolicyKnown is assistantWriteLaunchPolicy, and whether it comes from a fetched, current policy
// (assistantLarkKnown): an empty one that does not is "no policy to go by", not "the boundary is off".
func (n *Node) assistantWriteLaunchPolicyKnown(ctx context.Context, execution modelExecution) (proto.AssistantWriteBoundary, bool) {
	policy, known, _ := n.assistantWriteLaunchPolicyCurrent(ctx, execution)
	return policy, known
}

// assistantWriteLaunchPolicyCurrent is assistantWriteLaunchPolicyKnown, and whether the node's policy is current
// (assistantLarkKnown), from the same read: a non-empty one that is not (invalidated, handed over from an earlier
// connection, or taken from the record, write_boundary_seed.go) counts as the policy, but no process is started or
// kept with less OS confinement than it had because of it (sandboxKeptWhileUnverified).
func (n *Node) assistantWriteLaunchPolicyCurrent(ctx context.Context, execution modelExecution) (policy proto.AssistantWriteBoundary, known, current bool) {
	if !execution.IsMain || execution.Origin == originInbox {
		return proto.AssistantWriteBoundary{}, true, true
	}
	lark, current := n.assistantLarkKnown(ctx)
	cfg := lark.WriteBoundary
	if cfg.IsZero() {
		return proto.AssistantWriteBoundary{}, current, current
	}
	// Confirm, enforce and the L1 allowlist are all read by the hook on use.
	// Restart only for changes to the registered hooks or the OS profile.
	cfg.Mode = proto.AssistantWriteEnforce
	if !cfg.OSSandbox {
		cfg.WritableRoots = nil
	}
	return cfg, true, current
}

// sandboxKeptWhileUnverified says own, the boundary a process was started with, goes first over held, a policy the
// node holds but cannot verify: held would drop the OS sandbox own has.
func sandboxKeptWhileUnverified(own, held proto.AssistantWriteBoundary) bool {
	return own.OSSandbox && !held.OSSandbox
}

// keptWriteLaunchPolicy records in kept, and returns, the boundary p was started with when p is a conversation's Claude
// or Codex process that is taken out or has exited, however it ends (takeAssistantLocked, detachReaped, and the resident keeper
// between two connections): a replacement started while the node has no policy to go by starts with it
// (launchWritePolicy), so no restart drops the boundary. Another agent's process, a spare or a process started without
// the boundary leaves kept as it is.
func keptWriteLaunchPolicy(kept map[string]proto.AssistantWriteBoundary, p *assistantProc) map[string]proto.AssistantWriteBoundary {
	if p == nil || p.id == "" || (p.agent != "claude" && p.agent != "codex") || p.writeLaunchPolicy.IsZero() {
		return kept
	}
	if kept == nil {
		kept = map[string]proto.AssistantWriteBoundary{}
	}
	kept[p.id] = p.writeLaunchPolicy
	return kept
}

// mergeWriteLaunchKept adds what from keeps that into does not have yet, and returns into.
func mergeWriteLaunchKept(into, from map[string]proto.AssistantWriteBoundary) map[string]proto.AssistantWriteBoundary {
	for id, policy := range from {
		if _, ok := into[id]; ok {
			continue
		}
		if into == nil {
			into = map[string]proto.AssistantWriteBoundary{}
		}
		into[id] = policy
	}
	return into
}

// launchWritePolicy is the write boundary a new process of conversation id starts with: the policy's when the node has
// one to go by (and what was kept for id is then forgotten once that policy is current), else the one its previous
// Claude or Codex process was started with, kept until a main start with a current policy; empty when neither says so.
// A policy that cannot be verified does not take away the OS sandbox the previous process had. A start that is not the
// main conversation's own takes no boundary and leaves what is kept for the conversation's next main start.
func (n *Node) launchWritePolicy(ctx context.Context, id string, execution modelExecution) proto.AssistantWriteBoundary {
	if !execution.IsMain || execution.Origin == originInbox {
		return proto.AssistantWriteBoundary{}
	}
	policy, known, current := n.assistantWriteLaunchPolicyCurrent(ctx, execution)
	launch := func() proto.AssistantWriteBoundary {
		n.mu.Lock()
		defer n.mu.Unlock()
		if kept, ok := n.writeLaunchKept[id]; ok && !current && sandboxKeptWhileUnverified(kept, policy) {
			return kept // a policy that cannot be verified does not drop the OS sandbox the predecessor had
		}
		if known {
			if _, ok := n.writeLaunchKept[id]; ok && current {
				if policy.IsZero() {
					delete(n.writeLaunchKept, id) // the boundary is off
				} else {
					n.writeLaunchKept[id] = policy // still the protected main one, kept should this start fail
				}
			}
			return policy
		}
		return n.writeLaunchKept[id]
	}()
	return launch
}

// hasWriteLaunchKept reports whether a write boundary is kept for a replacement of conversation id's Claude or Codex process.
func (n *Node) hasWriteLaunchKept(id string) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	_, ok := n.writeLaunchKept[id]
	return ok
}

// currentWritePolicy is the node's boundary policy, its generation (larkWriteGeneration, which every change of it
// moves on), and whether it was fetched and is current (assistantLarkKnown): what a hook decided under a policy is
// relied on later only while that policy, at that generation, is still current.
func (n *Node) currentWritePolicy(ctx context.Context) (proto.AssistantWriteBoundary, int64, bool) {
	cfg, known := n.assistantLarkKnown(ctx)
	return cfg.WriteBoundary, n.writePolicyGeneration(), known
}

func (n *Node) writePolicyGeneration() int64 {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.larkWriteGeneration
}

// forgetWriteLaunchKept drops what is kept for a replacement of conversation id's Claude or Codex process, in memory
// and in the record of protected starts.
func (n *Node) forgetWriteLaunchKept(id string) {
	n.mu.Lock()
	delete(n.writeLaunchKept, id)
	n.mu.Unlock()
	n.noteWriteBoundaryStart(id, proto.AssistantWriteBoundary{})
}

// unknownPolicyReason is why a protected conversation's write is refused while the node has no policy to go by.
func unknownPolicyReason(ctx context.Context) string {
	return i18n.T(i18n.From(ctx), "node-write-boundary.policy_unknown")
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

func (n *Node) codexBoundaryRoots(ctx context.Context, isMain bool, cwd string, launched proto.AssistantWriteBoundary) ([]string, error) {
	if !isMain {
		return nil, nil
	}
	lark, known := n.assistantLarkKnown(ctx)
	cfg := lark.WriteBoundary
	fromLaunch := false
	if !known && launched.OSSandbox && !cfg.OSSandbox {
		// Started confined, with no policy to go by or one that cannot be verified and lacks the OS sandbox: the
		// directories it was started with, which its OS sandbox already allows no more than. Its hook refuses writes
		// until the policy arrives; reads go on.
		cfg, fromLaunch = launched, true
	}
	if cfg.IsZero() || !cfg.OSSandbox {
		return nil, nil
	}
	if !fromLaunch && n.assistantLarkInvalid() {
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

// writeBoundaryBashOnly answers a Bash call of a conversation that only its hook says was started with the write
// boundary (the node does not know it as the assistant's): the boundary's refusal or confirmation alone, without the
// assistant's command gate, whose own allows and cards are for the assistant's conversations. A command the boundary
// lets through gets no answer, so the flag can only make the call stricter.
func (n *Node) writeBoundaryBashOnly(ctx context.Context, in hookInput, ix proto.Interaction) (any, error) {
	var a struct {
		Command string `json:"command"`
	}
	if json.Unmarshal(in.ToolInput, &a) != nil || a.Command == "" {
		return nil, nil
	}
	cfg, known := n.assistantLarkKnown(ctx)
	decision := n.writeBoundaryBash(ctx, cfg, known, in.SessionID, in.Cwd, a.Command)
	res, handled, err := n.resolveWriteBoundary(ctx, ix, decision)
	if !handled {
		return nil, err
	}
	if res.Allow != nil && *res.Allow && in.PermissionMode != proto.ModePlan {
		return preToolDecision("allow", ""), nil // what the user approved
	}
	return preToolDecision("deny", res.Message), nil
}
