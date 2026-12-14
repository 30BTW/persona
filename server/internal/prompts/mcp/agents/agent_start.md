Start a development Agent with a directory and first prompt. Returns the session ID. A failed launcher check may move the Agent and its home-relative path. The receipt names the machine. Claude-family launchers use bypassPermissions.

Send to the existing Agent, or replace it via task_plan `continues`. Separate work needs distinct_from. `todo_id` links a supervised task. A unique accessible `todo_…` in the prompt does the same.

{{if .CollaborationRoles}}Choose a worker role handle in `tier`, or omit it to use the default role. Persona tries its ordered fallbacks on the selected computer. Set `model`, `effort` or `speed` only for an explicit user request.{{else}}Pick `runtime`/`channel` with optional model, effort, speed, capability or `tier` shortcut; Persona resolves against that computer's catalog and refuses mismatches with alternatives.{{end}}

For parallel work, worktree.branch has the machine engine create a visible checkout; never ask the Agent to run git worktree add. Existing branches are checked out, new ones start at the workspace HEAD, one checked out elsewhere is refused.

Claude Code only: `secret_env` maps variable names to secret references (`op://vault/item/field`), never values. Values under 16 bytes are refused: put non-secrets (account names) in the prompt. The owner approves first. Only this Agent gets them, and the receipt lists grant status. Tell it the names, never ask it to print values.

Give `ultracode: true` for a large task spanning many files or needing several review angles. Claude Code runs substantial steps as a multi-agent workflow: slower and costlier; off for small work. Never write "ultracode" into the prompt instead. Requires Claude Code 2.1.284+ on a current node; otherwise it starts without it and says so. After confirmation, agents_list shows `ultracode=on`. If organization policy keeps the conversation read-only, the call is refused: do not retry.{{template "shared/mcp_language" .}}

`wait_seconds` observes up to 50 seconds after dispatch and appends `Inline observation` JSON: `completed` (this input's `reply`), `question` (pending `interaction_id`), or `timeout`/`cancelled`/`unavailable`/`interrupted`/`failed`, with known input/session ids. It never answers questions, accepts tasks, resends or cancels work; normal supervision/`task_review` applies. Older nodes may time out instead of returning an unrelated reply.

```json
{
  "type": "object",
  "required": [
    "cwd",
    "prompt"
  ],
  "properties": {
    "distinct_from": {
      "type": "array",
      "items": {
        "type": "object",
        "required": ["todo_id", "reason"],
        "additionalProperties": false,
        "properties": {
          "todo_id": {"type": "string"},
          "reason": {"type": "string"}
        }
      }
    },
    "wait_seconds": {
      "type": "integer",
      "minimum": 0,
      "description": "0/omitted: normal receipt"
    },
    "pool": {
      "type": "string",
      "description": "id or alias; picks the computer; a named machine must be in it"
    },
    "machine": {
      "type": "string",
      "description": "required without pool"
    },
    "cwd": {
      "type": "string",
      "description": "abs path or ~/…; with worktree, a directory of the repo to branch from"
    },
    "prompt": {
      "type": "string"
    },
    "todo_id": {
      "type": "string",
      "description": "existing supervised todo"
    },
    "agent_notes": {{template "shared/agent_notes_schema" .}},
    "skip_project_memory": {
      "type": "boolean",
      "description": "default false; true skips project/direction memory in prompt"
    },
    "attachments": {
      "type": "array",
      "maxItems": 8,
      "items": { "type": "string" },
      "description": "abs paths of chat files/images; copied and appended with mentions updated; others refused"
    },
{{if not .CollaborationRoles}}    "runtime": {
      "type": "string",
      "description": "claude, codex, agy, etc."
    },
{{end}}{{if not .CollaborationRoles}}    "channel": {
      "type": "string"
    },
{{end}}    "capability": {
      "type": "string",
      "enum": ["readonly", "plan", "workspace", "full"]
    },
{{if not .CollaborationRoles}}    "launcher": {
      "type": "string",
      "description": "legacy alias"
    },
{{end}}    "secret_env": {
      "type": "object",
      "maxProperties": 8,
      "additionalProperties": { "type": "string" }
    },
    "ultracode": {
      "type": "boolean"
    },
    "agy_mode": {
      "type": "string",
      "enum": ["boost", "goal", "teamwork"],
      "description": "agy only; empty: none"
    },
    "worktree": {
      "type": "object",
      "description": "engine-made worktree of cwd's repo",
      "required": [
        "branch"
      ],
      "properties": {
        "branch": {
          "type": "string",
          "description": "branch to check out"
        }
      }
    },
{{if .CollaborationRoles}}
    "role_pipeline": {"type": "object", "description": "enabled, stages[{role,prompt}]"},
{{end}}
    "tier": {
      "type": "string",
      "description": "{{if .CollaborationRoles}}{{if eq .Lang "ja"}}派遣する協力ロールのハンドル。省略すると既定のロールを使う。{{else if eq .Lang "en"}}Worker collaboration role handle. Omit to use the default role.{{else}}派发角色的句柄，省略时使用默认角色。{{end}}{{else}}preset shortcut; explicit launcher/model/effort/speed override{{end}}"
    },
    "host": {
      "type": "string",
      "description": "agy (companion) or enabled engine"
    },
    "speed": {
      "type": "string",
      "enum": ["standard", "fast", "ultrafast"],
      "description": "standard default; Codex fast/ultrafast, Claude fast"
    },
    "effort": {
      "type": "string"
    },
    "model_aliases": {"type":"object","description":"New Claude Code terminal session only: sonnet_model, haiku_model, opus_model, fable_model, subagent_model → concrete IDs; omitted inherit.","additionalProperties":{"type":"string"}},
    "model": {
      "type": "string",
      "description": "id or alias"
    }
  }
}
```
