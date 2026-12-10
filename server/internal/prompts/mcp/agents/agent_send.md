{{if .Sota}}Send a message or user attachment to an existing Agent. Resume it with `resume` and `resume_why`; discover `agent_send_advanced` for new work, handoffs, approvals, or waits.

```json
{
  "type": "object",
  "required": ["machine", "session_id", "text"],
  "properties": {
    "machine": {"type": "string"},
    "session_id": {"type": "string"},
    "text": {"type": "string"},
    "resume": {"type": "boolean"},
    "resume_why": {"type": "string", "description": "Reason shown to the user."},
    "attachments": {"type": "array", "maxItems": 8, "items": {"type": "string"}, "description": "Absolute paths of attachments from this conversation."}
  },
  "additionalProperties": false
}
```{{else}}Send the user's request; busy Agents may queue it. Resume stopped Agents with resume and resume_why, including unknown stops; user/exit stops need the owner's Resume. Give task unless it has your open task. Full contexts compact first. Use agent_start for unrelated work; ask_user if unsure. Unused branches start on first send. /exit or /quit stops and keeps the tab. Only the owner closes other chats' Agents.

For dialog_open, retry with dismiss_notice only when Enter alone closes the notice. For permissions and pickers, tell the user or use interaction_answer.

Give task for new work, with done_when in text. Your task keeps its title and updates criteria; a changed scope restarts user_check. Other titles or owners are refused. Failed sends create no task. Omit task for replies; blank fields are omitted. Same-feature follow-ups use this Agent, not a new task.

Use `handoff` for your stopped to-do. A node ack starts its result wait. Resume a stopped Agent onto its own to-do with `todo_id` (never `task`); a done to-do reopens after owner confirmation.

`wait_seconds` observes up to 50s after dispatch, inline JSON: `completed` (this input's `reply`), `question` (pending `interaction_id`), `timeout`/`cancelled`/`unavailable`/`interrupted`/`failed`, known input/session ids. It never answers questions, accepts tasks, resends or cancels. `task_review` supervision applies. Older nodes time out, never an unrelated reply.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["machine", "session_id", "text"],
  "properties": {
    "communication_scope": {"type":"object","description":"Main-only approval request; no dispatch"},
    "communication_authorization_id": {"type":"string"},
    "wait_seconds": {
      "type": "integer",
      "minimum": 0,
      "description": "0/omitted: normal receipt"
    },
    "machine": {
      "type": "string"
    },
    "session_id": {
      "type": "string"
    },
    "text": {
      "type": "string"
    },
    "inbox_item": {
      "type": "string",
      "description": "Inbox ID to link to the task. Omit to skip linking."
    },
    "resume": {
      "type": "boolean",
      "description": "resume this stopped agent with its context, text as its first message"
    },
    "resume_why": {
      "type": "string",
      "description": "shown to the user"
    },
    "todo_id": {
      "type": "string",
      "description": "with resume: the stopped Agent's open unassigned or done to-do to re-link (done reopens after owner confirmation); omit for task adoption"
    },
    "dismiss_notice": {
      "type": "boolean",
      "description": "Press Enter first to close a notice that only says \"Enter to continue\" (no options). Any other dialog still refuses the send."
    },
    "attachments": {
      "type": "array",
      "maxItems": 8,
      "items": { "type": "string" },
      "description": "absolute paths of pictures/files the user gave in this conversation (Claude Code path or app attachment); copied to the agent, appended to its message with mentions updated; others refused"
    },
    "handoff": {
      "type": "object",
      "required": ["todo_id", "receiving_todo_id", "head", "check", "until"],
      "additionalProperties": false,
      "properties": {
        "todo_id": { "type": "string" },
        "receiving_todo_id": { "type": "string" },
        "head": { "type": "string", "description": "Full candidate commit ID" },
        "check": { "type": "string" },
        "until": { "type": "string", "description": "Duration or RFC 3339 deadline" }
      }
    },
    "task": {
      "type": ["object", "null"],
      "description": "new work: make it your supervised task first (main or a lead); null for a reply",
      "additionalProperties": false,
      "properties": {
        "title": {
          "type": "string",
          "description": "{{if eq .Lang "en"}}the task in a short line (English, under 20 characters){{else if eq .Lang "ja"}}短いタスク名（日本語、20文字未満）{{else}}the task in a short line (Chinese, under 20 characters){{end}}"
        },
        "done_when": {
          "type": "array",
          "maxItems": 6,
          "items": { "type": "string" },
          "description": "results you can check when it says it is done (a PR merged, a sheet's link, what the live system answers)"
        },
        "expect_minutes": {
          "type": "integer",
          "description": "how long it should take from now; longer without progress counts as stuck"
        }
      }
    }
  }
}
```{{end}}
