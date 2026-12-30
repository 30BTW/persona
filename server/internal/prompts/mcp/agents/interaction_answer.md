{{if .Sota}}Routed cards only. Answer with exact text/labels, or allow/deny with reason (finish_silent=true closes supervision silently). Owner handles secrets, outward messages, spending, irreversible actions, trust/Bypass.{{else}}Answer a routed card (including routed internal assistant cards; never your own or a non-routed assistant card). Use wake-up IDs (maintenance session_id may be empty). Prefer answer_items over answers: exact question with label(s), terminal choice, or free text if optionless. Permissions/plans use allow and reason (saved as task decisions). Owner handles secrets, outward sends, spending, irreversible and trust/Bypass approvals (ask_escalate). Set finish_silent=true to also close supervision silently.{{template "shared/mcp_language" .}}{{end}}

```json
{
  "type": "object",
  "required": ["machine", "session_id", "interaction_id"],
  "properties": {
    "machine": {
      "type": "string",
      "description": "{{if .Sota}}From agents_list.{{else}}from agents_list{{end}}"
    },
    "session_id": {
      "type": "string",
      "description": "{{if .Sota}}ID or 8-char prefix.{{else}}id or 8-char prefix{{end}}"
    },
    "interaction_id": {
      "type": "string",
      "description": "{{if .Sota}}Card ID.{{else}}card id{{end}}"
    },
    "answer_items": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["question", "options"],
        "additionalProperties": false,
        "properties": {
          "question": { "type": "string" },
          "options": {
            "type": "array",
            "minItems": 1,
            "items": { "type": "string" }
          }
        }
      }
    },
    "answers": {
      "type": "object",
      "description": "{{if .Sota}}Legacy; exclusive with answer_items.{{else}}legacy; never with answer_items{{end}}"
    },
    "allow": {
      "type": "boolean",
      "description": "{{if .Sota}}Allow or deny permission/plan.{{else}}allow/deny permission/plan{{end}}"
    },
    "reason": {
      "type": "string",
      "description": "{{if .Sota}}Saved as task decision.{{else}}saved as task decision{{end}}"
    },
    "finish_silent": {
      "type": "boolean",
      "description": "{{if .Sota}}Also close supervision silently.{{else}}also close supervision silently{{end}}"
    },
    "finish_summary": {
      "type": "string",
      "description": "{{if .Sota}}Audit summary for finish_silent.{{else}}silent summary (defaults to reason){{end}}"
    }
  }
}
```
