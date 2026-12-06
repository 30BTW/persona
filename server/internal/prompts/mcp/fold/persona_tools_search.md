Find Persona tools outside the small advertised core set and get their full input schemas. Use a `query` (tool-name fragment or capability words) or exact `names`; default returns up to five ranked tools, at most ten, within 24 KiB. With neither, returns the deterministic group-to-name index (within 6 KiB). Stable groups: agents, tasks, todo, knowledge, conversations, schedule, inbox, mail, lark, github, imessage, files, repositories, resources, a2a, spaces, phone, health, computer, machines, meeting, subscriptions, voice, places, decisions, settings, workspace, dispatch, orca, assistant, other. Every result includes the complete `inputSchema`; then call the tool with `persona_tool_call` using its exact original name. Only session-permitted tools are searchable; advertised core tools are called directly.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "query": {
      "type": "string",
      "description": "Words or a tool-name fragment for ranking."
    },
    "names": {
      "type": "array",
      "items": {
        "type": "string"
      },
      "description": "Exact tool names to fetch schemas for; unknown or duplicate names are skipped."
    },
    "limit": {
      "type": "integer",
      "minimum": 1,
      "maximum": 10,
      "description": "Max tools; default 5, capped at 10."
    }
  },
  "additionalProperties": false
}
```
