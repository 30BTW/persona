Submit the event's recap and one suggestion (replaces earlier; runs verbatim only after user confirms). `kind`: `reply` send-ready text in user's voice (no 【…】 blanks; omit unknowns, explain in `note`; Feishu @: `mentions` `{id, name}` + `@name` in `text`, bare `@name` is plain text; sheet/Base `changes`: ref/field/listed value); `agent` new Agent prompt in `text` (opt `machine`, `cwd`); `handoff` to this manager's main, active leader, or linked task chat (`machine`, `session`, note in `text`; processing chat only; no archived/unknown/other-manager targets); `todo` action-led title in `text`, `due` stated deadline only (`2006-01-02` or zoned RFC 3339; omit if unsure), confirming files it; `conclusion` dealt with (`text`, `outcome` `fyi`|`done`). `handback: true` returns confirmation here for user judgment. Include `recap` (≤600 chars: context, progress, blockers), `title` (no chats/people; ignored for mail/docs/PRs/issues), `summary` (1 sentence: state, who waits), `note` (1-2 sentences: findings/evidence), `related` (other item ids). Without `kind`, `follow` awaits the other side: `who` (empty=their reply), `next`, `check_at` (zoned RFC 3339) or `check_in` (e.g. `4h`, `2d`; default `24h`, 30m-14d). `reported` `{text, by}`: one unseen done external action (not plans; `by` `agent`|`assistant`; 1 line ≤120 chars; open items only; deduped). `task_link` (processing chat only, alone or combined): `{action, task_id?, to_task_id?}` to `confirm`/`reject` (`task_id`) or `rebind` (`to_task_id`, opt `task_id`). Handed-off chats pass `item` (open handed items only). Call at end of turn.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "processing_turn": {
      "type": "string"
    },
    "item": {
      "type": "string"
    },
    "kind": {
      "type": "string",
      "enum": ["reply", "agent", "handoff", "conclusion", "todo"]
    },
    "text": {
      "type": "string"
    },
    "note": {
      "type": "string"
    },
    "handback": {
      "type": "boolean"
    },
    "outcome": {
      "type": "string",
      "enum": ["fyi", "done"]
    },
    "recap": {
      "type": "string"
    },
    "reported": {
      "type": "object",
      "required": ["text"],
      "properties": {
        "text": {
          "type": "string"
        },
        "by": {
          "type": "string",
          "enum": ["agent", "assistant"],
          "default": "assistant"
        }
      }
    },
    "title": {
      "type": "string"
    },
    "summary": {
      "type": "string"
    },
    "follow": {
      "type": "object",
      "properties": {
        "who": {
          "type": "string"
        },
        "next": {
          "type": "string"
        },
        "check_at": {
          "type": "string",
          "format": "date-time"
        },
        "check_in": {
          "type": "string"
        }
      }
    },
    "machine": {
      "type": "string"
    },
    "session": {
      "type": "string"
    },
    "cwd": {
      "type": "string"
    },
    "due": {
      "type": "string"
    },
    "related": {
      "type": "array",
      "items": {
        "type": "string"
      }
    },
    "mentions": {
      "type": "array",
      "maxItems": 100,
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["id", "name"],
        "properties": {
          "id": {
            "type": "string"
          },
          "name": {
            "type": "string"
          }
        }
      }
    },
    "task_link": {
      "type": "object",
      "required": ["action"],
      "properties": {
        "action": {
          "type": "string",
          "enum": ["confirm", "reject", "rebind"]
        },
        "task_id": {
          "type": "string"
        },
        "to_task_id": {
          "type": "string"
        }
      }
    },
    "changes": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["ref", "field", "value"],
        "properties": {
          "ref": {
            "type": "string"
          },
          "field": {
            "type": "string"
          },
          "value": {
            "type": "string"
          }
        }
      }
    }
  }
}
```
