Wake yourself later with `prompt`; `new_conversation: true` uses its own chat. Wakes reset message hops <=1/10m. `at`: RFC3339 or 30m/2h/1d. For repeats set `every` (5m-7d) once (never chain) or 5-field `cron` in user's zone (>=5m; @hourly/@daily/@weekly/@monthly/@yearly; 0/7=Sun, day OR; check next runs). `until` cannot be a bare clock time.

Inherits Main launcher/model/effort; overrides need own chat; permission mode stays user's. `fresh_each_run: true` starts a new chat each run with state note.

For recurring work on a supervised to-do, pass `todo_id` (don't guess; omit keeps, "" clears; one-shots refuse). From run 2, progress is new Agent answers/tool calls (not waits/repeats), criterion changes or reports; long stalls ask Change approach / Keep waiting even with `push: asked`; `stall_policy: keep_waiting` holds that ask (no signal either) only while the to-do's `waiting_kind` is `external` (quota queue, stock, remote build), up to 72h. Recurring paths (`every`, `cron`, promoting a one-off, or editing a repeating task) run directly only when owner explicitly asked this turn (`user_requested: true`, server-verified); inferred, unattended, or cross-turn calls show a phone confirmation card (75s wait, card stays pending). One-offs need no card.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["prompt"],
  "properties": {
    "todo_id": { "type": "string" },
    "stall_policy": {
      "type": "string",
      "enum": ["ask", "keep_waiting"],
      "description": "needs todo_id; ask (default) or keep_waiting; omit keeps; a new todo_id resets"
    },
    "fresh_each_run": { "type": "boolean" },
    "user_requested": {
      "type": "boolean",
      "description": "true only when owner explicitly asked this turn; server-verified"
    },
    "at": {
      "type": "string",
      "description": "when; with every, first run (default: one interval)"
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
      "type": "string",
      "description": "self-contained instructions"
    },
    "title": {
      "type": "string",
      "description": "short app label"
    },
    "new_conversation": { "type": "boolean" },
    "wake_on": {
      "type": "object",
      "description": "one-off only: wake on reply in chat, else at `at`",
      "required": ["source", "chat"],
      "properties": {
        "source": { "type": "string", "enum": ["larkx", "larkcli"] },
        "chat": { "type": "string" },
        "thread": { "type": "string", "description": "larkcli topic id" },
        "from": {
          "type": "array",
          "items": { "type": "string" },
          "description": "user ids/names; required in groups"
        }
      }
    },
    "push": {
      "type": "string",
      "enum": ["every", "asked"],
      "description": "asked (default for new recurring tasks): notify_user only (watches); every (default for new one-shots): push every run (pass explicitly for briefings). Omit keeps"
    },
    "inbox": {
      "type": "string",
      "enum": ["off", "worthy", "every"],
      "description": "Inbox rows if asked: off (default), worthy (inbox_post), every. Omit keeps"
    },
    "until": {
      "type": ["string", "null"],
      "description": "end time (RFC3339 or 30m/2h/1d); null clears, omit keeps; one-off ignores"
    },
    "tier": { "type": "string", "description": "own chat profile tier; replaces launcher/model/effort" },
    "launcher": {
      "type": "string",
      "description": "own launcher; empty=Main, omit keeps"
    },
    "model": {
      "type": "string",
      "description": "model id; empty=default, omit keeps"
    },
    "effort": {
      "type": "string",
      "enum": ["low", "medium", "high", "xhigh", "max"],
      "description": "thinking effort; empty clears, omit keeps"
    }
  }
}
```
