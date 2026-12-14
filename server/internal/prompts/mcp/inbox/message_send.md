Send IM text (not CLI/ask_user). Approval or oc_ bot-group grant; never switches identity. Reuse idempotency_key; verify uncertain. Optional brief fields feed pre-send checks. {{template "shared/visible_write_entities" .}} {{template "shared/visible_write_im" .}}{{template "shared/mcp_language" .}}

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
    "idempotency_key": { "type": "string", "minLength": 1, "maxLength": 200 },
    "msg_type": { "type": "string", "enum": ["notify", "ask", "reply", "handoff", "announce"] },
    "single_ask": { "type": "string", "maxLength": 500 },
    "source_facts": { "type": "array", "items": { "type": "string" }, "maxItems": 20 },
    "prior_thread_ref": { "type": "string", "maxLength": 200 },
    "allow_long": { "type": "boolean" }
  },
  "required": ["channel", "target", "text", "idempotency_key"],
  "additionalProperties": false
}
```
