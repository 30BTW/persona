Refresh your assigned todo's adaptive UI v14 canvas at meaningful progress, blocker, or verification points, not every turn. Before composing the view, call `todo_decisions` and read the current todo fields (including notes, completion and relationships), decisions, blockers, external observations and its exact `material_revision`; pass that token as `expected_hash`. Do not draft from older facts and fetch only a last-second token: if the material or external observations changed, recompose from a fresh read. The server rejects a stale token and you must read again. The server derives the todo, provenance, and source revision; todo_id is only an optional matching assertion. View <=32 KiB, declarative UI v14 only: no html, pages, secrets, image refs, or row/tile controls. summary is mandatory for text_only/legacy; in text_only do not generate, keeping summary/timeline. Returns {todo_id, stale, updated_at} or the real error.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["view", "summary", "expected_hash"],
  "properties": {
    "todo_id": {"type": "string", "description": "Optional assertion of your currently assigned todo; any other todo is refused."},
    "expected_hash": {"type": "string", "minLength": 1, "description": "The exact material_revision from the todo_decisions snapshot used to compose this view; rejects a rendering based on stale material."},
    "view": {"type": "object", "description": "A single-canvas declarative UI v14 View, <=32 KiB. No html, pages, secret fields, image refs, or row/tile controls."},
    "summary": {"type": "string", "minLength": 1, "description": "Current plain-text conclusion and next step, always available in text_only mode."}
  }
}
```
