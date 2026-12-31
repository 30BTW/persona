package assistant

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/compat"
	"github.com/nwverse/persona/server/internal/identity"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	"github.com/nwverse/persona/server/internal/node/hooks"
	"github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	execassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/nodeclient"
	"github.com/nwverse/persona/server/internal/proto"
)

// ApprovalGates is what the node process a conversation is on at that moment has to say to a tool its Codex asks for:
// its records, its policy, its gates and the phone. Everything else is the connection's own.
type ApprovalGates interface {
	Mode(id string) string
	Title(id, cwd string) string
	// WritePolicy is the write boundary now, and Bounded whether a conversation started with launched is held to one.
	WritePolicy(ctx context.Context) (policy proto.AssistantWriteBoundary, generation int64, known bool)
	Bounded(ctx context.Context, id string, launched proto.AssistantWriteBoundary) bool
	// GateFiles has the write boundary decide on targets: handled with its answer, or passed when they are inside it.
	GateFiles(ctx context.Context, cwd string, ix proto.Interaction, targets []string) (answer proto.Resolution, handled, passed bool)
	// GateCommand is "allow", "deny" with the refusal, or "" for a command that is not the gate's.
	GateCommand(ctx context.Context, cwd, command string, ix proto.Interaction) (decision string, refusal proto.Resolution, err error)
	// MemoryRefusal is why an Inbox conversation may not write to paths, "" when it may or is none.
	MemoryRefusal(id, origin string, paths []string, grantRoot, cwd, startedIn string) string
	Ask(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error)
}

// gateRule is why a refusal that no person gave was given (codexask.RefusalWords): what it says is Persona's.
const gateRule = "gate_rule"

// GateRefusal is a gated command's refusal: the owner's words when they wrote some on its card (note), else the gate's sentence,
// which says that they refused but is no word of theirs.
func GateRefusal(note, reason string) proto.Resolution {
	if note != "" {
		return proto.Resolution{Message: note}
	}
	return proto.Resolution{Reason: gateRule, Message: reason}
}

// TellModel passes why something was refused (the user's words on the phone, the gate's reason as Persona's) into the
// running turn: Codex's "decline" carries no message, unlike a Claude hook's deny.
func (c *CodexConn) TellModel(refusal proto.Resolution) {
	if strings.TrimSpace(refusal.Message) == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		thread, turn, _ := c.Turns()
		if turn == "" {
			return
		}
		if err := c.Call(ctx, "turn/steer", codexask.RefusalSteer(thread, turn, "", refusal), nil); err != nil {
			c.p.log("assistant codex %s: pass the refusal on: %v", shortID(thread), err)
		}
	}()
}

// ReadsOnlyMemory: command only reads, and only the memory directory dir.
func ReadsOnlyMemory(command, cwd, dir string) bool {
	return execassistant.ReadsOnlyMemory(command, cwd, dir, larkgate.TimeoutArg.MatchString, larkgate.SafeRedirect)
}

// takeApproval takes what the write hook approved for this call, while the policy it was approved under still holds.
func (c *CodexConn) takeApproval(ctx context.Context, g ApprovalGates, r nodekit.CodexRequest, cwd, command string, paths []string) bool {
	policy, generation, known := g.WritePolicy(ctx)
	return known && c.TakeBoundaryApproval(r.ItemID, r.TurnID, cwd, command, paths, policy, generation)
}

