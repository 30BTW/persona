Spawn an Agent for part of your assignment in your directory, with the same to-do and supervisor. It inherits launch defaults{{if not .InheritSpawnDefaults}} unless you choose a role or override model, effort, or speed{{end}}. Permissions are capped by yours; unknown permissions stay read-only. The receipt identifies the child{{if not .InheritSpawnDefaults}} and its launch{{end}}. Ask your supervisor before retrying an uncertain start.{{template "shared/mcp_language" .}}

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
