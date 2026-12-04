Send IM text (not CLI/ask_user). Approval or oc_ bot-group grant; never switches identity. Reuse idempotency_key; verify uncertain.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "channel": { "type": "string" },
    "target": { "type": "string", "description": "oc_/ou_/feedId; resolve first." },
    "text": { "type": "string", "minLength": 1 },
    "mentions": { "type": "array", "items": { "type": "object" }, "description": "{user_id(ou_/numeric/all),name}" },
    "reply_to": { "type": "string" },
    "reply_in_thread": { "type": "boolean" },
    "source_account": { "type": "string" },
    "idempotency_key": { "type": "string", "minLength": 1, "maxLength": 200 }
  },
  "required": ["channel", "target", "text", "idempotency_key"],
  "additionalProperties": false
}
```
