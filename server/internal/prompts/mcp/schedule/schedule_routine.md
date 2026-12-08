Create/edit routine (`id`: list_followups). `time` (+`weekdays`) or 5-field `cron` in user's zone (>=5m; aliases; 0/7=Sun, Vixie OR; no seconds/@every/TZ=; check next runs).

Inherits Main launcher/model/effort (or `tier`); keeps permission mode. `fresh_each_run: true`: new chat/run + state note. `todo_id`: supervised to-do (""=clear; checks progress from run 2, asks on stalls). `page_id`: dashboard page (1/page, immutable, >=60m; no push/inbox/report/todo_id; draft until Keep). Create/edit run directly on explicit owner request this turn (`user_requested: true`, server-verified) or audited in `autonomous`; else phone card (75s, pending); pause (`enabled: false` alone)/`delete_routine`: no card.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "todo_id": {
      "type": "string",
      "description": "supervised to-do"
    },
    "page_id": {
      "type": "string",
      "description": "pg_ page (immutable, <=1/h; no push/inbox/report/todo_id)"
    },
    "fresh_each_run": { "type": "boolean" },
    "user_requested": {
      "type": "boolean",
      "description": "server-verified; owner asked this turn"
    },
    "id": {
      "type": "string"
    },
    "title": {
      "type": "string"
    },
    "prompt": {
      "type": "string"
    },
    "time": {
      "type": "string",
      "description": "HH:MM (24h)"
    },
    "weekdays": {
      "type": "array",
      "items": {
        "type": "integer",
        "minimum": 1,
        "maximum": 7
      },
      "description": "1=Mon-7=Sun; omit=daily"
    },
    "cron": {
      "type": "string",
      "description": "5-field cron or @hourly/@daily/@weekly/@monthly/@yearly"
    },
    "enabled": {
      "type": "boolean"
    },
    "report": {
      "type": "boolean",
      "description": "daily north-star lines"
    },
    "push": {
      "type": "string",
      "enum": ["every", "asked"],
      "description": "asked = watches only (default); every = push each run"
    },
    "inbox": {
      "type": "string",
      "enum": ["off", "worthy", "every"],
      "description": "off (default)/worthy/every"
    },
    "inbox_source": {
      "type": "string",
      "maxLength": 24,
      "description": "label (\"\"=Scheduled Tasks; omit=keep)"
    },
    "inbox_folder": {
      "type": "string",
      "description": "folder, e.g. Work/Briefs (\"\"=default; omit=keep)"
    },
    "delivery": {
      "type": ["object", "null"],
      "description": "Feishu thread anchor for results (ids from context); omit=DM",
      "required": ["channel", "chat_id", "thread_id"],
      "properties": {
        "channel": { "type": "string", "enum": ["feishu"] },
        "chat_id": { "type": "string", "description": "oc_ chat id" },
        "thread_id": { "type": "string", "description": "omt_ thread or om_ root" }
      }
    },
    "run_if": {
      "type": ["object", "null"],
      "description": "owner-approved pre-run shell check (0 runs/1 skips; null removes)",
      "properties": {
        "command": {"type": "string", "maxLength": 4096},
        "timeout_s": {"type": "integer", "minimum": 1, "maximum": 60, "default": 30},
        "on_error": {"type": "string", "enum": ["run", "skip"], "default": "run"}
      },
      "required": ["command"],
      "additionalProperties": false
    },
    "until": {
      "type": ["string", "null"],
      "description": "RFC3339 or 30m/2h/1d; null clears"
    },
    "launcher": {
      "type": "string",
      "description": "own launcher; empty=Main"
    },
    "model": {
      "type": "string",
      "description": "model id; empty=default"
    },
    "effort": {
      "type": "string",
      "enum": ["low", "medium", "high", "xhigh", "max"]
    },
    "tier": {
      "type": "string",
      "description": "preset from 模型档位; replaces launcher/model/effort"
    }
  }
}
```
