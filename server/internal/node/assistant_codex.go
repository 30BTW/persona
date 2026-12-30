package node

import (
	"strings"
	"time"
)

// The assistant on a Codex launcher runs `codex app-server` (Codex's JSON-RPC server for IDEs, newline-delimited JSON
// on stdio; protocol: `codex app-server generate-ts`) instead of claude -p. One app-server per conversation, one
// thread in it: the thread id is the session id, its rollout is the transcript (transcript/codex.go), so the app
// shows it like any other conversation. docs/assistant/assistant.md "Codex".
//
// What the node does in between, compared with the Claude version:
//   - messages: turn/start when idle, turn/steer while a turn runs (Claude's queued messages are taken up mid-turn too);
//   - live text: item/agentMessage/delta → session.delta;
//   - stop: turn/interrupt (the process stays);
//   - approvals come to the node as requests (commands, file changes, MCP tool calls, permissions, request_user_input):
//     the Feishu gate first (larkCheck), Persona's own MCP tools pass, the rest by the conversation's mode, asking
//     the phone like Claude's PermissionRequest hook does. Full access uses the native never policy;
//     connector proxies and gated CLI wrappers still enforce their independent business confirmations.

// codexToolTimeout: ask_user waits for the phone (up to nodeclient.HookTimeout); Codex's default MCP tool timeout is 60 s.
const codexToolTimeout = 86400

// codexStartTimeout bounds the app-server's startup handshake (initialize, thread/start or thread/resume).
const codexStartTimeout = 90 * time.Second

func short(id string) string {
	if len(id) > 8 {
		return id[:8]
	}
	return id
}

// resolveAssistantKey turns the key a Codex conversation's MCP server was started with into its session id (the
// thread id, known only after thread/start). Anything else is returned as it is.
func (n *Node) resolveAssistantKey(id string) string {
	if !strings.HasPrefix(id, "proc-") {
		return id
	}
	n.mu.Lock()
	defer n.mu.Unlock()
	if p := n.processes.Provisional(id); p != nil {
		if p.Codex() != nil && p.Codex().StartedWith().VisitorID != "" {
			return string(p.Codex().StartedWith().VisitorID)
		}
		if p.ID() != "" {
			return p.ID()
		}
	}
	return id
}
