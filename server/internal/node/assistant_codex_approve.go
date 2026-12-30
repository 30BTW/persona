package node

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexask"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	sessionassistant "github.com/nwverse/persona/server/internal/node/sessionexec/assistant"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/writeboundary"
)

// detachAssistantForRestart checks the process, its work and any required inventory revision at removal.
func (n *Node) detachAssistantForRestart(p *nodeassistant.Process, tasksRevision *uint64, recovering bool) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.processes.DetachForRestart(p, tasksRevision, recovering) {
		return false
	}
	keepLaunch(&n.policy, p)
	n.retireAuthority(true, p, true) // replacement: retire session only, keep the chain for the successor rebind (#33387 P1)
	return true
}

func (n *Node) codexDecider(c *nodeassistant.CodexConn) nodeassistant.CodexDecider {
	return func(ctx context.Context, method string, params json.RawMessage) (any, error) {
		return n.decideCodex(ctx, c, method, params)
	}
}

func (n *Node) decideCodex(ctx context.Context, c *nodeassistant.CodexConn, method string, raw json.RawMessage) (any, error) {
	ctx = context.WithValue(ctx, codexApprovalOwner{}, c)
	out, err := nodeassistant.CodexDecide(ctx, w123CodexApproveDeps{n: n, c: c}, method, raw)
	if err != nil {
		return nil, err
	}
	var result any
	if err := json.Unmarshal(out, &result); err != nil {
		return nil, err
	}
	return result, nil
}

// tellCodex passes why something was refused (the user's words on the phone, the gate's reason as Persona's) into the
// running turn: Codex's "decline" carries no message, unlike a Claude hook's deny.
func (n *Node) tellCodex(c *nodeassistant.CodexConn, refusal proto.Resolution) {
	if strings.TrimSpace(refusal.Message) == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		thread, turn, _, _ := c.Standing()
		if turn == "" {
			return
		}
		if err := c.Call(ctx, "turn/steer", codexask.RefusalSteer(thread, turn, "", refusal), nil); err != nil {
			ownerOf(c.Process(), n).logger.Printf("assistant codex %s: pass the refusal on: %v", short(thread), err)
		}
	}()
}

func unwrapShell(cmd string) string { return nodekit.UnwrapShell(cmd) }

func codexInteractionID(session, method, item, approval, server string) string {
	return nodekit.CodexInteractionID(session, method, item, approval, server)
}

func (n *Node) assistantTitle(id, cwd string) string {
	if p := n.transcriptPath(id); p != "" {
		if st, err := os.Stat(p); err == nil {
			if t := n.meta(p, st).title; t != "" {
				return t
			}
		}
	}
	return filepath.Base(cwd)
}

type w123CodexApproveDeps struct {
	n *Node
	c *nodeassistant.CodexConn
}

func (d w123CodexApproveDeps) node() *Node { return ownerOf(d.c.Process(), d.n) }

func (d w123CodexApproveDeps) SessionID() string { return d.c.Process().ID() }
func (d w123CodexApproveDeps) ProcCwd() string   { return d.c.Process().StartedWith().Cwd }
func (d w123CodexApproveDeps) Visitor() bool     { return d.c.Process().StartedWith().Visitor }

func (d w123CodexApproveDeps) InboxOrigin() bool {
	return d.c.Process().Origin() == originInbox || d.node().assistantOrigin(d.c.Process().ID()) == originInbox
}

func (d w123CodexApproveDeps) WriteBoundaryPolicy() proto.AssistantWriteBoundary {
	return d.c.Process().StartedWith().WritePolicy
}

func (d w123CodexApproveDeps) ModelRouter() bool {
	return d.c.Process().Profile().IsRouter()
}

func (d w123CodexApproveDeps) Mode() string {
	mode, _ := d.node().modesOf(d.c.Process().ID())
	return mode
}

func (d w123CodexApproveDeps) Title(cwd string) string {
	return d.node().assistantTitle(d.c.Process().ID(), cwd)
}

func (d w123CodexApproveDeps) BoundaryApplies(ctx context.Context, policy proto.AssistantWriteBoundary) bool {
	return d.node().codexBoundaryApplies(ctx, policy)
}

func (d w123CodexApproveDeps) WriteBoundaryMain() bool {
	_, main := d.node().writeBoundaryMain(d.c.Process().ID())
	return main
}

func (d w123CodexApproveDeps) VouchWriteBoundary(ctx context.Context) context.Context {
	return withWriteBoundaryVouched(ctx)
}

func (d w123CodexApproveDeps) HasBoundaryApprovals() bool {
	return d.c.HasBoundaryApprovals()
}

func (d w123CodexApproveDeps) TakeCommandBoundary(ctx context.Context, itemID, turnID, cwd, command string) bool {
	policy, generation, known := d.node().currentWritePolicy(ctx)
	if !known {
		return false
	}
	return d.c.TakeBoundaryApproval(itemID, turnID, cwd, unwrapShell(command), nil, policy, generation)
}

func (d w123CodexApproveDeps) TakeFileBoundary(ctx context.Context, itemID, turnID, cwd string, paths []string) bool {
	policy, generation, known := d.node().currentWritePolicy(ctx)
	if !known {
		return false
	}
	return d.c.TakeBoundaryApproval(itemID, turnID, cwd, "", paths, policy, generation)
}

func (d w123CodexApproveDeps) ResolveFileBoundary(ctx context.Context, cwd string, ix proto.Interaction, targets []string) (bool, bool, string, bool) {
	n := d.node()
	boundary := n.fileBoundaryDecision(ctx, d.c.Process().ID(), cwd, ix.ToolName, ix.ToolInput, targets)
	res, handled, _ := n.resolveWriteBoundary(ctx, ix, boundary)
	allow := res.Allow != nil && *res.Allow
	return handled, allow, res.Message, boundary.Action() == writeboundary.Allow
}

func (d w123CodexApproveDeps) LarkCheck(ctx context.Context, sessionID, cwd, command string, ix proto.Interaction) (string, proto.Resolution, error) {
	out, err := d.node().larkCheckOutcome(ctx, sessionID, cwd, command, ix)
	return out.decision, nodeassistant.GateRefusal(out.userNote, out.reason), err
}

func (d w123CodexApproveDeps) TellModel(refusal proto.Resolution) { d.n.tellCodex(d.c, refusal) }

func (d w123CodexApproveDeps) Ask(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error) {
	return d.node().ask(ctx, ix)
}

func (d w123CodexApproveDeps) AskResumable(ctx context.Context, ix proto.Interaction) (proto.Resolution, bool, error) {
	return d.n.askCodexOwner(ctx, d.c, ix)
}

func (d w123CodexApproveDeps) Files(itemID string) []string {
	return d.c.ChangedFiles(itemID)
}

func (d w123CodexApproveDeps) ReadOnlyMemory(command, cwd string) bool {
	return readsOnlyMemory(command, cwd, d.c.StartedWith().MemDir)
}

func (d w123CodexApproveDeps) AllUnderMemory(paths []string, cwd string) bool {
	return sessionassistant.UnderMemory(paths, cwd, d.c.StartedWith().MemDir)
}

func (d w123CodexApproveDeps) TouchSharedMemory(paths []string, grantRoot, cwd string) bool {
	return d.node().codexPathsTouchSharedMemory(paths, grantRoot, cwd, d.c.Process().StartedWith().Cwd)
}

func (d w123CodexApproveDeps) MemoryWriteRefusal() string { return inboxMemoryWriteRefusal }
