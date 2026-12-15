Send with phone approval, a clear subject and plain text. Replies set in_reply_to to the original Message-ID and append it to space-separated references. Attach only same-account mail_read files. Confirm files and all recipients separately. Never retry uncertain sends. Use verified names/links, no repeated IDs. If unnamed, give role + ID once. Explain jargon. Keep exact IDs for logs, search or on request.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "account_id": {
      "type": "string"
    },
    "to": {"$ref": "#/$defs/list"},
    "cc": {"$ref": "#/$defs/list"},
    "bcc": {"$ref": "#/$defs/list"},
    "attachments": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "account_id": {"type": "string"},
          "mailbox": {"type": "string"},
          "uid": {"type": "integer", "minimum": 1},
          "attachment_id": {"type": "string"},
          "filename": {"type": "string"}
        },
        "required": ["account_id", "mailbox", "uid", "attachment_id", "filename"],
        "additionalProperties": false
      }
    },
    "subject": {"type": "string"},
    "text": {"type": "string"},
    "html": {"type": "string"},
    "in_reply_to": {"type": "string"},
    "references": {"type": "string"}
  },
  "required": ["account_id", "to", "subject", "text"],
  "$defs": {
    "list": {
      "type": "array",
      "items": {
        "type": "object",
        "properties": {
          "name": {"type": "string"},
          "email": {"type": "string"}
        },
        "required": ["email"]
      }
    }
  },
  "additionalProperties": false
}
```
