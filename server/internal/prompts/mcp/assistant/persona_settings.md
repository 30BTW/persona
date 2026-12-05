Read and change Persona's settings: inbox sorting and task links, 关于我, default launcher, mail accounts, machine Claude Code exclusions and extensions. List keys and inputs; get reads one. set/add/remove show before → after on the phone and wait for approval; secrets are entered there, never requested in chat. Change only what was asked.

Model groups `model_config.kb`, `model_config.inbox.triage`, `model_config.agent.delegate` and `model_config.translate`: `get` returns their effective binding, revision and compatible `purpose.provider_ids`. `set` and `test` take one listed provider ID as value. Changing provider clears the old model, effort and permission mode. `test` only checks the connection (no approval, not saved); an unverified or offline provider may still be saved.

`assistant.standing_authorizations`: only the main conversation may replace the list at its current revision with the user’s phone approval. Each grant names `machine_id`, absolute `directory`, `actions` (merge, push, deploy-test, deploy-production, send, delete, spend), `conditions`, exact user `quote`, `source` and `reversible`. Keep unchanged grants by ID; replace one by removing it and adding it without an ID. Never invent a quote or expand scope. Only independently verifiable conditions may permit automatic answers. Revoke in Settings. Tool permissions are never auto-approved.{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "action": {
      "type": "string",
      "enum": ["list", "get", "set", "test", "add", "remove"],
      "description": "default list"
    },
    "key": {
      "type": "string",
      "description": "from list (inbox.rules, mail.accounts, extension.<id>…)"
    },{{if .SettingsV2}}
    "category": {
      "type": "string",
      "description": "{{if eq .Lang "ja"}}list のみ: 一覧に表示されたカテゴリ名。省略すると全カテゴリを検索します。{{else if or (eq .Lang "") (eq .Lang "zh-Hans")}}仅用于 list：使用列表中显示的分类名。省略时搜索所有分类。{{else}}list only: a category name shown in the list. Omit to search all categories.{{end}}"
    },
    "query": {
      "type": "string",
      "description": "{{if eq .Lang "ja"}}list のみ: 設定キーや名前、説明を検索するキーワード。結果が多いときはキーワードを追加してください。{{else if or (eq .Lang "") (eq .Lang "zh-Hans")}}仅用于 list：按设置的键、名称或说明搜索。结果过多时可增加关键词。{{else}}list only: search by setting key, title, or description. Use more specific words to narrow a long list.{{end}}"
    },{{end}}
    "value": {
      "type": ["string", "number", "integer", "boolean", "object", "array", "null"],
      "description": "set: new value; test: provider ID; add: item (see its list entry)"
    },
    "id": {
      "type": "string",
      "description": "remove: item ID (from get)"
    },
    "reason": {
      "type": "string"
    },
    "user_quote": {
      "type": "string",
      "description": "owner's exact words; never invent"
    }
  },
  "additionalProperties": false
}
```
