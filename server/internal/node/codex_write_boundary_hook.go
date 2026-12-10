package node

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

const codexBoundaryMatcher = "^(Bash|apply_patch)$"

func (n *Node) codexBoundaryCommand(key string) string {
	return codexHookCommandLineFor(n.dir, n.bin, nodeclient.CodexBoundaryCommand) + " " + key
}

func (n *Node) codexBoundaryArgs(key string) []string {
	quoted, _ := json.Marshal(n.codexBoundaryCommand(key))
	return []string{"-c", "hooks.PreToolUse=[{matcher=" +
		`"` + codexBoundaryMatcher + `",hooks=[{type="command",command=` + string(quoted) +
		`,onFailure="block",timeout=` + strconv.Itoa(nodeclient.CodexBoundaryTimeoutSeconds) + "}]}]"}
}

type codexBoundaryHook struct {
	Key, EventName, Matcher, HandlerType, Command, CurrentHash, TrustStatus, Source string
	Async, Enabled                                                                  bool
	TimeoutSec                                                                      int
}

// Native synchronous hooks can rewrite another hook's checked input. Scope the attestation to the built-in tool
// aliases and leave unrelated or asynchronous observation hooks alone.
func (h codexBoundaryHook) canRewriteBoundaryTool() bool {
	if !h.Enabled || h.Async || h.EventName != "preToolUse" || h.TrustStatus == "untrusted" || h.TrustStatus == "modified" {
		return false
	}
	if h.Matcher == "" {
		return true
	}
	matcher, err := regexp.Compile(h.Matcher)
	return err != nil || slices.ContainsFunc([]string{"Bash", "apply_patch", "Edit", "Write"}, matcher.MatchString)
}

func (c *codexConn) boundaryHook(ctx context.Context, params map[string]any) (codexBoundaryHook, error) {
	var listed struct {
		Data []struct{ Hooks []codexBoundaryHook }
	}
	if err := c.call(ctx, "hooks/list", params, &listed); err != nil {
		return codexBoundaryHook{}, errors.New("Codex could not verify the main conversation write hook")
	}
	want := c.p.ownerOr(c.n).codexBoundaryCommand(c.key)
	var match codexBoundaryHook
	for _, entry := range listed.Data {
		for _, hook := range entry.Hooks {
			if hook.Command != want {
				if params["threadId"] != nil && hook.canRewriteBoundaryTool() {
					return codexBoundaryHook{}, errors.New("another active Codex hook can rewrite commands or patches in the main conversation")
				}
				continue
			}
			if match.Key != "" || hook.Key == "" || hook.Source != "sessionFlags" || hook.EventName != "preToolUse" ||
				hook.Matcher != codexBoundaryMatcher || hook.HandlerType != "command" || hook.Async || !hook.Enabled ||
				hook.TimeoutSec != nodeclient.CodexBoundaryTimeoutSeconds || !strings.HasPrefix(hook.CurrentHash, "sha256:") {
				return codexBoundaryHook{}, errors.New("Codex returned unexpected metadata for the main conversation write hook")
			}
			match = hook
		}
	}
	if match.Key == "" {
		return codexBoundaryHook{}, errors.New("Codex did not load the main conversation write hook; restart the local conversation after enabling it")
	}
	return match, nil
}

// A session-only config entry trusts the exact declaration returned by the native engine. It does not write to the
// user's config or trust other hooks.
func (c *codexConn) trustBoundaryHook(ctx context.Context, cwd string, params map[string]any) error {
	hook, err := c.boundaryHook(ctx, map[string]any{"cwds": []string{cwd}})
	if err != nil {
		return err
	}
	params["config"] = map[string]any{"hooks.state": map[string]any{hook.Key: map[string]string{
		"trusted_hash": hook.CurrentHash,
	}}}
	c.mu.Lock()
	c.boundaryHookHash = hook.CurrentHash
	c.mu.Unlock()
	return nil
}

func (c *codexConn) attestBoundaryHook(ctx context.Context, thread string) error {
	hook, err := c.boundaryHook(ctx, map[string]any{"threadId": thread})
	if err != nil {
		return err
	}
	c.mu.Lock()
	hash := c.boundaryHookHash
	c.mu.Unlock()
	if hash == "" {
		// An existing app-server runner can survive a node restart. Compare the same
		// native process-level declaration before relying on a resumed thread.
		startup, err := c.boundaryHook(ctx, map[string]any{"cwds": []string{c.p.cwd}})
		if err != nil {
			return err
		}
		hash = startup.CurrentHash
	}
	if hook.CurrentHash != hash || (hook.TrustStatus != "trusted" && hook.TrustStatus != "managed") {
		return errors.New("Codex did not attest the main conversation write hook as trusted")
	}
	return nil
}

type codexBoundaryInput struct {
	Session, Cwd, Tool, ToolUse, Turn string
	Input                             json.RawMessage
}

