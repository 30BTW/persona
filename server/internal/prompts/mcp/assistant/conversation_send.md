Message another chat (waits for the current turn to end, with no user-silence delay). Hops capped (main uncapped; wake resets; 1st reply free). Ack/FYI: wake false. Policy refusal: no retry. Quote user words via quote (free once; start main verbatim). Name to-dos/tasks by title.{{template "shared/mcp_language" .}}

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
      "description": "\"latest\", id, or exact user words"
    },
    "wake": {
      "type": "boolean",
      "description": "false: next turn"
    },
    "wake_by": {
      "type": "string",
      "description": "30m/4h/1d or RFC3339 (1m-6d)"
    },
    "priority": {
      "type": "string",
      "enum": ["normal", "urgent", "p0"]
    },
    "interrupt": {
      "type": "boolean"
    }
  }
}
```
