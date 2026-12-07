List independent Persona peer sessions enrolled for A2A communication, optionally on one machine (subagents are excluded from discovery). Use the exact machine_id and session_id when messaging an existing session, or call a2a_send with machine_id and cwd to start a new cross-machine or cross-harness subagent. By default the session list is scoped to the calling conversation's own Space when the caller is in a Space (ordinary main conversations keep the whole peer directory); pass scope "all" to list every scope (privacy filters still apply), or scope "main" for ordinary conversations only. session_limit bounds the returned sessions (default 50, hard max 200); the response is also byte-bounded. With presets true the answer is {sessions, computers}: the computers a2a_send can start a subagent on, yours included, each with its runnable runtimes, channels and models (up to 16 per channel, with remaining count) alongside Agent preset shortcuts (tier); pass machine_id to inspect one computer. The computer catalog projects only channels whose sign-in and health checks are valid (the same failing-launcher health source); channels with expired login or failed health checks are omitted. The response includes dispatch_limit: the maximum number of your dispatched subagents that may work at once (default 3); when the cap is reached, use a2a_get to read their tasks or agents_list to see the agents, and wait for one to stop. catalog_only true returns just the computers catalog and the cap without the session list.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "machine_id": {
      "type": "string"
    },
    "presets": {
      "type": "boolean"
    },
    "scope": {
      "type": "string",
      "enum": ["space", "main", "all"],
      "description": "session list scope; default space for a Space caller and all for an ordinary conversation"
    },
    "session_limit": {
      "type": "integer",
      "minimum": 1,
      "maximum": 200,
      "description": "maximum sessions to return; default 50"
    },
    "catalog_only": {
      "type": "boolean",
      "description": "return only the computers capability catalog and dispatch_limit, with an empty sessions list"
    }
  }
}
```
