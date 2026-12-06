Refresh your assigned todo's adaptive UI v14 canvas at meaningful progress, blocker, or verification points, not every turn. The server derives the todo, provenance, and source revision; todo_id is only an optional matching assertion. View <=32 KiB, declarative UI v14 only: no html, pages, secrets, image refs, or row/tile controls. summary is mandatory for text_only/legacy; in text_only do not generate, keeping summary/timeline. Returns {todo_id, stale, updated_at} or the real error.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["view", "summary"],
  "properties": {
    "todo_id": {"type": "string", "description": "Optional assertion of your currently assigned todo; any other todo is refused."},
    "view": {"type": "object", "description": "A single-canvas declarative UI v14 View, <=32 KiB. No html, pages, secret fields, image refs, or row/tile controls."},
    "summary": {"type": "string", "minLength": 1, "description": "Current plain-text conclusion and next step, always available in text_only mode."}
  }
}
```
