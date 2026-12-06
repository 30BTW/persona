Ask multiple-choice questions with explicit decision rights. Use decision_scope=internal for execution choices or advice. The designated supervisor wakes and answers for Assistant. Owner decisions need why_owner or owner_action. For a personal unlock, use owner_action=personal_unlock. The owner acts in their app. Never ask for passwords or private keys. Owners may type answers. With wait=true (default), a new user message withdraws the question. Queued input can release the turn after two minutes. With wait=false, return and end the turn without guessing. One receipt reports answer, cancellation, or expiry even after restart. Wait up to two hours, or until deadline. Unanswered internal questions grant no authority. Owner deadline defaults require reversible=true and a recommend per question. Outward, spending, personal, and irreversible actions never take defaults.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["questions"],
  "properties": {
    "decision_scope": {
      "type": "string",
      "enum": ["internal", "owner"],
      "description": "Internal questions go to a supervisor. Supply decision rights on every call."
    },
    "why_owner": {
      "type": "string",
      "enum": ["priority", "acceptance", "only_owner_knows", "visible_to_others", "irreversible"],
      "description": "Owner-only reason. Omit for internal questions."
    },
    "owner_action": {
      "type": "string",
      "enum": ["personal_unlock", "login", "second_factor", "experience_check", "spending"],
      "description": "Owner-only action. Omit for internal questions. No credentials."
    },
    "wait": {
      "type": "boolean",
      "description": "True holds the turn. False returns immediately and delivers the receipt in this conversation."
    },
    "deadline": {
      "type": "string",
      "description": "Duration (30m, 4h) or RFC 3339, 1 minute to 30 days ahead. Requires reversible and a recommend per question."
    },
    "reversible": {
      "type": "boolean",
      "description": "Can the deadline default be undone? False for deletion, external sends, spending, or production changes."
    },
    "context_view": {
      "type": "object",
      "description": "Read-only UI v14 View (32 KiB max) for tables, metrics, charts, diagrams or formulas. Requires a plain-text fallback. Keep the question answerable on its own. No html, pages, inputs, model or actions.",
      "required": ["fallback"],
      "properties": {"fallback": {"type": "string", "minLength": 1, "maxLength": 2000}}
    },
    "questions": {
      "type": "array",
      "minItems": 1,
      "maxItems": 4,
      "items": {
        "type": "object",
        "required": ["question", "options"],
        "properties": {
          "question": {
            "type": "string"
          },
          "header": {
            "type": "string",
            "description": "short label, ≤12 chars"
          },
          "multiSelect": {
            "type": "boolean"
          },
          "recommend": {
            "type": "string",
            "description": "Recommended option label. Required with deadline."
          },
          "options": {
            "type": "array",
            "minItems": 2,
            "maxItems": 4,
            "items": {
              "type": "object",
              "required": ["label"],
              "properties": {
                "label": {
                  "type": "string"
                },
                "description": {
                  "type": "string"
                }
              }
            }
          }
        }
      }
    }
  }
}
```
