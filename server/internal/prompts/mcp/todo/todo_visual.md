Refresh your assigned todo's adaptive UI v14 canvas at meaningful progress, blocker, or verification points, not every turn. First call `todo_decisions` and read the current todo fields (notes, completion, relationships), decisions, blockers, external observations and its exact `material_revision`; pass that token as `expected_hash`. Never pair older facts with a last-second token: if material or observations changed, recompose from a fresh read; the server rejects a stale token. The server derives the todo, provenance, and source revision. summary is mandatory for text_only/legacy; in text_only do not generate, keeping summary/timeline. Returns {todo_id, stale, updated_at} or the real error.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["view", "summary", "expected_hash"],
  "properties": {
    "todo_id": {"type": "string", "description": "Optional assertion of your currently assigned todo; any other todo is refused."},
    "expected_hash": {"type": "string", "minLength": 1, "description": "The exact material_revision of the todo_decisions read behind this view; a stale one is rejected."},
    "view": {
      "type": "object",
      "description": "UI v14 View, <=32 KiB: top-level sections, no canvas wrapper. Section items are typed components; rows go only in a table. Minimal: {\"sections\":[{\"items\":[{\"type\":\"text\",\"text\":\"Done\"}]}]}. No html, pages, secrets, image refs, or row/tile controls.",
      "required": ["sections"],
      "properties": {
        "sections": {"type": "array", "items": {"type": "object", "required": ["items"], "properties": {
          "items": {"type": "array", "minItems": 1, "items": {"type": "object", "required": ["type"], "properties": {"type": {"type": "string"}}}}
        }}}
      }
    },
    "summary": {"type": "string", "minLength": 1, "description": "Current plain-text conclusion and next step; text_only shows it."}
  }
}
```
