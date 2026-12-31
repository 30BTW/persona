package node

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os/exec"
	"path/filepath"
	"runtime"
	"time"

	"github.com/nwverse/persona/server/internal/i18n"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/localext"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/node/sessionexec/record"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

const assistantWriteBoundaryReason = "write_boundary" // the reason code on every refusal of the write boundary

func (n *Node) writeBoundaryMain(id string) (record.View, bool) {
	if n.state == nil || id == "" {
		return record.View{}, false
	}
	st, _ := n.state.Get(n.canonicalAssistantSession(id))
	return st, st.IsMain() && st.Origin() != originInbox && st.Guest() == nil && !st.SegmentRetired() && !n.isRemoteRuntimeSession(id)
}

func (n *Node) writeBoundaryRoots(cfg proto.AssistantWriteBoundary, cwd string) []string {
	roots := append([]string{n.assistantDirOf(".persona/assistant")}, cfg.WritableRoots...)
	if cwd != "" {
		roots = append(roots, n.memoryOwner().Dir(cwd), filepath.Join(cwd, "memory"))
	}
	return roots
}

func (n *Node) codexBoundaryApplies(ctx context.Context, launched proto.AssistantWriteBoundary) bool {
	cfg, known := n.assistantLarkKnown(ctx)
	return !cfg.WriteBoundary.IsZero() || (!known && !launched.IsZero())
}

// writeBoundaryConfinementKey is what the process or runtime that runs session is confined to.
func (n *Node) writeBoundaryConfinementKey(ctx context.Context, session, convCwd string) string {
	var p *nodeassistant.Process
	if c, _ := ctx.Value(codexApprovalOwner{}).(*nodeassistant.CodexConn); c != nil {
		p = c.Process()
	}
	if p == nil {
		p = n.localSessionProc(session)
	}
	if p != nil {
		started := p.StartedWith() // the caller's roots are a list of its own
		policy := started.WritePolicy
		return writeboundary.ConfinementKey(n.home, !policy.IsZero(), policy.OSSandbox, n.writeBoundaryRoots(policy, cmp.Or(started.Cwd, convCwd)))
	}
	if h := n.runtimes.ownerOf(session); h != nil {
		return writeboundary.LoadConfinement(&h.writeSandboxed, session)
	}
	return ""
}

// fileBoundaryDecision holds the main conversation to the boundary, and one that only a protected hook vouches for.
func (n *Node) fileBoundaryDecision(ctx context.Context, session, cwd, tool string, raw json.RawMessage, explicitPaths []string) writeboundary.Decision {
	st, main := n.writeBoundaryMain(session)
	convCwd, protected := st.Cwd(), hooks.ProtectedOrVouched(ctx)
	if !main && !protected {
		return writeboundary.Decision{}
	}
	return n.policySnapshot(ctx).CheckWithOSConfinement(protected, !main, n.writeBoundaryConfinementKey(ctx, session, convCwd), n.home, func(b proto.AssistantWriteBoundary) []string {
		return n.writeBoundaryRoots(b, convCwd)
	}, unknownPolicyReason(ctx), func(b writeboundary.Boundary) writeboundary.Decision {
		if explicitPaths != nil {
			return b.CheckPaths(cwd, explicitPaths)
		}
		return b.CheckTool(tool, cwd, raw)
	})
}

// hookWriteBoundary is zero when the write boundary has no say. A card that could not be asked is a refusal with the error.
func (n *Node) hookWriteBoundary(ctx context.Context, in hookInput, ix proto.Interaction, raw json.RawMessage) (hooks.Decision, error) {
	d := n.fileBoundaryDecision(ctx, string(in.SessionID), in.Cwd, in.ToolName, raw, nil)
	if res, handled, err := n.resolveWriteBoundary(ctx, ix, d); handled || err != nil {
		if res.Allow != nil && *res.Allow && in.PermissionMode != proto.ModePlan {
			return hooks.Allow(""), nil
		}
		return hooks.Deny(res.Message), err
	}
	if d.Action() == writeboundary.Allow && in.PermissionMode != proto.ModePlan {
		return hooks.Allow(""), nil
	}
	return hooks.Decision{}, nil
}

