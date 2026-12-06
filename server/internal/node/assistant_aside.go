package node

import (
	"context"
	"net"
	"strings"

	"github.com/nwverse/persona/server/internal/proto"
)

// Side chats of assistant conversations (docs/assistant/assistant.md "Side chats"; the manager's aside.go). The owner
// asks a question beside an assistant conversation (the main chat, a direction's lead, an ordinary chat) without
// interrupting it. The side knows the conversation, never writes to it, and is read-only for every Persona tool: the
// manager refuses its writes from its origin (originAside), which the node attests on each of its calls, and its
// process gets a narrowed set of built-in tools (claudeAssistantMCPAndToolsFor, the Codex thread's read-only sandbox).
//
// The node makes the side's starting point; the manager starts and names it:
//   - a Claude Code conversation is copied as a Branch is (fork.go), up to its last finished turn when one is running,
//     under the id the manager chose and noted first, with the side's origin and its link (sessionState.SideOf);
//   - any other (Codex) gets a read-only record of the conversation, which the manager puts in the first message of a
//     new conversation of the same launcher, then links (assistant.aside_link).
// A runtime's conversation (Antigravity and the others) has no side chat yet: its built-in tools cannot be narrowed
// here.

// originAside is the manager's OriginAside: a side chat of another assistant conversation.
const originAside = "aside"

// assistantAsideBuiltinTools are a side chat's Claude Code built-ins: reading and searching files, the web, and the
// shell, which the owner keeps for read-only commands (git log, a script that prints). No Write or Edit, no subagents
// and no SendMessage, which reaches other Claude sessions past the manager's policy. The Persona command line from the
// shell is the side's own MCP identity (clicall.go), so the manager refuses its writes there too.
const assistantAsideBuiltinTools = "Bash,Read,Glob,Grep,WebFetch,WebSearch,ToolSearch"

// asideToolSet names a side chat's tool set to the manager (PERSONA_TOOL_SET, mcp.tools tool_set): the list is
// narrowed before the manager's origin book may know the conversation.
const asideToolSet = "aside"

func init() {
	nodeRPC("assistant.aside", (*Node).assistantAsideRPC)
	nodeRPC("assistant.aside_link", (*Node).assistantAsideLinkRPC)
}

type assistantAsideParams struct {
	SessionID    string `json:"session_id"`     // the conversation the side is opened from (its current segment)
	NewSessionID string `json:"new_session_id"` // the copy's id for a Claude Code conversation
	Title        string `json:"title"`          // the copy's name
}

// assistantAsideResult: a copy (SessionID, MidTurn when it ends before a turn still running) or, when the conversation
// cannot be copied, its record and what it runs on, for the manager to start the side with.
type assistantAsideResult struct {
	SessionID string `json:"session_id,omitempty"`
	MidTurn   bool   `json:"mid_turn,omitempty"`
	Record    string `json:"record,omitempty"`
	Agent     string `json:"agent,omitempty"`
	Launcher  string `json:"launcher,omitempty"`
	Model     string `json:"model,omitempty"`
	Parent    string `json:"parent,omitempty"` // the conversation's segment the side was made from, which its link names
}

func (n *Node) assistantAsideRPC(ctx context.Context, p assistantAsideParams) (assistantAsideResult, error) {
	if err := n.awaitStateLoaded(ctx); err != nil {
		return assistantAsideResult{}, err
	}
	parent, ok := n.sideParent(ctx, p.SessionID)
	if !ok {
		return assistantAsideResult{}, refusal("aside_unsupported", "This conversation is not on this computer's list", nil)
	}
	agent, reason := n.asideRefusal(parent)
	if reason != "" {
		return assistantAsideResult{}, refusal("aside_unsupported", reason, nil)
	}
	if agent == "claude" {
		id, midTurn, err := n.forkWith(ctx, parent.SessionID, "", forkOptions{newID: p.NewSessionID, title: strings.TrimSpace(p.Title), asideOf: parent.SessionID})
		if err == nil {
			n.notifySessions()
			return assistantAsideResult{SessionID: id, MidTurn: midTurn, Agent: agent, Parent: parent.SessionID}, nil
		}
		if code := rpcCode(err); code != "fork_unsupported" && code != "fork_turn_running" {
			return assistantAsideResult{}, err
		}
		// Its only turn still running, or a transcript the copy cannot read: a record instead, below.
	}
	return assistantAsideResult{Record: n.sideRecord(ctx, parent), Agent: agent, Launcher: parent.Launcher, Model: parent.Model, Parent: parent.SessionID}, nil
}

// asideRefusal is the agent of assistant conversation s, or why it cannot have a side chat.
func (n *Node) asideRefusal(s proto.Session) (agent, reason string) {
	id := s.SessionID
	isGuest, _, _, _, _ := n.guestSessionInfo(id, s.Cwd)
	switch {
	case !s.Assistant && !n.isAssistantSession(id):
		return "", "Side chats of this kind are for assistant conversations"
	case isGuest:
		return "", "A guest conversation cannot have a side chat"
	case s.Archived:
		return "", "This conversation is archived"
	case s.Starting:
		return "", "This conversation is still starting"
	}
	switch n.assistantOrigin(id) {
	case originInbox:
		return "", "An Inbox conversation cannot have a side chat"
	case originAside:
		return "", "A side chat cannot have a side chat of its own"
	}
	if s.SourceKind == proto.SourceRuntime || n.runtimeAssistant(id) {
		return "", "Side chats are not available yet for conversations on this engine"
	}
	agent = s.Agent
	if agent == "" {
		agent = "claude"
	}
	if agent != "claude" && agent != "codex" {
		return "", "Side chats are not available yet for conversations on this engine"
	}
	return agent, ""
}

type assistantAsideLinkParams struct {
	SessionID string `json:"session_id"` // the side chat the manager started
	SideOf    string `json:"side_of"`    // the conversation it was opened from
}

// assistantAsideLinkRPC links a side chat the manager started (a Codex one, under the id Codex chose) to its
// conversation, so the list folds it there. Only a conversation the node runs as a side chat is linked.
func (n *Node) assistantAsideLinkRPC(_ context.Context, p assistantAsideLinkParams) (map[string]bool, error) {
	if p.SessionID == "" || p.SideOf == "" || p.SessionID == p.SideOf {
		return nil, refusal("aside_unsupported", "A side chat and its conversation are needed", nil)
	}
	if n.assistantOrigin(p.SessionID) != originAside {
		return nil, refusal("aside_unsupported", "That conversation is not a side chat", nil)
	}
	n.markSide(p.SessionID, p.SideOf)
	return map[string]bool{"ok": true}, nil
}

// asideScriptRefusal answers a script command (personad ask, notify, decision raise or withdraw, a direction's write)
// run from a side chat's shell: the side reads only, and these reach the owner or change Persona's state.
const asideScriptRefusal = "a side chat is read-only: it cannot ask, notify, raise decisions or write directions"

// asideCaller: the socket's caller runs inside a side chat's process (its shell, a script it started), as the node
// tells from the process's ancestry, whatever it says about itself.
func (n *Node) asideCaller(c net.Conn) bool {
	id, ok := n.assistantCaller(c)
	return ok && n.assistantOrigin(id) == originAside
}
