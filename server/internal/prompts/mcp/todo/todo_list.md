Persona to-dos, not Feishu tasks. Open/failed starts by default, due first in local time. Details via todo_get.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "depth": {"type": "string", "enum": ["quick", "deep"], "description": "Owner time: minutes or focused work."},
    "view": {"type": "string", "enum": ["decisions", "digest"], "description": "Main only. Pending cards or current window. Filters: depth, limit."},
    "status": {
      "type": "string",
      "enum": [
        "open",
        "done",
        "all"
      ],
      "description": "Default open."
    },
    "due_before": {
      "type": "string",
      "description": "Due on/before date or datetime; excludes undated."
    },
    "due_after": {
      "type": "string",
      "description": "Due on/after date or datetime; excludes undated."
    },
    "overdue": {
      "type": "boolean"
    },
    "with_agents": {
      "type": "boolean",
      "description": "true: tasks; false: user's own."
    },
    "query": {
      "type": "string",
      "description": "Match title or notes."
    },
    "project": {
      "type": "string",
      "description": "KB project slug/name."
    },
    "kind": {
      "type": "string",
      "enum": [
        "todo",
        "concern"
      ],
      "description": "Both by default."
    },
    "conversation_id": {
      "type": "string",
      "description": "ID or self."
    },
    "waiting_kind": {
      "type": "string",
      "enum": [
        "owner_decision",
        "owner_action",
        "external"
      ]
    },
    "limit": {
      "type": "integer",
      "description": "Default 50, max 200."
    }
  }
}
```