// resolveWriteBoundary turns a Confirm or Deny into an answer, asking the owner unless the mode or a continuation already
// forces it.
func (n *Node) resolveWriteBoundary(ctx context.Context, ix proto.Interaction, decision writeboundary.Decision) (proto.Resolution, bool, error) {
	action := "deny"
	switch decision.Action() {
	case writeboundary.Confirm:
		action = "confirm"
	case writeboundary.Deny:
	default:
		return proto.Resolution{}, false, nil
	}
	n.logf("assistant_write_boundary action=%s kind=%q session=%s", action, decision.Kind(), short(ix.SessionID))
	refused := proto.Resolution{Allow: proto.Bool(false), Reason: assistantWriteBoundaryReason, Message: decision.Reason()}
	if mode, _ := n.modesOf(ix.SessionID); decision.Action() == writeboundary.Deny || ix.ContinueApprovalID != "" || mode == proto.ModePlan {
		return refused, true, nil
	}
	ix.Kind, ix.Summary = proto.IxPermission, i18n.T(i18n.From(ctx), "node-write-boundary.confirm")
	ix.AlwaysKeys, ix.AlwaysLabel, ix.EditableText, ix.WriteOperation = nil, "", "", true
	if resp, ok, err := n.ask(ctx, ix); err != nil || !ok || resp.Allow == nil || !*resp.Allow {
		return refused, true, err
	}
	return proto.Resolution{Allow: proto.Bool(true)}, true, nil
}

type runtimeMainConversationKey struct{}

// writeConfiner is a CLI whose companion keeps the main conversation's writes inside the boundary itself.
type writeConfiner interface{ confinesWrites() }

func (agyCLI) confinesWrites() {}

func (n *Node) confinesWrites(h *runtimeConn) bool {
	_, ok := n.cli(h.agent()).(writeConfiner)
	return ok
}

func (h *runtimeConn) supportsWriteProfiles() bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.hello.Caps.AssistantWriteProfiles && !h.hello.Caps.RemoteAgent && h.daemon == ""
}

func (n *Node) runtimeWriteBoundary(ctx context.Context, h *runtimeConn, cwd string, main bool) (writeboundary.RuntimeProfile, error) {
	if !main {
		return writeboundary.RuntimeProfile{}, nil
	}
	cfg, generation, known := n.policySnapshot(ctx).Boundary()
	profile := writeboundary.NewRuntimeProfile(!cfg.IsZero(), known, generation, nil)
	if cfg.IsZero() {
		return profile, nil
	}
	supported := false
	if h != nil {
		h.mu.Lock()
		supported = h.hello.Caps.AssistantWriteBoundary
		h.mu.Unlock()
	}
	if !supported || !n.confinesWrites(h) || !h.assistantEnvironment() {
		return profile, errors.New("main conversation write boundary requires a compatible local Antigravity runtime")
	}
	sandbox, err := n.agyWriteSandbox(cfg, cwd)
	if err != nil {
		return profile, err
	}
	key := writeboundary.ConfinementKey(n.home, true, cfg.OSSandbox && len(sandbox) > 0, n.writeBoundaryRoots(cfg, cwd))
	return writeboundary.NewRuntimeProfile(true, known, generation, sandbox).WithConfinementKey(key), nil
}
func (n *Node) applyRuntimeWriteProfile(ctx context.Context, h *runtimeConn, id, cwd string, st record.View, params map[string]any) error {
	p, err := n.runtimeWriteBoundary(ctx, h, n.runtimeAssistantCwd(id, cwd, st), true)
	if err != nil {
		return err
	}
	writeboundary.ApplyRuntimeProfile(params, p, h.supportsWriteProfiles())
	if !p.Sandboxed() {
		h.writeSandboxed.Delete(id)
	}
	return nil
}

func (n *Node) syncRuntimeWriteSandboxed(h *runtimeConn, pids map[string]int, reported map[string]bool, profiles map[string]string) {
	if h == nil || !n.confinesWrites(h) || !h.assistantEnvironment() {
		return
	}
	h.mu.Lock()
	ok := h.ready && h.hello.Caps.AssistantWriteBoundary
	h.mu.Unlock()
	if !ok {
		return
	}
	allow := false
	if n != nil {
		cfg, _, known := n.policy.Snapshot().Boundary()
		allow = known && !cfg.IsZero() && cfg.OSSandbox
	}
	writeboundary.SyncConfinementMap(&h.writeSandboxed, allow, pids, reported, profiles, runtimeSessionID)
}

