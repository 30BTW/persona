Read an agent's recent conversation (from agents_list). Tool calls are counted by default. Use this to retrieve conclusions or links from work already done. `turns` defaults to 2, max 10. The result keeps the newest text.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["machine", "session_id"],
  "properties": {
    "machine": {
      "type": "string"
    },
    "session_id": {
      "type": "string",
      "description": "full id or its first 8 characters"
    },
    "turns": {
      "type": "integer"
    },
    "include_tools": {
      "type": "boolean",
      "default": false,
      "description": "Show individual tool calls and errors."
    },
    "max_bytes": {
      "type": "integer",
      "default": 9000,
      "description": "Positive values are clamped to 256–40000 UTF-8 bytes."
    }
  }
}
```
