Register a durable wait for this Agent's own task, then end the turn instead of polling. Use it for an external result, not a short sleep, owner decision or work still doable now. The hub checks without a model and resumes this exact session on a hit, timeout, repeated watch failure or cancellation; timeout also notifies the supervisor. Ordinary stalled nudges are suppressed while active. Give exactly one condition: `watch`, `url` with `pr_event`, or `deploy_contains`. For `watch`, omit `machine` for this Agent's computer or use its registered id/name/UID; unknown values are refused at admission. Watches keep the existing approval rules and run at least 60 seconds apart. Repeating the call returns the active registration.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["reason"],
  "properties": {
    "reason": {"type": "string", "minLength": 1, "maxLength": 200, "description": "What external result is awaited, in one sentence."},
    "until": {"type": "string", "description": "Timeout as a duration such as 30m, 2h or 1d, or an RFC 3339 time; 1h by default, 1m–30d."},
    "target": {"type": "string", "maxLength": 200, "description": "Optional name of the person, system or object being awaited."},
    "watch": {
      "type": "object",
      "description": "A read-only command observation. Its first changed result establishes the baseline; match and exit_code=0 require a successful command.",
      "required": ["command", "trigger"],
      "properties": {
        "machine": {"type": "string", "description": "Optional; defaults to the calling Agent's computer. Registered id, display name or node UID."},
        "command": {"type": "string", "minLength": 1, "maxLength": 4096},
        "interval_s": {"type": "integer", "minimum": 60, "maximum": 2592000, "description": "Defaults to 300."},
        "timeout_s": {"type": "integer", "minimum": 1, "maximum": 120, "description": "Defaults to 30."},
        "trigger": {"type": "string", "enum": ["exit_code", "changed", "match"]},
        "exit_code": {"type": "integer", "enum": [0, 1], "description": "For exit_code; defaults to 0. Other exit statuses are execution failures."},
        "match": {"type": "string", "minLength": 1, "maxLength": 2048, "description": "Literal output text for trigger=match."}
      },
      "additionalProperties": false
    },
    "url": {"type": "string", "description": "PR/MR URL for pr_event."},
    "pr_event": {"type": "string", "enum": ["merged", "terminal", "terminal_or_review"], "description": "Required with url. Support depends on the existing provider; terminal_or_review requires GitHub."},
    "deploy_contains": {
      "type": "object",
      "description": "Wait until the running local hub build contains a full commit. Only local_hub / nwverse/persona is accepted.",
      "required": ["environment", "repository", "commit"],
      "properties": {
        "environment": {"type": "string", "const": "local_hub"},
        "repository": {"type": "string", "const": "nwverse/persona"},
        "commit": {"type": "string", "minLength": 40, "maxLength": 40, "pattern": "^[0-9a-fA-F]{40}$"}
      },
      "additionalProperties": false
    }
  },
  "additionalProperties": false
}
```
