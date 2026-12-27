Save on-demand facts, project decisions or troubleshooting history. Put standing rules and preferences in MEMORY.md. Safe project notes default to shared within that project. Only approved rulebook entries may be shared globally. Keep personal or sensitive notes private. Never share credentials. Use id to edit or operation_id to retry.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["text"],
  "properties": {
    "text": { "type": "string" },
    "visibility": {"type": "string", "enum": ["private", "shared", "assistant_only", "owner_only", "shared_with_workers"]},
    "title": {"type": "string"},
    "id": {"type": "string"},
    "operation_id": {"type": "string"}
  }
}
```
