Review only your direct task_plan workers. accepted closes after evidence checks: exactly one check per done_when, all met=true with nonblank evidence; missing/duplicate/unknown/unmet criteria are refused before writes. cancelled closes task and Agent; no checks required. rework states gaps in note/checks: repeated_error/low_roi_edge/omitted kind cap at 2 stalled rounds; external_input/substantive_new cap at 10 total. Prefer accepting met criteria over low-value churn. needs_user supplies reason/recommend to your supervisor, never directly to the owner. Confirm findings before closing.{{template "shared/proposal_follow_up" .}}{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": [
    "todo_id",
    "verdict"
  ],
  "additionalProperties": false,
  "properties": {
    "delivery_review_key": {"type":"string","description":"Latest changed-delivery re-review request key"},
    "links": {
      "type": "array",
      "maxItems": 4,
      "items": {
        "type": "object",
        "required": [
          "label",
          "url"
        ],
        "properties": {
          "label": {
            "type": "string"
          },
          "url": {
            "type": "string"
          }
        }
      }
    },
    "link": {"type":"string"},
    "todo_id": {
      "type": "string",
      "description": "the worker's task id, as the supervision message and task_plan's answer give it"
    },{{if .CoveredByTask}}
    "covered_by_todo_id": {"type":"string","description":"Optional: another open task already actively carrying the remaining work. Works with accepted or parked; records the worker as covered by it, sends no postponement card, and wakes you for a look-back when the covering task closes or is cancelled."},{{end}}
    "verdict": {
      "type": "string",
      "enum": ["accepted", "rework", "needs_user", "cancelled", "findings"]
    },
    "findings_review": {
      "type": "object",
      "description": "verdict=findings: omit to read; supply the displayed version to confirm and record dispositions without moving task state.",
      "required": ["version"],
      "properties": {
        "version": {"type":"integer","minimum":1},
        "dispositions": {
          "type":"array",
          "items": {
            "type":"object",
            "required":["id"],
            "properties": {
              "id":{"type":"string"},
              "follow_up_todo_id":{"type":"string","description":"Single supervised to-do for the exact next action in done_when (legacy)."},
              "follow_up_todo_ids":{"type":"array","items":{"type":"string"},"description":"Supervised to-dos splitting the next action; bind via part_of, done_when, or explicit next-action reference in title/notes. Exclusive with follow_up_todo_id."},
              "needs_user_todo_id":{"type":"string","description":"Child to-do whose needs_user card reason is the exact next action."},
              "wait_target":{"type":"string","description":"May match one park evidence target."},
              "done_evidence":{"type":"string","description":"Resolution evidence; the exact next action must be in done_when or a completed bound follow-up. Becomes the supervisor check."},
              "owner_drop_decision_id":{"type":"string","description":"Owner's manual 'Drop investigation finding <id>?' or 'Drop investigation findings <id>, <id>?' decision with reason."}
            }
          }
        }
      }
    },
    "rework_kind": {
      "type": "string",
      "enum": ["external_input", "substantive_new", "repeated_error", "low_roi_edge"],
      "description": "rework, optional: external_input (external review/conflict/owner input; skips 2-round stalled cap), substantive_new (prior gap fixed, new defect found; resets stalled cap), repeated_error/low_roi_edge (default when omitted; cap 2 stalled, 10 total)"
    },
    "note": {
      "type": "string",
      "description": "rework: what is missing, written to the worker; accepted and cancelled: one line of why"
    },
    "checks": {
      "type": "array",
      "maxItems": 6,
      "items": {
        "type": "object",
        "required": ["criterion", "met"],
        "additionalProperties": false,
        "properties": {
          "criterion": {"type": "string", "description": "one of the task's done_when"},
          "met": {"type": "boolean"},
          "evidence": {"type": "string", "description": "what shows it, or what is missing"}
        }
      },
      "description": "each done_when with whether it is met, and the evidence"
    },
    "reason": {
      "type": "string",
      "description": "needs_user: one sentence on what is to be decided"
    },
    "recommend": {
      "type": "string",
      "description": "needs_user: the option you recommend"
    }
  }
}
```
