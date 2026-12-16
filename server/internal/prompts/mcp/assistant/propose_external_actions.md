Use one owner review for 1–8 distinct, ready-to-send personal Lark or Feishu text messages through a proxy-authenticated Agent API command. Use this instead of asking for send permission in prose. Provide the exact command name, account number ("1" for primary), path without /agent/v1 or query, optional raw query (only ol_account matching the account), and full text. Supported POST paths are /conversations/{chat}/messages, /conversations/{chat}/messages/{message}/replies and /messages/{message}/replies. This tool sends nothing. Only after explicit approval, run each command separately once in this conversation with precisely that account, path, query and JSON body {"text":"..."}. Never add fields, infer consent from a normal answer, or retry an uncertain send. If unavailable, use the usual gated command for separate confirmation. Do not use for lark-cli, bot sends, email or document edits.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "required": ["items"],
  "additionalProperties": false,
  "properties": {
    "items": {
      "type": "array",
      "minItems": 1,
      "maxItems": 8,
      "items": {
        "type": "object",
        "additionalProperties": false,
        "required": ["connector", "command", "account", "path", "text"],
        "properties": {
          "connector": {"type": "string", "enum": ["lark"]},
          "command": {"type": "string"},
          "account": {"type": "string"},
          "path": {"type": "string"},
          "query": {"type": "string"},
          "text": {"type": "string"}
        }
      }
    }
  }
}
```
