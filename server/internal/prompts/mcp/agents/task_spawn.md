Start a separate Agent for part of your supervised task, in your directory. It joins the same to-do and supervisor. Use this scoped tool for work within your assignment. The child inherits your launch defaults{{if not .InheritSpawnDefaults}} unless you select a collaboration role or override its model, effort, or speed{{end}}. Permissions cannot exceed yours. Unknown permissions stay read-only. The receipt identifies the child{{if not .InheritSpawnDefaults}} and records its launch{{end}}. Ask your supervisor about uncertain starts before retrying.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "title": {
      "type": "string",
      "description": "Short title for this part of the existing task"
    },
    "prompt": {
      "type": "string",
      "description": "Self-contained assignment within the current task; include what evidence to return"
    }{{if not .InheritSpawnDefaults}},
    "tier": { "type": "string", "description": "Collaboration role handle, such as fast or review" },
    "model": { "type": "string", "description": "Explicit model override" },
    "effort": { "type": "string", "description": "Explicit reasoning effort override" },
    "speed": { "type": "string", "description": "Explicit execution speed override" }{{end}}
  },
  "required": ["title", "prompt"],
  "additionalProperties": false
}
```
