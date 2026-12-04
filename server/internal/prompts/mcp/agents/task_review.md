Record a supervision verdict. accepted closes after delivery gate; user_check needs owner Pass. accepted(done): checks for every done_when; uncovered scope: needs_user or deferred_scope + follow_up_todo_id. Confirm findings first. needs_user: headline, recommend, why_owner, options, cost_of_waiting. parked: reason, waiting_on, evidence; queryable status: prefer evidence.watch (kind: watch, read-only), else a short timer-only wait. Non-main reviewers: accept/cancel only. Rules: persona-work references/task-review.md.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["todo_id", "verdict"],
  "properties": {
    "todo_id": {
      "type": "string",
      "description": "task todo id"
    },
    "verdict": {
      "type": "string",
      "enum": ["accepted", "rework", "needs_user", "parked", "cancelled", "findings"]
    },
    "owner_cancel_decision_id": {
      "type":"string"
    },
    "findings_review": {
      "type": "object",
      "description": "read or confirm findings",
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
              "follow_up_todo_id":{"type":"string"},
              "follow_up_todo_ids":{"type":"array","items":{"type":"string"}},
              "needs_user_todo_id":{"type":"string","description":"needs_user child"},
              "wait_target":{"type":"string"},
              "done_evidence":{"type":"string","description":"proof"},
              "owner_drop_decision_id":{"type":"string","description":"drop decision id"}
            }
          }
        }
      }
    },
    "rework_kind": {
      "type": "string",
      "enum": ["external_input", "substantive_new", "repeated_error", "low_roi_edge"],
      "description": "rework kind"
    },
    "checks": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["criterion", "met"],
        "properties": {
          "criterion": {"type": "string"},
          "met": {"type": "boolean"},
          "evidence": {"type": "string", "description": "proof or gap"},
          "artifacts": {"type":"array","maxItems":8,"description":"checked artifacts","items":{"type":"object","required":["kind"],"properties":{"kind":{"type":"string","enum":["pr","file","image","url","deploy"]},"url":{"type":"string"},"machine_id":{"type":"string"},"path":{"type":"string"},"label":{"type":"string"},"head_oid":{"type":"string"},"build":{"type":"string"}}}}
        }
      }
    },
    "note": {
      "type": "string",
      "description": "{{if eq .Lang "en"}}rework: Agent instructions (English); else note{{else if eq .Lang `ja`}}rework は Agent への指示（日本語）、他はメモ{{else}}rework: Agent instructions (Chinese); else note{{end}}"
    },
    "outcome": {
      "type": "string",
      "enum": ["done", "cannot"],
      "description": "default done"
    },
    "headline": {
      "type": "string",
      "maxLength": 120
    },
    "reason": {
      "type": "string",
      "description": "one sentence"
    },
    "evidence_detail": {
      "type": "string",
      "maxLength": 2000
    },
    "visual_evidence": {
      "type": "object",
      "description": "collapsed visual proof",
      "properties": {
        "screenshots": {"type": "array", "maxItems": 4, "items": {"type": "object"}},
        "metrics": {"type": "array", "maxItems": 8, "items": {"type": "object"}},
        "links": {"type": "array", "maxItems": 4, "items": {"type": "object"}}
      }
    },
    "waiting_on": {
      "type": "string",
      "enum": ["someone_else", "external_event", "date"],
      "description": "parked (req)"
    },
    "until": {
      "type": "string",
      "description": "duration/RFC3339"
    },
    "link": {
      "type": "string"
    },
    "recommend": {
      "type": "string"
    },
    "why_owner": {
      "type": "string",
      "enum": ["irreversible", "visible_to_others", "priority", "acceptance", "only_owner_knows"],
      "description": "owner reason"
    },
    "options": {
      "type": "array",
      "minItems": 2,
      "maxItems": 4,
      "items": {
        "type": "object",
        "required": ["label", "leads_to"],
        "properties": {
          "label": {"type": "string", "description": "button label"},
          "leads_to": {"type": "string", "maxLength": 80, "description": "effect"},
          "follow_up_message": {
            "type": "object",
            "required": ["channel", "identity", "target", "text"],
            "properties": {
              "channel": {"type": "string", "enum": ["larkcli"]},
              "identity": {"type": "string", "enum": ["bot"]},
              "target": {"type": "string"},
              "text": {"type": "string"}
            },
            "description": "bot send on pick"
          }
        }
      },
      "description": "recommended first"
    },
    "cost_of_waiting": {
      "type": "string",
      "maxLength": 80
    },
    "question_quote": {
      "type": "string",
      "description": "verbatim Agent question"
    },
    "can_wait": {
      "type": "boolean",
      "description": "defer to briefing"
    },
    "deadline": {
      "type": "string",
      "description": "needs reversible"
    },
    "also_done": {
      "type": "array",
      "maxItems": 6,
      "items": {"type": "string"},
      "description": "extra work"
    },
    "withdraw_needs_user": {
      "type": "boolean",
      "description": "close silently"
    },
    "user_check": {
      "type": "boolean",
      "description": "owner Pass required"
    },
    "deferred_scope": {
      "type": "string",
      "maxLength": 600,
      "description": "deferred scope"
    },
    "follow_up_todo_id": {
      "type": "string",
      "description": "follow-up for deferred_scope"
    },
    "reversible": {
      "type": "boolean",
      "description": "recommend undoable"
    },
    "evidence": {
      "type": "object",
      "required": ["kind", "target", "wake", "next_actor"],
      "properties": {
        "kind": {
          "type": "string",
          "enum": ["person_reply", "merge_review", "external_event", "date", "watch"],
          "description": "wait kind"
        },
        "target": {"type": "string", "maxLength": 200, "description": "wait target"},
        "wake": {"type": "string", "maxLength": 600, "description": "change ending wait"},
        "next_actor": {"type": "string", "enum": ["external", "owner"], "description": "owner: use needs_user"},
        "url": {"type": "string", "maxLength": 2000, "description": "PR/MR or event URL"},
        "interaction_id": {"type": "string", "maxLength": 200, "description": "pending request id"},
        "pr_event": {
          "type": "string",
          "enum": ["merged", "terminal", "terminal_or_review"],
          "description": "PR wake"
        },
        "watch": {
          "type": "object",
          "required": ["machine", "command", "trigger"],
          "properties": {
            "machine": {"type": "string"},
            "command": {"type": "string", "maxLength": 4096},
            "interval_s": {"type": "integer", "minimum": 60, "default": 300},
            "timeout_s": {"type": "integer", "minimum": 1, "maximum": 120, "default": 30},
            "trigger": {"type": "string", "enum": ["exit_code", "changed", "match"]},
            "exit_code": {"type": "integer", "enum": [0, 1]},
            "match": {"type": "string", "maxLength": 2048}
          },
          "description": "Prefer read-only status checks: {machine: computer, command: gh run view 42 --json status, trigger: changed}"
        },
        "deploy_contains": {
          "type": "object",
          "description": "wake on deploy",
          "required": ["environment", "repository", "commit"],
          "properties": {
            "environment": {"type": "string", "enum": ["local_hub"]},
            "repository": {"type": "string", "enum": ["nwverse/persona"]},
            "commit": {"type": "string", "pattern": "^[0-9a-fA-F]{40}$"}
          }
        },
        "contact": {
          "type": "object",
          "required": ["channel", "url", "sender", "sent_at", "request", "status"],
          "properties": {
            "channel": {"type": "string", "maxLength": 100},
            "url": {"type": "string", "maxLength": 2000, "description": "sent-message URL"},
            "sender": {"type": "string", "maxLength": 200},
            "sent_at": {"type": "string", "format": "date-time", "description": "sent time"},
            "request": {"type": "string", "maxLength": 600},
            "status": {"type": "string", "enum": ["sent"]}
          },
          "description": "sent request"
        },
        "ready": {"type": "boolean", "enum": [true], "description": "PR ready"},
        "reply": {
          "type": "object",
          "required": ["source", "brand", "app_id", "account_open_id", "person_open_id", "chat_id", "thread_id", "request_message_id"],
          "properties": {
            "source": {"type": "string", "enum": ["larkcli"]},
            "brand": {"type": "string", "enum": ["feishu", "lark"]},
            "app_id": {"type": "string"},
            "account_open_id": {"type": "string"},
            "person_open_id": {"type": "string", "description": "expected person"},
            "chat_id": {"type": "string"},
            "thread_id": {"type": "string", "description": "topic id"},
            "request_message_id": {"type": "string"}
          },
          "description": "exact lark-cli ids"
        }
      },
      "description": "parked: prefer kind=watch for queryable config, releases, CI, PRs or approvals"
    }
  }
}
```
