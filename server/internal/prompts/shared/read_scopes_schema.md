{
  "type": "object",
  "description": "MCP reads: connector:id/ext:id/group:id; no DMs/scripts",
  "properties": {
    "sources": {"type":"array","items":{"type":"string"}},
    "tools": {"type":"array","items":{"type":"string"}},
    "chat_scope": {"type":"object","properties":{"allowed_chats":{"type":"array","items":{"type":"string"}}}}
  }
}