// Decide works out the result of one app-server request.
func (c *CodexConn) Decide(ctx context.Context, g ApprovalGates, method string, raw json.RawMessage) (any, error) {
	id, started := c.p.ID(), c.p.StartedWith()
	if !started.WritePolicy.IsZero() {
		ctx = hooks.WithWriteBoundaryVouched(ctx) // started with the write boundary: checked as the main conversation's
	}
	var r nodekit.CodexRequest
	_ = json.Unmarshal(raw, &r)
	if c.p.Profile().IsRouter() {
		if res, denyMsg, handled := nodekit.CodexRouterApproval(method, r.ServerName, r.Meta.Kind); handled {
			c.TellModel(proto.Resolution{Reason: gateRule, Message: denyMsg})
			return res, nil
		}
	}
	mode := g.Mode(id)
	readOnly := codex.ModeIsReadOnly(mode)
	cwd := cmp.Or(r.Cwd, started.Cwd) // where the request runs: what the gate and the memory checks go by
	// The card is the conversation's: placed in its directory, where it started, not a subfolder the request runs in
	// (identity.CardCwd, #2368).
	ix := proto.Interaction{
		ID:        nodekit.CodexInteractionID(id, method, r.ItemID, r.ApprovalID, r.ServerName),
		SessionID: id, Cwd: identity.CardCwd(started.Cwd, cwd),
		CreatedAt: time.Now().UTC(), ExpiresAt: time.Now().Add(nodeclient.HookTimeout).UTC(), ToolUseID: r.ItemID,
		SessionTitle: g.Title(id, cmp.Or(started.Cwd, r.Cwd)),
	}
	switch method {
	case "item/commandExecution/requestApproval":
		if started.Visitor {
			return map[string]any{"decision": "decline"}, nil
		}
		command := r.Command
		if c.HasBoundaryApprovals() && !readOnly {
			if c.takeApproval(ctx, g, r, cwd, nodekit.UnwrapShell(command), nil) {
				return map[string]any{"decision": "accept"}, nil
			}
		}
		ix.ToolName = "Bash"
		ix.ToolInput, _ = json.Marshal(map[string]any{"command": command})
		decision, refusal, err := g.GateCommand(ctx, cwd, command, ix)
		if err != nil {
			return map[string]any{"decision": "cancel"}, nil
		}
		switch decision {
		case "allow":
			return map[string]any{"decision": "accept"}, nil
		case "deny":
			c.TellModel(refusal)
			return map[string]any{"decision": "decline"}, nil
		}
		command = nodekit.UnwrapShell(command) // display and ordinary permission keys only, after the shared gate
		if mode == proto.ModeBypass || ReadsOnlyMemory(command, cwd, c.memDir) {
			return map[string]any{"decision": "accept"}, nil // Claude reads its auto-memory unasked too
		}
		ix.Kind, ix.Summary = proto.IxPermission, withReason(command, r.Reason)
		ix.AlwaysKeys = []string{"codex-command:" + command} // keep the legacy command scope
		return map[string]any{"decision": c.AskPhone(ctx, g, ix)}, nil

	case "item/fileChange/requestApproval":
		if started.Visitor {
			return map[string]any{"decision": "decline"}, nil
		}
		paths := c.ChangedFiles(r.ItemID)
		if refusal := g.MemoryRefusal(id, c.p.Origin(), paths, r.GrantRoot, cwd, started.Cwd); refusal != "" {
			c.TellModel(proto.Resolution{Reason: gateRule, Message: refusal})
			return map[string]any{"decision": "decline"}, nil
		}
		ix.ToolName = "Edit"
		targets := paths
		if r.GrantRoot != "" {
			targets = append(targets, r.GrantRoot)
		}
		ix.ToolInput, _ = json.Marshal(map[string]any{"paths": targets})
		if r.GrantRoot == "" && !readOnly && c.HasBoundaryApprovals() {
			if c.takeApproval(ctx, g, r, cwd, "", targets) {
				return map[string]any{"decision": "accept"}, nil
			}
		}
		answer, handled, passed := g.GateFiles(ctx, cwd, ix, targets)
		if handled {
			if answer.Allow != nil && *answer.Allow && !readOnly {
				return map[string]any{"decision": "accept"}, nil
			}
			c.TellModel(proto.Resolution{Reason: gateRule, Message: answer.Message})
			return map[string]any{"decision": "decline"}, nil
		}
		if passed && !readOnly && r.GrantRoot == "" {
			return map[string]any{"decision": "accept"}, nil
		}
		// Writing its memory is unasked, like Claude's auto-memory (not in read-only/plan mode, which writes nothing).
		if mode == proto.ModeBypass || mode == "acceptEdits" || (!readOnly && r.GrantRoot == "" && execassistant.UnderMemory(paths, cwd, c.memDir)) {
			return map[string]any{"decision": "accept"}, nil
		}
		ix.ToolName = "Edit"
		file := cmp.Or(append(paths, r.GrantRoot)...)
		ix.ToolInput, _ = json.Marshal(map[string]any{"file_path": file})
		ix.Kind, ix.Summary = proto.IxPermission, withReason(strings.Join(paths, "\n"), r.Reason)
		if ix.Summary == "" {
			ix.Summary = "\u4fee\u6539\u6587\u4ef6"
		}
		for _, p := range paths {
			ix.AlwaysKeys = append(ix.AlwaysKeys, "codex-edit:"+p)
		}
		if r.GrantRoot != "" {
			ix.AlwaysKeys = append(ix.AlwaysKeys, "codex-root:"+r.GrantRoot)
		}
		return map[string]any{"decision": c.AskPhone(ctx, g, ix)}, nil

	case "mcpServer/elicitation/request":
		if r.Meta.Kind != "mcp_tool_call" || started.Visitor && !compat.IsMCPServer(r.ServerName) {
			return map[string]any{"action": "decline", "content": nil, "_meta": nil}, nil // forms: nobody to fill them in
		}
		accept := map[string]any{"action": "accept", "content": map[string]any{}, "_meta": nil}
		if compat.IsMCPServer(r.ServerName) || mode == proto.ModeBypass {
			return accept, nil
		}
		ix.ToolName = "mcp__" + r.ServerName
		ix.ToolInput, _ = json.Marshal(r.Meta.ToolParams)
		ix.Kind, ix.Summary = proto.IxPermission, r.Message
		res, ok, err := g.Ask(ctx, ix)
		if err != nil || !ok || res.Allow == nil || !*res.Allow {
			if ok && res.Message != "" {
				c.TellModel(res)
			}
			return map[string]any{"action": "decline", "content": nil, "_meta": nil}, nil
		}
		return accept, nil

	case "item/permissions/requestApproval":
		deny := map[string]any{"permissions": map[string]any{}, "scope": "turn"}
		if started.Visitor {
			return deny, nil
		}
		if g.Bounded(ctx, id, started.WritePolicy) {
			return deny, nil
		}
		var granted map[string]any
		_ = json.Unmarshal(r.Permissions, &granted)
		for k, v := range granted {
			if v == nil {
				delete(granted, k)
			}
		}
		if granted == nil {
			granted = map[string]any{}
		}
		if mode != proto.ModeBypass {
			ix.ToolName = "\u6743\u9650"
			ix.ToolInput = r.Permissions
			b, _ := json.Marshal(granted)
			ix.Kind, ix.Summary = proto.IxPermission, withReason("Codex \u8981\u66f4\u591a\u6743\u9650\uff1a"+string(b), r.Reason)
			ix.AlwaysKeys = []string{"codex-permissions:" + string(b)}
			res, ok, err := g.Ask(ctx, ix)
			if err != nil || !ok || res.Allow == nil || !*res.Allow {
				return deny, nil
			}
			// The hub remembers Always; a runtime session grant would bypass a later revocation.
		}
		return map[string]any{"permissions": granted, "scope": "turn"}, nil

	case "item/tool/requestUserInput":
		ix.Kind, ix.ToolName, ix.CanCancel = proto.IxQuestion, "request_user_input", true
		for _, q := range r.Questions {
			qq := proto.Question{Question: q.Question, Header: q.Header}
			for _, o := range q.Options {
				qq.Options = append(qq.Options, proto.QuestionOption{Label: o.Label, Description: o.Description})
			}
			ix.Questions = append(ix.Questions, qq)
		}
		answers := map[string]any{}
		res, ok, err := g.Ask(ctx, ix)
		if err == nil && ok && !res.Cancel {
			for _, q := range r.Questions {
				if a, ok := res.Answers[q.Question]; ok {
					answers[q.ID] = map[string]any{"answers": []string{a}}
				}
			}
		}
		return map[string]any{"answers": answers}, nil
	}
	return nil, fmt.Errorf("persona does not handle %s", method)
}

// AskPhone puts ix on the phone and answers in Codex's words. The hub remembers Always; accepting once keeps the next
// request revocable.
func (c *CodexConn) AskPhone(ctx context.Context, g ApprovalGates, ix proto.Interaction) string {
	res, ok, err := g.Ask(ctx, ix)
	if err != nil || !ok || res.Allow == nil {
		return "cancel"
	}
	if *res.Allow {
		return "accept"
	}
	if res.Message != "" {
		c.TellModel(res)
	}
	return "decline"
}

// withReason adds the reason Codex gave to what a card asks about.
func withReason(s, reason string) string {
	if reason = strings.TrimSpace(reason); reason != "" && s != "" {
		return s + "\n\n" + reason
	}
	return cmp.Or(s, reason)
}
