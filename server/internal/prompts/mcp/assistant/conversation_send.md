Message another conversation; queues behind a running turn or 2m quiet. Hops few per user message (main uncapped; wake resets; first reply none). Ack/FYI only: wake false. Policy refusal: no retry. Owner-verbatim words to main: start with them. Forward a user request: quote (free once). Name to-dos/tasks by title, not id.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["id", "text"],
  "properties": {
    "id": {
      "type": "string",
      "description": "id or 8-char prefix"
    },
    "text": {
      "type": "string"
    },
    "quote": {
      "type": "string",
      "description": "\"latest\" (this turn), a message id or the user's exact words"
    },
    "wake": {
      "type": "boolean",
      "description": "false: read with the next turn"
    },
    "wake_by": {
      "type": "string",
      "description": "30m/4h/1d or RFC3339 (1m-6d); wake once if unread"
    }
  }
}
```
