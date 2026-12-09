Read recent messages (`id` from conversations_list, 8-char prefix OK; `turns` default 2, max 10).{{template "shared/mcp_language" .}}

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
    "mode": {
      "type": "string",
      "enum": ["full", "summary", "final_only"]
    },
    "include_tools": {
      "type": "boolean",
      "default": false
    },
    "max_bytes": {
      "type": "integer",
      "default": 9000
    }
  }
}
```
