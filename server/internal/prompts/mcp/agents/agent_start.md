Start a development Agent with a directory and first prompt. Check machines_list. Returns the session ID. A failed launcher check may move the Agent and its home-relative path. The receipt names the machine. Claude-family launchers and Paseo Auto Accept use bypassPermissions. TRAE CLI takes model and effort overrides. Omp takes no effort.

Send to the existing Agent, or replace it using task_plan with continues. Separate work needs distinct_from (todo_id and reason).

{{if .CollaborationRoles}}Choose a worker role handle in `tier`, or omit it to use the default role. Persona tries its ordered fallbacks on the selected computer. Set `model`, `effort` or `speed` only for an explicit user request.{{else}}Pick `runtime`/`channel` (or legacy `launcher`) with optional `model`, `effort`, `speed`, `capability`, or `tier` shortcut; Persona resolves against that computer's catalog and refuses mismatches with alternatives.{{end}}

For parallel work, worktree.branch uses the machine engine to create a visible checkout. Never ask the Agent to run git worktree add. Existing branches are checked out, new ones start at the workspace HEAD, and a branch checked out elsewhere is refused.

Claude Code only: `secret_env` maps variable names to secret references (e.g. `op://vault/item/field`), never values. The owner approves before launch; values reach only this Agent on a connected computer. The receipt lists the grant status. Tell the Agent the names, never ask it to print values.

Give `ultracode: true` for a large task: one that spans many files or needs checking from several angles (design, tests, review). Claude Code then runs every substantial step as a multi-agent workflow: slower and costlier: off for small work. Do not write the word "ultracode" into the prompt instead. Claude Code 2.1.284+ on a current node only; otherwise it starts without it and the answer says so. Once Claude Code confirms it, agents_list shows `ultracode=on`. In a conversation an organization policy keeps read-only, the call is refused with its reason: do not retry.{{template "shared/mcp_language" .}}

`wait_seconds` observes up to 50 seconds after dispatch, appending `Inline observation` JSON: `completed`(this input's `reply`), `question`(pending `interaction_id`), `timeout`/`cancelled`/`unavailable`/`interrupted`/`failed`, with known input/session ids. Observation never answers questions, accepts tasks, resends or cancels work; normal supervision/`task_review` applies. Older nodes may time out rather than return an unrelated reply.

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
      "description": "pool id or alias; it picks the computer, and a named machine must be in it"
    },
    "machine": {
      "type": "string",
      "description": "required unless pool is given"
    },
    "cwd": {
      "type": "string",
      "description": "absolute path or ~/…; with worktree, a directory of the repository to branch from"
    },
    "prompt": {
      "type": "string"
    },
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
      "description": "runtime (claude, codex, agy, etc.)"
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
      "description": "engine-made worktree of cwd's repository",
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
    "tier": {
      "type": "string",
      "description": "{{if .CollaborationRoles}}{{if eq .Lang "ja"}}派遣する協力ロールのハンドル。省略すると既定のロールを使う。{{else if eq .Lang "en"}}Worker collaboration role handle. Omit to use the default role.{{else}}派发角色的句柄，省略时使用默认角色。{{end}}{{else}}optional preset shortcut; explicit launcher/model/effort/speed override{{end}}"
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
