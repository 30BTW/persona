Hand routed cards to the owner only for owner-only decisions (secrets, spending, deletion, outward messages, irreversible or goal changes); otherwise use interaction_answer. Exactly one of todo_id or interaction_id. Ordinary owner decisions need reason, recommend, prior_decision (or none) and new_context; personal action, secret and form cards are exempt. Do not ask twice.{{template "shared/mcp_language" .}}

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
    "link": {"type": "string"},
    "todo_id": {
      "type": "string"
    },
    "interaction_id": {
      "type": "string"
    },
    "reason": {
      "type": "string",
      "description": "what the owner must decide"
    },
    "recommend": {
      "type": "string",
      "description": "recommended choice; required for ordinary decisions"
    },
    "prior_decision": {
      "type": "string",
      "description": "earlier owner position and date, or \"none\""
    },
    "new_context": {
      "type": "string",
      "description": "what changed or why the prior decision does not cover this"
    },
    "why_owner": {
      "type": "string",
      "enum": ["irreversible", "visible_to_others", "priority", "acceptance", "only_owner_knows"]
    },
    "p0": {
      "type": "boolean",
      "description": "act now"
    }
  }
}
```
