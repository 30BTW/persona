Read recent messages. `id` from conversations_list (8-char prefix OK). `turns` defaults to 2, max 10.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["id"],
  "properties": {
    "id": {
      "type": "string"
    },
    "turns": {
      "type": "integer"
    },
    "include_tools": {
      "type": "boolean",
      "default": false,
      "description": "Show tool-call lines."
    },
    "max_bytes": {
      "type": "integer",
      "default": 9000,
      "description": "UTF-8 bytes, max 40000."
    }
  }
}
```