func (n *Node) handleCodexBoundaryHook(ctx context.Context, req sockRequest) nodeclient.CodexBoundaryReply {
	reject := func(reason string) nodeclient.CodexBoundaryReply {
		return nodeclient.NewCodexBoundaryReply(false, reason)
	}
	n.mu.Lock()
	p := n.akeys[req.SessionID]
	n.mu.Unlock()
	if p == nil || p.agent != "codex" || p.cx == nil {
		return reject(nodeclient.CodexBoundaryUnavailable)
	}
	c := p.cx
	p.mu.Lock()
	id, launchDir, model, origin := p.id, p.cwd, p.model, p.origin
	p.mu.Unlock()
	c.mu.Lock()
	thread, activeTurn, closed := c.threadID, c.turnID, c.closed || c.refuseAsks
	c.mu.Unlock()
	var in codexBoundaryInput
	if closed || json.Unmarshal(req.Input, &in) != nil || thread == "" || in.Session != thread ||
		!filepath.IsAbs(in.Cwd) || in.ToolUse == "" || in.Turn == "" || (activeTurn != "" && in.Turn != activeTurn) ||
		!model.IsMain || origin == originInbox {
		return reject(nodeclient.CodexBoundaryUnavailable)
	}
	cfg := n.assistantLark(ctx)
	if cfg.WriteBoundary.IsZero() {
		return nodeclient.NewCodexBoundaryReply(true, "")
	}
	if _, main := n.writeBoundaryMain(id); !main {
		return reject(nodeclient.CodexBoundaryUnavailable)
	}
	now := time.Now()
	ix := proto.Interaction{ID: codexInteractionID(id, "pre-tool", in.ToolUse, "", ""), SessionID: id,
		Cwd: identity.CardCwd(launchDir, in.Cwd), ExecutionCwd: in.Cwd, ToolUseID: in.ToolUse,
		ToolName: in.Tool, ToolInput: in.Input, CreatedAt: now, ExpiresAt: now.Add(nodeclient.CodexBoundaryBudget),
		SessionTitle: n.assistantTitle(id, launchDir)}
	var input struct{ Command string }
	if json.Unmarshal(in.Input, &input) != nil {
		return reject(nodeclient.CodexBoundaryUnavailable)
	}
	switch in.Tool {
	case "Bash":
		decision, reason, err := n.larkCheck(ctx, id, in.Cwd, input.Command, ix)
		if err != nil {
			return reject(nodeclient.CodexBoundaryUnavailable)
		}
		if decision == "deny" {
			return reject(reason)
		}
		if decision == "allow" {
			c.rememberBoundaryApproval(in.ToolUse, in.Turn, in.Cwd, unwrapShell(input.Command), nil)
		}
	case "apply_patch":
		paths := codexBoundaryPatchPaths(input.Command)
		d := n.fileBoundaryDecision(ctx, id, in.Cwd, in.Tool, in.Input, paths)
		if res, handled, err := n.resolveWriteBoundary(ctx, ix, d); handled || err != nil {
			if err != nil || res.Allow == nil || !*res.Allow {
				return reject(res.Message)
			}
			c.rememberBoundaryApproval(in.ToolUse, in.Turn, in.Cwd, "", paths)
		}
	default:
		return reject(nodeclient.CodexBoundaryUnavailable)
	}
	return nodeclient.NewCodexBoundaryReply(true, "")
}

// Only Codex patch headers can name a write target. Diff body lines carry a context/add/delete prefix, and a move has
// a second path. An unrecognized envelope has no verified targets and is checked as such.
func codexBoundaryPatchPaths(patch string) []string {
	patch = strings.TrimSpace(patch)
	lines := strings.Split(strings.ReplaceAll(patch, "\r\n", "\n"), "\n")
	if len(lines) < 3 || lines[0] != "*** Begin Patch" || lines[len(lines)-1] != "*** End Patch" {
		return []string{}
	}
	var paths []string
	for _, line := range lines[1 : len(lines)-1] {
		if !strings.HasPrefix(line, "***") {
			continue
		}
		if line == "*** End of File" {
			continue
		}
		for _, header := range []string{"*** Add File: ", "*** Delete File: ", "*** Update File: ", "*** Move to: "} {
			if path, ok := strings.CutPrefix(line, header); ok && path != "" && strings.TrimSpace(path) == path {
				paths = append(paths, path)
				goto nextLine
			}
		}
		return []string{}
	nextLine:
	}
	if paths == nil {
		return []string{}
	}
	return paths
}

type codexBoundaryApproval struct {
	turn, cwd, command string
	paths              []string
}

func (c *codexConn) rememberBoundaryApproval(use, turn, cwd, command string, paths []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.boundaryApprovals) >= 64 || c.boundaryApprovals == nil {
		c.boundaryApprovals = make(map[string]codexBoundaryApproval)
	}
	targets := slices.Clone(paths)
	slices.Sort(targets)
	c.boundaryApprovals[use] = codexBoundaryApproval{turn, cwd, command, targets}
}

func (c *codexConn) hasBoundaryApprovals() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.boundaryApprovals) > 0
}

func (c *codexConn) takeBoundaryApproval(use, turn, cwd, command string, paths []string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	got, ok := c.boundaryApprovals[use]
	delete(c.boundaryApprovals, use)
	targets := slices.Clone(paths)
	slices.Sort(targets)
	return ok && got.turn == turn && got.cwd == cwd && got.command == command && slices.Equal(got.paths, targets)
}
