Find deferred Persona tools and their schemas. Use `query` (returns compact summaries within 8 KiB; set `full: true` for full schemas) or exact `names` (full schemas); default 5 tools, max 10. With neither, returns the group index (within 6 KiB). Stable groups: agents, tasks, todo, knowledge, conversations, schedule, inbox, mail, lark, github, imessage, files, repositories, resources, a2a, spaces, phone, health, computer, machines, meeting, subscriptions, voice, places, decisions, settings, workspace, dispatch, orca, assistant, other. Call matches via `persona_tool_call`; call advertised core tools directly.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "query": {
      "type": "string",
      "description": "Words or tool-name fragment for ranking."
    },
    "names": {
      "type": "array",
      "items": {
        "type": "string"
      },
      "description": "Exact tool names to fetch full schemas for."
    },
    "limit": {
      "type": "integer",
      "minimum": 1,
      "maximum": 10,
      "description": "Max tools; default 5, capped at 10."
    },
    "full": {
      "type": "boolean",
      "description": "Return full schemas (default: true for names, false for query)."
    }
  },
  "additionalProperties": false
}
```
