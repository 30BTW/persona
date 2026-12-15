{{if .Sota}}Multiple-choice only. Internal for execution choices. Owner needs why_owner or owner_action; owner decisions also need prior_decision, new_context and recommend. Never seek secrets or infer consent. Await receipt. End turn if wait=false. Never default external, spending, personal or irreversible actions. Task acceptance/visual checks use task_review(needs_user)+visual_evidence with todo_id. Refuses task-linked output checks.{{else}}Multiple choice. The supervisor decides internal execution. Silence grants nothing. Owner decisions need why_owner or owner_action; personal_unlock is an in-app action. Never ask for credentials. Non-action owner decisions need prior_decision, new_context and recommend per question. wait=true (default) holds; new input withdraws and queued input may release after two minutes; wait=false returns now. Never default outward, spending, personal or irreversible actions. Task acceptance/visual checks use task_review(needs_user)+visual_evidence; output-inspection asks are refused.{{template "shared/mcp_language" .}}{{end}}

```json
{
  "type": "object",
  "required": ["questions"],
  "properties": {
    "todo_id": {
      "type": "string"
    },
    "decision_scope": {
      "type": "string",
      "enum": ["internal", "owner"]
    },
    "why_owner": {
      "type": "string",
      "enum": ["priority", "acceptance", "only_owner_knows", "visible_to_others", "irreversible"]
    },
    "owner_action": {
      "type": "string",
      "enum": ["personal_unlock", "login", "second_factor", "experience_check", "spending"]
    },
    "prior_decision": {
      "type": "string",
      "description": "owner decision and date or \"none\""
    },
    "new_context": {
      "type": "string",
      "description": "what changed or was not covered"
    },
    "wait": {
      "type": "boolean"
    },
    "deadline": {
      "type": "string",
      "description": "{{if .Sota}}Delay or RFC3339.{{else}}Duration or RFC3339, 1m–30d; needs reversible and recommend.{{end}}"
    },
    "reversible": {
      "type": "boolean",
      "description": "{{if .Sota}}Defaults need true. False for external sends, deletion, spending, production changes.{{else}}True permits the default; false for deletion, external sends, spending or production changes.{{end}}"
    },
    "context_view": {
      "type": "object",
      "description": "{{if .Sota}}Read-only view with fallback.{{else}}Read-only view (≤32 KiB) with plain-text fallback; no HTML or inputs.{{end}}",
      "required": ["fallback"],
      "properties": {"fallback": {"type": "string", "minLength": 1, "maxLength": 2000}}
    },
    "questions": {
      "type": "array",
      "minItems": 1,
      "maxItems": 4,
      "items": {
        "type": "object",
        "required": ["question", "options"],
        "properties": {
          "question": {
            "type": "string",
            "description": "{{if eq .Lang "ja"}}1〜2文の見出し。回答のキー。{{else if eq .Lang "en"}}Headline in 1–2 sentences. Used as the answer key.{{else}}用一到两句话写标题，作为答案键。{{end}}"
          },
          "body": {
            "type": "string",
            "maxLength": 16384,
            "description": "{{if eq .Lang "ja"}}複数行の下書きや理由。UTF-8で最大16 KiB、NUL不可。{{else if eq .Lang "en"}}Multiline draft or rationale. Up to 16 KiB UTF-8 without NUL.{{else}}多行草稿或理由。UTF-8 最多 16 KiB，禁用 NUL。{{end}}"
          },
          "body_format": {
            "type": "string",
            "description": "{{if eq .Lang "ja"}}markdown で装飾。その他はプレーンテキスト。{{else if eq .Lang "en"}}Use markdown for formatting. Other values mean plain text.{{else}}用 markdown 排版，其余值按纯文本处理。{{end}}"
          },
          "header": {
            "type": "string",
            "description": "≤12 chars"
          },
          "multiSelect": {
            "type": "boolean"
          },
          "recommend": {
            "type": "string",
            "description": "Option label."
          },
          "options": {
            "type": "array",
            "minItems": 2,
            "maxItems": 4,
            "items": {
              "type": "object",
              "required": ["label"],
              "properties": {
                "label": {
                  "type": "string"
                },
                "description": {
                  "type": "string"
                },
                "grants_execute": {
                  "type": "boolean",
                  "description": "{{if .Sota}}Set true only on the owner's explicit choice to unlock a read-only task's writable continuation; never for spending, outward writes or irreversible actions.{{else}}Only for explicit owner consent to continue a read-only task with writes. Spending, personal unlocks, outward writes and irreversible actions still need separate approval.{{end}}"
                }
              }
            }
          }
        }
      }
    }
  }
}
```
