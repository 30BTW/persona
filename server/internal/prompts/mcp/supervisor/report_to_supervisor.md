Report to the Persona assistant that handed you this task and reviews it (your supervisor), not the user: a decision you need (question), stuck (blocked), finished with evidence per acceptance criterion (done), or progress on a long task. It reads within minutes and answers or redirects you by message. Only for a task Persona supervises; elsewhere nobody receives it and it says so. Do not use it for every small step; ask the user what only the user can decide. A question that does not block you can use `urgent: false`: nobody is woken, the owner sees it in the next briefing under "Can wait" (or it is sent urgently if no briefing is on), and answers in your chat.

Omitted criteria keep their state. Pending resets a criterion. Updates persist immediately and reach the supervisor for review.{{template "shared/mcp_language" .}}

For a to-do handoff, copy handoff_receipt from the request and report the head or artifact_ref you checked. Use done with the result and evidence, or blocked for a failed check. The report goes to the originating to-do’s supervisor.

Use phase waiting and wait_state for unmet criteria awaiting an actor, PR, issue, CI, deployment or a time window. Unobserved external waits default to a 2h recheck; prefer an approved blocked watch. If only suggested manual checks or an unobserved page remain, use kind done and phase done. Omit wait_state and put follow-ups in text or evidence. A non-waiting phase clears the wait. Use delivery_pr for the actual delivery PR. Verify merge and deployment independently.

```json
{
  "type": "object",
  "required": ["kind", "text"],
  "properties": {
    "kind": {
      "type": "string",
      "enum": ["progress", "question", "blocked", "done"]
    },
    "text": {
      "type": "string",
      "description": "what you report, in a few lines: the question with its options, what blocks you, what you did"
    },
    "evidence": {
      "type": "array",
      "maxItems": 8,
      "items": { "type": "string" },
      "description": "links, command output, file paths that show it (a PR, CI, a screenshot)"
    },
    "phase": {
      "type": "string",
      "enum": ["preparing", "working", "waiting", "reviewing", "done"]
    },
    "watch": {
      "type": "object",
      "required": ["condition", "until", "target", "wake"],
      "description": "blocked reports only: park your own task with a bounded command watch; same risk admission and owner approval as task_review",
      "properties": {
        "condition": {"type": "object", "required": ["machine", "command", "trigger"], "properties": {
          "machine": {"type": "string"}, "command": {"type": "string", "maxLength": 4096},
          "interval_s": {"type": "integer", "minimum": 60, "default": 300},
          "timeout_s": {"type": "integer", "minimum": 1, "maximum": 120, "default": 30},
          "trigger": {"type": "string", "enum": ["exit_code", "changed", "match", "match_any", "match_regex"]},
          "exit_code": {"type": "integer", "enum": [0, 1]}, "match": {"type": "string", "maxLength": 2048, "description": "{{template "shared/watch_match" .}}"},
          "match_any": {"type":"array","items":{"type":"string"}},
          "match_regex": {"type":"string","description":"Go RE2"}
        }},
        "until": {"type": "string"}, "target": {"type": "string"}, "wake": {"type": "string"}
      }
    },
    "wait_state": {
      "type": "object",
      "required": ["waiting_on", "wait_target", "reason"],
      "properties": {
        "waiting_on": { "type": "string", "enum": ["user", "external", "dependency", "date"] },
        "wait_target": {
          "type": "object",
          "required": ["ref"],
          "properties": {
            "kind": { "type": "string", "enum": ["todo", "pr", "issue", "chat", "url", "time"] },
            "ref": { "type": "string", "description": "exact reference, or a name if kind is omitted" },
            "summary": { "type": "string" }
          }
        },
        "reason": { "type": "string" },
        "until": { "type": "string", "description": "RFC 3339 time, when known" }
      }
    },
    "delivery_pr": { "type": "string", "description": "full URL of the bound or owned delivery PR" },
    "head": {
      "type": "string",
      "description": "A collaboration pipeline stage only: the full 40- or 64-character commit SHA this stage produced (implement) or checked (review). A review must name the exact commit the implementing stage reported."
    },
    "artifact_ref": {
      "type": "string",
      "description": "A collaboration pipeline stage only: a verifiable reference to what this stage hands on (a path, PR, issue or document)."
    },
    "verdict": {
      "type": "string",
      "enum": ["pass", "changes"],
      "description": "A review stage only: pass the exact commit, or changes with every blocking problem in evidence."
    },
    "handoff_receipt": {
      "type": "object",
      "required": ["todo_id", "id", "check"],
      "additionalProperties": false,
      "properties": {
        "todo_id": { "type": "string" },
        "id": { "type": "string" },
        "head": { "type": "string", "description": "the handoff's commit head, when it has one" },
        "artifact_ref": { "type": "string", "description": "the handoff's artifact_ref, for a non-code gate" },
        "check": { "type": "string" }
      }
    },
    "findings": {
      "type":"array",
      "description":"Only for a task started with multi_issue_report: true. On done/blocked, list actionable findings, or [] if none are new. Keep IDs stable across reports.",
      "maxItems":30,
      "items":{
        "type":"object",
        "required":["id","summary","next","source"],
        "properties":{
          "id":{"type":"string","maxLength":48},
          "summary":{"type":"string","maxLength":200},
          "next":{"type":"string","maxLength":200},
          "source":{"type":"string","maxLength":600}
        }
      }
    },
    "criteria": {
      "type": "array",
      "maxItems": 6,
      "description": "only the done_when entries you are updating; does not accept or close the task",
      "items": {
        "type": "object",
        "required": ["number", "state"],
        "properties": {
          "number": { "type": "integer", "minimum": 1, "description": "one-based position in the task's done_when" },
          "state": { "type": "string", "enum": ["pending", "met", "not_met"] },
          "evidence": { "type": "string", "maxLength": 600, "description": "required for met/not_met; command + output, link, or what is missing" },
          "artifacts": {"type":"array","maxItems":8,"description":"Optional proof. PR head_oid/deploy build identify the checked version; live fields are server-only.","items":{"type":"object","required":["kind"],"properties":{"kind":{"type":"string","enum":["pr","file","image","url","deploy"]},"url":{"type":"string"},"machine_id":{"type":"string"},"path":{"type":"string"},"label":{"type":"string"},"head_oid":{"type":"string"},"build":{"type":"string"}}}}
        }
      }
    },
    "step": {
      "type": "integer",
      "description": "the step you are on (progress)"
    },
    "steps": {
      "type": "integer",
      "description": "how many steps there are in all"
    },
    "urgent": {
      "type": "boolean",
      "description": "question only; default true"
    }
  }
}
```
