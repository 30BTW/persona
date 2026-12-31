"" clears; waiting_kind clears waiting_on; [] clears after. outward_reply: HTTPS/RFC3339, 24h unless promised. id + one ask_* fact; ask_superseded may retire.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["id"],
  "properties": {
    "depth": {"type": "string", "description": "quick/deep"},
    "id": {"type": "string"},
    "ask_valid": {"type": "string"},
    "ask_unknown": {"type": "string"},
    "ask_superseded": {"type": "string"},
    "title": {"type": "string"},
    "notes": {"type": "string"},
    "due": {"type": "string"},
    "remind": {"type": "string", "description": "Future time/30m/2h/1d."},
    "priority": {"type": "string", "enum": ["high", "normal", "low"]},
    "project": {"type": "string"},
    "audience": {"type": "string", "description": "human/autonomous."},
    "direction_id": {"type": "string"},
    "transfer_supervision": {"type": "boolean"},
    "conversation_id": {"type": "string"},
    "waiting_kind": {"type": "string", "description": "owner_decision/owner_action/external."},
    "waiting_on": {"type": "string", "maxLength": 500},
    "part_of": {"type": "string"},
    "after": {"type": "array", "items": {"type": "string"}},
    "outward_reply": {
      "type": "object",
      "required": ["topic_url", "sent_url", "text", "sent_at"],
      "properties": {
        "topic_url": {"type": "string"},
        "sent_url": {"type": "string"},
        "text": {"type": "string"},
        "sent_at": {"type": "string"},
        "due_at": {"type": "string"},
        "promise": {"type": "boolean"}
      }
    }
  }
}
```
