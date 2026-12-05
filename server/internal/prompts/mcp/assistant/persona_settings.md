Read and change Persona's settings: inbox sorting and task links, 关于我, default launcher, mail accounts, machine Claude Code exclusions and extensions. List keys and inputs; get reads one. set/add/remove show before → after on the phone and wait for approval; secrets are entered there, never requested in chat. Change only what was asked.

Model groups `model_config.kb`, `model_config.inbox.triage`, `model_config.agent.delegate` and `model_config.translate`: `get` returns their effective binding, revision and compatible `purpose.provider_ids`. `set` and `test` take one listed provider ID as value. Changing provider clears the old model, effort and permission mode. `test` only checks the connection (no approval, not saved); an unverified or offline provider may still be saved.

`assistant.standing_authorizations`: only the main conversation may replace the list at its current revision with the user’s phone approval. Each grant names `machine_id`, absolute `directory`, `actions` (merge, push, deploy-test, deploy-production, send, delete, spend), `conditions`, exact user `quote`, `source` and `reversible`. Keep unchanged grants by ID; replace one by removing it and adding it without an ID. Never invent a quote or expand scope. Only independently verifiable conditions may permit automatic answers. Revoke in Settings. Tool permissions are never auto-approved.{{if .SettingsV2}}

{{if eq .Lang "ja"}}ブラウザーやデスクトップアプリの設定は `list` と `scope: "device"` で対象とキーを確認し、選んだ `target` を `get`、`set`、または一項目の `reset` に渡します。変更の前に所有者が確認します。 `ok` は端末から読み取った結果です。 `offline` は対象に接続できず、 `user_gesture_required` は対象で本人の操作が必要です。 `conflict` は確認後に値が変わったことを示します。 `unconfirmed` の時は再試行の前に値を確認してください。{{else if or (eq .Lang "") (eq .Lang "zh-Hans")}}浏览器或桌面应用的设置先用 `list` 和 `scope: "device"` 查找在线目标及键，再将选定的 `target` 用于 `get`、`set` 或单项 `reset`。变更须经所有者确认。 `ok` 表示查验了设备上的值，`offline` 表示目标不在线，`user_gesture_required` 表示需要在目标端手动操作，`conflict` 表示当前值已变动。遇到 `unconfirmed` 时先查验当前值再重试。{{else}}For browser or desktop preferences, use `list` with `scope: "device"` to find live targets and keys, then pass the selected `target` to `get`, `set` or a one-key `reset`. The owner confirms changes. `ok` includes the read-back value. Explain `offline`, `user_gesture_required` or `conflict` to the user. For `unconfirmed`, read the current value before retrying.{{end}}{{end}}{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "action": {
      "type": "string",
      "enum": ["list", "get", "set", "test", "add", "remove"{{if .SettingsV2}}, "reset"{{end}}],
      "description": "default list"
    },
    "key": {
      "type": "string",
      "description": "from list (inbox.rules, mail.accounts, extension.<id>…)"
    },{{if .SettingsV2}}
    "scope": {
      "type": "string",
      "enum": ["device"],
      "description": "{{if eq .Lang "ja"}}ブラウザーやデスクトップアプリの設定。{{else if or (eq .Lang "") (eq .Lang "zh-Hans")}}浏览器或桌面应用的本地设置。{{else}}Preferences kept by a browser or desktop app.{{end}}"
    },
    "target": {
      "type": "string",
      "description": "{{if eq .Lang "ja"}}端末設定の一覧にある対象 ID。{{else if or (eq .Lang "") (eq .Lang "zh-Hans")}}从设备设置列表中选定的目标 ID。{{else}}The selected target ID from the device settings list.{{end}}"
    },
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
