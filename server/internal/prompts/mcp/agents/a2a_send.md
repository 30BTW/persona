Send a text request to another Persona session, start a new cross-machine or cross-harness subagent, or supply input on an existing A2A task. Use a new message_id for each message and reuse it on retries. Set machine_id and session_id to message an existing independent peer session; sending to an idle-released assistant conversation wakes it once no user turn is running, subject to wake coalescing, rate limits, and hop limits, whereas other offline sessions are not woken and fail after 10 minutes. Set machine_id and cwd (with optional runtime, channel, launcher, model, effort, speed, capability or permission_mode, defaulting to readonly/plan and capped at your own level) to launch a new subagent on the same or another enrolled computer; launched sessions are folded under your session rather than listed separately. tier is a preset shortcut that fills default runtime/channel/launcher, model, effort and speed (not permission mode); explicit fields override it; a2a_sessions with presets true lists each computer's runnable runtimes, channels, models and preset shortcuts. For a reply set task_id. With wake enabled (the default), questions and results return to your session after your current turn ends. You can stop your turn while waiting.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": [
    "message_id",
    "text"
  ],
  "properties": {
    "machine_id": {
      "type": "string"
    },
    "session_id": {
      "type": "string"
    },
    "task_id": {
      "type": "string"
    },
    "context_id": {
      "type": "string"
    },
    "message_id": {
      "type": "string"
    },
    "text": {
      "type": "string",
      "maxLength": 12000
    },
    "wake": {
      "type": "boolean"
    },
    "cwd": {
      "type": "string"
    },
    "runtime": {
      "type": "string"
    },
    "channel": {
      "type": "string"
    },
    "launcher": {
      "type": "string"
    },
    "model": {
      "type": "string"
    },
    "effort": {
      "type": "string"
    },
    "speed": {
      "type": "string",
      "enum": ["standard", "fast", "ultrafast"]
    },
    "capability": {
      "type": "string",
      "enum": ["readonly", "plan", "workspace", "full"]
    },
    "tier": {
      "type": "string"
    },
    "permission_mode": {
      "type": "string"
    }
  }
}
```
