{{if .Sota}}Schedule one wake; matching replies wake early. Discover schedule_routine for repetition or overrides.

```json
{
  "type": "object",
  "required": ["at", "prompt"],
  "properties": {
    "at": {"type": "string", "description": "RFC3339 or 30m/2h/1d."},
    "prompt": {"type": "string"},
    "title": {"type": "string"},
    "wake_on": {
      "type": "object",
      "required": ["source", "chat"],
      "properties": {
        "source": {"type": "string", "enum": ["lark", "larkx", "larkcli", "whatsapp"]},
        "chat": {"type": "string"},
        "thread": {"type": "string"},
        "from": {"type": "array", "items": {"type": "string"}, "description": "Senders; required for groups."}
      }
    },
    "push": {"type": "string", "enum": ["every", "asked"], "description": "Defaults to every."},
    "user_requested": {"type": "boolean", "description": "User asked this turn (verified)."}
  },
  "additionalProperties": false
}
```{{else}}Wake later; `new_conversation: true`: own chat. Wakes reset hops <=1/10m. `at`: RFC3339 or 30m/2h/1d. `every`: 5m-7d (once; never chain) or 5-field `cron` in user's zone (>=5m; aliases; 0/7=Sun, day OR; check next runs). `until`: no bare clock time.

Inherits Main launcher/model/effort; overrides need own chat; permission mode unchanged. `fresh_each_run: true`: new chat/run + state note.

Recurring supervised work: `todo_id` (omit=keep, ""=clear; one-shots refuse). From run 2 progress = new answers/tool calls (not waits/repeats), criterion changes or reports; long stalls ask Change approach / Keep waiting even with `push: asked`; `stall_policy: keep_waiting` requires `waiting_kind=external` (<=72h). Recurring (`every`/`cron`/one-off promotion/recurring edit) needs a phone card (75s, pending) unless explicitly asked this turn (`user_requested: true`, server-verified) or audited in `autonomous`; one-offs: no card.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["prompt"],
  "properties": {
    "todo_id": { "type": "string" },
    "stall_policy": {
      "type": "string",
      "enum": ["ask", "keep_waiting"],
      "description": "ask (default)/keep_waiting; needs todo_id"
    },
    "fresh_each_run": { "type": "boolean" },
    "user_requested": {
      "type": "boolean",
      "description": "server-verified; owner asked this turn"
    },
    "at": {
      "type": "string",
      "description": "when; every first run after one interval"
    },
    "every": {
      "type": "string",
      "description": "repeat interval, e.g. 30m"
    },
    "cron": {
      "type": "string",
      "description": "5-field cron, e.g. */30 9-18 * * 1-5"
    },
    "prompt": {
      "type": "string"
    },
    "tags": { "type": "array", "items": { "type": "string", "maxLength": 64 }, "maxItems": 16, "description": "Trim; dedupe in order; omit=keep, []=clear." },
    "title": {
      "type": "string"
    },
    "new_conversation": { "type": "boolean" },
    "wake_on": {
      "type": "object",
      "description": "one-off: wake on a chat reply, else at `at`",
      "required": ["source", "chat"],
      "properties": {
        "source": { "type": "string", "enum": ["lark", "larkx", "larkcli", "whatsapp"] },
        "chat": { "type": "string" },
        "thread": { "type": "string", "description": "larkcli topic id" },
        "from": {
          "type": "array",
          "items": { "type": "string" },
          "description": "user ids/names (required in groups)"
        }
      }
    },
    "push": {
      "type": "string",
      "enum": ["every", "asked"],
      "description": "asked=watches only (recurring default); every=push/run (one-shot default); omit=keep"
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
      "description": "folder (\"\"=default; omit=keep)"
    },
    "delivery": {
      "type": "object",
      "description": "Feishu result thread (ids from context); omit=DM",
      "required": ["channel", "chat_id", "thread_id"],
      "properties": {
        "channel": { "type": "string", "enum": ["feishu"] },
        "chat_id": { "type": "string", "description": "oc_ chat id" },
        "thread_id": { "type": "string", "description": "omt_ thread or om_ root" }
      }
    },
    "until": {
      "type": ["string", "null"],
      "description": "RFC3339 or 30m/2h/1d; null clears"
    },
    "tier": { "type": "string", "description": "role; replaces launcher/model/effort" },
    "launcher": {
      "type": "string",
      "description": "own launcher; \"\"=Main, omit=keep"
    },
    "model": {
      "type": "string",
      "description": "\"\"=default; omit=keep"
    },
    "effort": {
      "type": "string",
      "enum": ["low", "medium", "high", "xhigh", "max"]
    }
  }
}
```{{end}}
