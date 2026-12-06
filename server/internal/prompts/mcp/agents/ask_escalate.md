Hand routed cards to the owner only for owner-only decisions (secrets, spending, deletion, outward messages, irreversible or goal changes); otherwise use interaction_answer. Exactly one ID: todo_id (supervisor/main, all waiting cards), or interaction_id (reviewer, taskless card). Give reason/recommend; do not ask twice.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["reason"],
  "properties": {
    "links": {
      "type": "array",
      "maxItems": 4,
      "items": {
        "type": "object",
        "required": [
          "label",
          "url"
        ],
        "properties": {
          "label": {
            "type": "string"
          },
          "url": {
            "type": "string"
          }
        }
      }
    },
    "link": {"type": "string", "description": "Legacy URL"},
    "todo_id": {
      "type": "string",
      "description": "task ID from the supervision message"
    },
    "interaction_id": {
      "type": "string",
      "description": "routed card ID for a card without a task"
    },
    "reason": {
      "type": "string",
      "description": "what the user must decide and why, in their language"
    },
    "recommend": {
      "type": "string",
      "description": "recommended option label or short advice"
    },
    "why_owner": {
      "type": "string",
      "enum": ["irreversible", "visible_to_others", "priority", "acceptance", "only_owner_knows"],
      "description": "with push grading, irreversible, visible_to_others and only_owner_knows push; others wait in Needs you"
    },
    "p0": {
      "type": "boolean",
      "description": "true if the user must act now; pushes even with push grading"
    }
  }
}
```
