Archive a coding agent's session (from agents_list) when the user asks to archive or tidy agents: it moves it to Archived in the app, deletes nothing, and agent_unarchive restores it (never remove a session otherwise). Persona also calls the agent's own archive tool where present (Codex); the result reports native: done/pending/unsupported. Without close the agent stays open on its computer. With close its agent and terminal tab are closed too (transcript kept; stopped until resumed): an agent the calling conversation dispatched or supervises (its own sub-agent, the Space lead, a custody ancestor, or the main conversation) closes directly with no phone confirmation; only an agent outside the caller's custody chain asks the user to confirm on the phone first (declined: nothing changes). A busy agent is refused: working, waiting for an answer or background work, and for close also a /loop, queued messages or a serving port. If close fails the session stays archived and open; the result says why — tell the user that, not that it closed. `force: true` cancels and closes an Agent stuck on a terminal confirmation before archiving (as `paseo archive --force`); use only when the user asks; pending permissions and plans are rejected or cancelled, never approved; busy agents, background work, subagents, queued messages, loops and serving ports stay refused; a failed close leaves it visible; force implies close and asks no second card. Not for Persona conversations (conversation_archive).{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["machine", "session_id"],
  "properties": {
    "machine": {
      "type": "string",
      "description": "the machine's id or name, as agents_list shows it"
    },
    "session_id": {
      "type": "string",
      "description": "the agent's session id, or its first 8 characters"
    },
    "force": {
      "type": "boolean",
      "description": "cancel and close a confirmation-blocked Agent before archiving; only when the user asks; never approve its pending request"
    },
    "close": {
      "type": "boolean",
      "description": "close its agent on the computer; direct for agents the caller dispatched or supervises; phone confirmation only for an agent outside the caller's custody chain; default false: archive only"
    }
  }
}
```