func (n *Node) agyWriteSandbox(cfg proto.AssistantWriteBoundary, cwd string) ([]string, error) {
	if !cfg.OSSandbox || cfg.IsZero() {
		return nil, nil
	}
	return n.writeSandboxPrefix(cfg, cwd, writeboundary.AgyEngineRoots(n.knownAgyDirs()))
}

func (n *Node) runtimeWriteProfilesConnected() bool {
	if n.runtimes == nil {
		return false
	}
	n.runtimes.mu.Lock()
	defer n.runtimes.mu.Unlock()
	for _, h := range n.runtimes.conns {
		if h.supportsWriteProfiles() && n.confinesWrites(h) && h.assistantEnvironment() {
			return true
		}
	}
	return false
}

func (n *Node) refreshRuntimeWriteProfiles(cfg proto.AssistantWriteBoundary, generation int64) {
	if n.state == nil || !n.runtimeWriteProfilesConnected() {
		return
	}
	for id, stored := range n.state.MainRuntimeCwds() {
		h := n.runtimes.ownerOf(id)
		if h == nil || !h.supportsWriteProfiles() || !n.confinesWrites(h) || !h.assistantEnvironment() {
			continue
		}
		cwd := n.runtimeAssistantCwd(id, stored, record.View{})
		sandbox, sandboxErr := n.agyWriteSandbox(cfg, cwd)
		policy := writeboundary.NewRuntimeProfile(!cfg.IsZero(), true, generation, sandbox).
			WithConfinementKey(writeboundary.ConfinementKey(n.home, !cfg.IsZero(), cfg.OSSandbox && len(sandbox) > 0, n.writeBoundaryRoots(cfg, cwd)))
		params := map[string]any{"session_id": id, "assistant": true}
		writeboundary.ApplyRuntimeProfile(params, policy, h.supportsWriteProfiles())
		if sandboxErr != nil {
			params["assistant_write_blocked"] = true
			n.logf("main conversation %s: could not refresh Antigravity write sandbox: %v", short(id), sandboxErr)
		}
		if sandboxErr != nil || !policy.Sandboxed() {
			h.writeSandboxed.Delete(id)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		if err := h.peer.Call(ctx, "session.modes", params, nil); err != nil {
			n.logf("main conversation %s: Antigravity write policy refresh: %v", short(id), err)
		}
		cancel()
	}
}

func (n *Node) writeSandboxPrefix(cfg proto.AssistantWriteBoundary, cwd string, engineRoots []string) ([]string, error) {
	if cfg.IsZero() || !cfg.OSSandbox {
		return nil, nil
	}
	if n.assistantLarkInvalid() {
		return nil, errors.New("main conversation write policy is unavailable")
	}
	return writeboundary.BuildSandboxPrefix(n.bin, n.home, filepath.Join(cwd, ".persona-runtime-tmp"), n.writeBoundaryRoots(cfg, cwd), engineRoots)
}

func (n *Node) agyReadonlySandbox(ch *agyChannelSpec) ([]string, error) {
	if n == nil {
		return nil, errors.New("read-only sandbox requires node context")
	}
	var env map[string]string
	if ch != nil {
		env = ch.Env
	}
	return writeboundary.AgyReadonlySandboxPrefix(n.bin, n.dir, n.home, n.knownAgyDirs(), writeboundary.AgyChannelExtraDirs(env))
}

func (n *Node) assistantWriteLaunchPolicy(ctx context.Context, execution modelExecution) proto.AssistantWriteBoundary {
	policy, _ := n.assistantWriteLaunchPolicyKnown(ctx, execution)
	return policy
}
func (n *Node) assistantWriteLaunchPolicyKnown(ctx context.Context, execution modelExecution) (proto.AssistantWriteBoundary, bool) {
	policy, known, _ := n.assistantWriteLaunchPolicyCurrent(ctx, execution)
	return policy, known
}
func (n *Node) assistantWriteLaunchPolicyCurrent(ctx context.Context, execution modelExecution) (policy proto.AssistantWriteBoundary, known, current bool) {
	if !execution.IsMain || execution.Origin == originInbox {
		return proto.AssistantWriteBoundary{}, true, true
	}
	return n.policySnapshot(ctx).LaunchPolicy()
}
func (n *Node) launchWritePolicy(ctx context.Context, id string, execution modelExecution) proto.AssistantWriteBoundary {
	if !execution.IsMain || execution.Origin == originInbox {
		return proto.AssistantWriteBoundary{}
	}
	n.policySnapshot(ctx)
	return n.policy.Launch(id)
}
func (n *Node) currentWritePolicy(ctx context.Context) (proto.AssistantWriteBoundary, int64, bool) {
	return n.policySnapshot(ctx).Boundary()
}
func (n *Node) forgetWriteLaunchKept(id string) {
	n.policy.Forget(id)
	n.noteWriteBoundaryStart(id, proto.AssistantWriteBoundary{})
}
func unknownPolicyReason(ctx context.Context) string {
	return i18n.T(i18n.From(ctx), "node-write-boundary.policy_unknown")
}

const claudeWriteMatcher = "^(Edit|Write|MultiEdit|NotebookEdit|edit_file|write_file|PowerShell)$"

func (n *Node) claudeWriteBoundarySettings(cwd, base string) (string, error) {
	settings := map[string]any{}
	if base != "" {
		var err error
		if settings, err = readLauncherSettings(base, cwd, n.home); err != nil {
			return "", fmt.Errorf("read main conversation settings for the write boundary: %w", err)
		}
	}
	if settings["disableAllHooks"] == true || settings["allowManagedHooksOnly"] == true {
		return "", errors.New("main conversation settings prevent the write boundary hook from running")
	}
	command := rootAssign(n.dir, shellQuote) + shellQuote(n.bin) + " hook"
	entry := map[string]any{"matcher": claudeWriteMatcher, "hooks": []any{secgate.ClaudeNodeHook(runtime.GOOS, n.bin, n.dir, command, nodeclient.HomeFlag, 86400)}}
	out, err := marshalJSON(mergeClaudeSettings(settings, map[string]any{"hooks": map[string]any{"PreToolUse": []any{entry}}}))
	if err != nil {
		return "", err
	}
	return writeModelSettings(n.dir, "assistant-write-boundary", out)
}
func (n *Node) confineClaudeStart(cfg proto.AssistantWriteBoundary, cwd string, cmd *exec.Cmd) (*exec.Cmd, error) {
	if !cfg.OSSandbox {
		return cmd, nil
	}
	prefix, err := n.writeSandboxPrefix(cfg, cwd, writeboundary.ClaudeSandboxRoots(firstNonEmpty(envValue(cmd.Env, "CLAUDE_CONFIG_DIR"), n.claudeDirsOwner().DefaultDir()), localext.MemoryKey(cwd)))
	if err != nil {
		return nil, err
	}
	return writeboundary.WrapSandboxCmd(prefix, cmd), nil
}
func (n *Node) confineCodexStart(config proto.AssistantWriteBoundary, cwd string, cmd *exec.Cmd) (*exec.Cmd, error) {
	if !config.OSSandbox {
		return cmd, nil
	}
	home := firstNonEmpty(envValue(cmd.Env, "CODEX_HOME"), n.codexHome())
	if home != "" {
		cmd.Env = append(withoutEnv(cmd.Env, []string{"CODEX_SQLITE_HOME"}), "CODEX_SQLITE_HOME="+filepath.Join(home, "sqlite"))
	}
	prefix, err := n.writeSandboxPrefix(config, cwd, writeboundary.CodexSandboxRoots(home))
	if err != nil {
		return nil, err
	}
	return writeboundary.WrapSandboxCmd(prefix, cmd), nil
}

func (n *Node) codexBoundaryRoots(ctx context.Context, isMain bool, cwd string, launched proto.AssistantWriteBoundary) ([]string, error) {
	if !isMain {
		return nil, nil
	}
	snapshot := n.policySnapshot(ctx)
	cfg, _, known := snapshot.Boundary()
	fromLaunch := !known && launched.OSSandbox && !cfg.OSSandbox // not verified: the sandbox it was started with stays
	if fromLaunch {
		cfg = launched
	}
	if cfg.IsZero() || !cfg.OSSandbox {
		return nil, nil
	}
	if !fromLaunch && snapshot.Invalid() {
		return nil, errors.New("main conversation write policy is unavailable")
	}
	return writeboundary.ValidateCodexBoundaryRoots(n.home, cwd, n.writeBoundaryRoots(cfg, cwd), func(name string) error {
		return refusal("codex_writable_symlink", i18n.T(i18n.From(ctx), "rpc-errors.codex_writable_symlink", i18n.Args{"name": name}), nil)
	})
}
