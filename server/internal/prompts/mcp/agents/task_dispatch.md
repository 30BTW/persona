{{if .Sota}}One coding task.{{if .CollaborationRoles}} `role_pipeline`: handoffs/review.{{end}} Find `task_plan` for splits, deps, resume or approvals.{{else}}Delegate one task to a coding Agent under Persona supervision.{{if .CollaborationRoles}} Use `role_pipeline` for handoffs/review.{{end}} For owner approvals, dependencies, multiple tasks, or advanced settings, discover `task_plan`.{{end}}{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["title", "prompt", "readonly", "user_requested"],
  "properties": {
    "title": {"type": "string"},
{{if .Sota}}    "todo_id": {"type": "string", "minLength": 1},
    "started_why": {"type": "string", "description": "Why you initiated this."},
{{end}}    "direction_id": {"type": "string"},
{{if .CollaborationRoles}}    "prompt": {"type": "string", "description": "Instructions; match role's `brief: outcome` (goal/audience/decisions/red lines/acceptance/Skills only) or `brief: guided` (steps allowed)."},
    "machine": {"type": "string", "description": "Omit=auto."},
    "cwd": {"type": "string"{{if not .Sota}}, "description": "Project path."{{end}}},
    "tier": {"type": "string"{{if not .Sota}}, "description": "Role handle."{{end}}},
    "role_pipeline": {"type": "object", "description": "{enabled:true,stages:[{role,prompt,kind?,parallel_roles?}]}"},
    "readonly": {"type": "boolean"{{if not .Sota}}, "description": "Read-only."{{end}}},
    "workspace": {"type": "string", "enum": ["new", "existing", "none"], "description": "new/existing cwd/none."},
    "done_when": {"type": "array", "maxItems": 6, "items": {"type": "string"}, "description": "{{if .Sota}}Observable checks for writes.{{else}}Done criteria.{{end}}"},
    "goal": {"type": "string", "description": "{{if .Sota}}Intended effect and known baseline; required on reads.{{else}}Read-only outcome.{{end}}"},
    "user_requested": {"type": "boolean", "description": "User asked this turn."}
{{else}}    "prompt": {"type": "string", "description": "Instructions, context and limits."},
    "machine": {"type": "string", "description": "Omit for automatic placement."},
    "cwd": {"type": "string"{{if not .Sota}}, "description": "Project path; required for new or existing checkouts."{{end}}},
    "tier": {"type": "string"{{if not .Sota}}, "description": "Preset or collaboration role."{{end}}},
    "readonly": {"type": "boolean"{{if not .Sota}}, "description": "True for research or review with no shared changes."{{end}}},
    "workspace": {"type": "string", "enum": ["new", "existing", "none"], "description": "Isolate a checkout, reuse cwd, or skip Git checkout."},
    "done_when": {"type": "array", "maxItems": 6, "items": {"type": "string"}, "description": "Checkable completion criteria."},
    "goal": {"type": "string", "description": "{{if .Sota}}Intended effect and known baseline; required on reads.{{else}}Outcome for read-only work.{{end}}"},
    "user_requested": {"type": "boolean", "description": "The user asked this turn; verified by Persona."}
{{end}}  },
  "additionalProperties": false
}
```
