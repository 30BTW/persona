Message another conversation; waits for a running turn or 2 min of user quiet. Replies use this tool. Few hops per user message (main: no cap; a wake-up resets; a first reply adds none). Past the rate it queues: the result says when. Ack or FYI only: wake false. Policy refusal: don't retry. Owner-verbatim words to main: start with them. Handing on a user request: set quote (free once). Name to-dos and tasks by title, not id.{{template "shared/mcp_language" .}}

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
    }
  }
}
```
