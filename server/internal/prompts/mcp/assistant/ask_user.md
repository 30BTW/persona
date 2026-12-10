{{if .Sota}}Ask multiple-choice questions. Use internal scope for execution choices; owner calls need why_owner or owner_action. Never ask for secrets or infer consent. Await a receipt; with wait=false, end the turn. Never default outward, spending, personal or irreversible actions.{{else}}Ask multiple-choice questions. Use decision_scope=internal for execution choices or advice. The designated supervisor answers for Assistant. Unanswered internal asks grant no authority. Owner decisions need why_owner or owner_action. With owner_action=personal_unlock, the owner acts in their app. Never ask for passwords or private keys. Owners may type answers. Default wait=true holds, new input withdraws, and queued input can release the turn after two minutes. With wait=false, end without guessing. One receipt reports answer, cancellation, or expiry even after restart. Wait up to two hours or until deadline. Never default outward, spending, personal, or irreversible actions.{{template "shared/mcp_language" .}}{{end}}

```json
{
  "type": "object",
  "required": ["questions"],
  "properties": {
    "decision_scope": {
      "type": "string",
      "enum": ["internal", "owner"],
      "description": "{{if .Sota}}Who should decide.{{else}}Supply decision rights for each call.{{end}}"
    },
    "why_owner": {
      "type": "string",
      "enum": ["priority", "acceptance", "only_owner_knows", "visible_to_others", "irreversible"],
      "description": "{{if .Sota}}For owner questions only.{{else}}Owner-only reason. Omit for internal questions.{{end}}"
    },
    "owner_action": {
      "type": "string",
      "enum": ["personal_unlock", "login", "second_factor", "experience_check", "spending"],
      "description": "{{if .Sota}}Owner only. No credentials.{{else}}Owner-only action. Omit for internal questions. No credentials.{{end}}"
    },
    "wait": {
      "type": "boolean",
      "description": "{{if .Sota}}False delivers a receipt later.{{else}}False returns now and sends the receipt here.{{end}}"
    },
    "deadline": {
      "type": "string",
      "description": "{{if .Sota}}Delay or RFC3339 (1m–30d). Needs reversible and a recommendation.{{else}}Duration or RFC 3339, 1 minute to 30 days ahead. Requires reversible and recommend per question.{{end}}"
    },
    "reversible": {
      "type": "boolean",
      "description": "{{if .Sota}}Required for defaults. False for external sends, deletion, spending or production changes.{{else}}Must be true to take the default. False for deletion, external sends, spending, or production changes.{{end}}"
    },
    "context_view": {
      "type": "object",
      "description": "{{if .Sota}}Read-only View (32 KiB max) with plain-text fallback. No HTML, input or actions.{{else}}Read-only UI v14 View (32 KiB max) for tables, metrics, charts, diagrams or formulas. Require plain-text fallback and a self-contained question. No html, pages, inputs, model or actions.{{end}}",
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
            "description": "short label, ≤12 chars"
          },
          "multiSelect": {
            "type": "boolean"
          },
          "recommend": {
            "type": "string",
            "description": "{{if .Sota}}Option label required with deadline.{{else}}Recommended option label. Required with deadline.{{end}}"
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
