{{if .Sota}}Read an agent (ID from agents_list). For conclusions use summary/final_only. Turns default to 2, max 10.{{else}}Read an agent's recent conversation (from agents_list). Keeps the newest tail; `turns` defaults to 2 (max 10). Use `mode=final_only` or `summary` for conclusions/links.{{template "shared/mcp_language" .}}{{end}}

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
      "description": "full id or 8-char prefix"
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
      "default": false,
      "description": "Show tool calls/errors."
    },
    "max_bytes": {
      "type": "integer",
      "default": 9000,
      "description": "256–40000 UTF-8 bytes."
    }
  }
}
```
