package orcaisotest

import (
	"sync"
	"testing"

	"github.com/nwverse/persona/server/internal/orcart"
	"github.com/nwverse/persona/server/internal/orcart/orcarttest"
)

const (
	ChatID   = "claude_0b0e9c8e_6f1a_4c3e_9d2b_4a5f6e7d8c9b"
	ChatUUID = "0b0e9c8e-6f1a-4c3e-9d2b-4a5f6e7d8c9b"
	// A Codex chat: Orca's session id and its Codex thread.
	CodexID     = "codex_1234abcd"
	CodexThread = "0199c5a2-1b2c-7d3e-8f40-5a6b7c8d9e0f"
)

// Chats is a fake Orca with one Claude chat and one Codex chat (and a terminal's agent, which the bridge leaves
// alone), their history, options and pending requests as the test sets them, and the chat tabs.
type Chats struct {
	Fake           *orcarttest.Fake
	mu             sync.Mutex
	state          string
	Main           string // the main agent's own state when it differs from the row's ("": the row's)
	requests       string // the pending requests' JSON
	Claude         bool   // the Claude chat is listed in worktree.ps (it has had a turn)
	codex          bool   // so is the Codex chat
	Title, Preview string
	Provider       string // the Claude chat's Claude session ("" before its first message)
	Tabs           []any  // chat tabs beyond the listed chats' (session.tabs.listAll)
	Journal        []any  // the Codex chat's journal rows
}

func NewChats(t *testing.T) *Chats {
	t.Helper()
	o := &Chats{Fake: orcarttest.New(t), state: "done", Title: "Refactor the parser", Preview: "Done: tests pass.", requests: "[]", Claude: true, codex: true, Provider: ChatUUID}
	o.trees()
	o.Fake.Handle("agentSession.history", func(p map[string]any) any {
		o.mu.Lock()
		defer o.mu.Unlock()
		page := map[string]any{"fence": 3, "working": false, "epoch": "ep-1", "items": []any{},
			"liveCursor": map[string]any{"epoch": "ep-1", "sequence": 0}}
		switch p["sessionId"] {
		case ChatID:
			if o.Provider == "" {
				return map[string]any{"ok": true, "page": page}
			}
			return map[string]any{"ok": true, "page": page, "providerSession": map[string]any{"key": "session_id", "id": o.Provider}}
		case CodexID:
			page["items"] = o.Journal
			page["liveCursor"] = map[string]any{"epoch": "ep-1", "sequence": len(o.Journal) * 2}
			return map[string]any{"ok": true, "page": page, "providerSession": map[string]any{"key": "session_id", "id": CodexThread}}
		}
		return orcarttest.Fail{Code: "agent_session_identity_required"}
	})
	o.Fake.Handle("agentSession.options", func(map[string]any) any {
		return map[string]any{"current": map[string]any{"permissionMode": "accept-edits", "effort": "high", "model": "opus"}}
	})
	o.Fake.Handle("agentSession.currentRequests", func(p map[string]any) any {
		o.mu.Lock()
		defer o.mu.Unlock()
		marker := map[string]any{"version": "v1"}
		if p["version"] != "v1" {
			return map[string]any{"marker": marker, "json": "", "nextCursor": 0, "restart": true}
		}
		return map[string]any{"marker": marker, "json": o.requests, "nextCursor": nil}
	})
	o.Fake.Handle("session.tabs.listAll", func(map[string]any) any {
		o.mu.Lock()
		defer o.mu.Unlock()
		return map[string]any{"snapshots": []any{map[string]any{"worktree": "repo::/w/app", "tabs": o.Tabs}}}
	})
	for _, m := range []string{"agentSession.send", "agentSession.cancel", "agentSession.setOption",
		"agentSession.respondToApproval", "agentSession.respondToQuestion"} {
		o.Fake.Handle(m, func(map[string]any) any { return map[string]any{"ok": true, "value": map[string]any{}} })
	}
	o.Fake.Handle("agentSession.reveal", func(p map[string]any) any {
		return map[string]any{"ok": true, "sessionId": p["sessionId"], "workspaceId": "repo::/w/app", "agent": "claude", "readable": true}
	})
	return o
}

func (o *Chats) trees() {
	o.mu.Lock()
	state, main, claude, codex, preview, title := o.state, o.Main, o.Claude, o.codex, o.Preview, o.Title
	o.mu.Unlock()
	if main == "" {
		main = state
	}
	agents := []any{}
	if claude {
		agents = append(agents, map[string]any{"paneKey": "structured-agent-session-" + ChatID + ":aa", "agentType": "claude",
			"state": state, "mainAgent": map[string]any{"state": main}, "conversationName": title,
			"lastAssistantMessage": preview, "updatedAt": 1793850000000})
	}
	if codex {
		agents = append(agents, map[string]any{"paneKey": "structured-agent-session-" + CodexID + ":bb", "agentType": "codex",
			"state": "done", "conversationName": "Fix the build", "updatedAt": 1793850001000})
	}
	agents = append(agents, map[string]any{"paneKey": "tab-1:leaf-1", "agentType": "claude", "state": "done"})
	o.Fake.SetWorktrees(map[string]any{"worktreeId": "repo::/w/app", "path": "/w/app", "branch": "refs/heads/feat",
		"hostId": "local", "parentWorktreeId": "repo::/w/main", "agents": agents})
}

func (o *Chats) Set(state, requests string) {
	o.mu.Lock()
	o.state, o.requests = state, requests
	o.mu.Unlock()
	o.trees()
}

// With changes the fake's chats under its lock, then lists them again.
func (o *Chats) With(change func(o *Chats)) {
	o.mu.Lock()
	change(o)
	o.mu.Unlock()
	o.trees()
}

// ControlsCaps are the status.get capabilities of an Orca whose chats take every control (1.4.277).
var ControlsCaps = []string{"terminal.prompt-delivery.v1", orcart.CapChatRename, orcart.CapChatRewind, orcart.CapAttentionAck}

func (o *Chats) Controls(current map[string]any) {
	o.Fake.SetStatus(map[string]any{"capabilities": ControlsCaps})
	o.Fake.Handle("agentSession.options", func(map[string]any) any {
		o.mu.Lock()
		defer o.mu.Unlock()
		cur := map[string]any{}
		for k, v := range current {
			cur[k] = v
		}
		return map[string]any{"current": cur, "rewind": map[string]any{"supported": true},
			"models": []any{map[string]any{"id": "opus", "label": "Opus", "efforts": []any{"low", "high", "max"}},
				map[string]any{"id": "gpt-6.2-sol", "label": "Sol", "efforts": []any{map[string]any{"value": "low"},
					map[string]any{"value": "xhigh"}, map[string]any{"value": "ultra"}}}}}
	})
	o.Fake.Handle("agentSession.setOption", func(p map[string]any) any { // Orca keeps what it was set to
		o.mu.Lock()
		defer o.mu.Unlock()
		if k, _ := p["key"].(string); k != "" {
			current[k] = p["value"]
		}
		return map[string]any{"ok": true, "value": map[string]any{}}
	})
}
