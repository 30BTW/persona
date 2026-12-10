{{if .Sota}}Find coding Agents by state, project, or machine. Results include machine, session_id, pending interaction IDs and recent activity. `done` covers 24h. Let Agents with ultracode enabled work without nudges.{{else}}Coding agents running on the user's computers (herdr) with state: needs_you (awaiting answer/approval), working, unread (finished, unseen), idle; done = finished in last 24h; muted = muted snapshot agents (both include work conclusion when known). Each line gives machine, session_id, project, title, last update and last message, plus launcher=, usage_limit (with resets_at when known; agent_switch moves it), and ultracode=on/off (omitted = unknown; on = multi-agent workflow, wait without nudging). Faster and more accurate than ssh + herdr. Output stays head+tail bounded (default 9000 bytes) with launcher health lines preserved at the end; paginate with offset/limit.

Indented lines show pending interactions: questions include interaction_id (interaction_answer); approvals are given in the app.{{template "shared/mcp_language" .}}{{end}}

```json
{
  "type": "object",
  "properties": {
    "state": {
      "type": "string",
      "enum": ["active", "needs_you", "working", "unread", "idle", "done", "muted", "archived", "all"],
      "description": "default active = needs_you+working+unread; done = 24h finished; muted = muted snapshot; archived = archived only; all = include archived"
    },
    "machine": {
      "type": "string"
    },
    "query": {
      "type": "string",
      "description": "filter by title / project / directory"
    },
    "limit": {
      "type": "integer"
    },
    "offset": {
      "type": "integer"
    },
    "max_bytes": {
      "type": "integer",
      "default": 9000
    }
  }
}
```
