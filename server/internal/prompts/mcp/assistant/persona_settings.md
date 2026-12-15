{{if eq .Lang "ja"}}Persona の設定を読み取り、変更します。`list` を `category` や `query` で絞り、`get` で値を読みます。依頼された変更を所有者の確認後（`autonomous` ではカードなしで監査記録）に行い、秘密情報は電話で入力します。端末の設定は `list` と `scope: "device"` で探し、選んだ `target` を `get`、`set`、`reset` に渡します。`unconfirmed` の場合は再試行前に値を読みます。まとめて変更する方法やモデル、継続的な許可の詳細は `persona-settings` スキルを参照してください。{{else if or (eq .Lang "") (eq .Lang "zh-Hans")}}读取或更改 Persona 设置。`list` 按 `category`/`query` 查找，`get` 读取。只改用户要求的设置，变更须经所有者确认（`autonomous` 下免卡审计），密钥在手机填写。设备设置用 `list` 加 `scope: "device"` 查找，选定的 `target` 传给 `get`/`set`/`reset`。遇 `unconfirmed` 先读当前值再重试。批量修改、模型和长期授权参见 `persona-settings` 技能。{{else}}Read or change Persona settings. Use `list` with `category` or `query`, then `get` a key. Change only what the owner asks for, with the owner's approval (cardless and audited under `autonomous`). Enter secrets on the phone. For device settings, use `list` with `scope: "device"` and pass a listed `target` to `get`, `set`, or `reset`. Read the current value before retrying an `unconfirmed` change. See the `persona-settings` skill for batches, models, and standing authorizations.{{end}}{{template "shared/mcp_language" .}}

```json
{
  "type": "object",
  "properties": {
    "action": {
      "type": "string",
      "enum": ["list", "get", "set", "test", "add", "remove", "batch", "reset"],
      "description": "default list"
    },
    "key": {
      "type": "string",
      "description": "key from list"
    },
    "grant_scope": {
      "type": "boolean",
      "description": "{{if eq .Lang "ja"}}ガイドモード専用。段階的な計画で初めて拡張機能をオン・オフするとき、この会話で同じ設定を 24 時間以内にさらに 8 回まで切り替える許可を求めます。以降は省略します。{{else if or (eq .Lang "") (eq .Lang "zh-Hans")}}仅限引导模式。分阶段方案首次切换扩展开关时，请求用户允许此对话在 24 小时内再切换同一开关最多 8 次。后续调用请省略。{{else}}Guided mode only. On the first boolean extension switch in a staged plan, ask the owner to allow up to 8 further switches of this key in this conversation over 24 hours. Omit on later calls.{{end}}"
    },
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
    },
    "value": {
      "type": ["string", "number", "integer", "boolean", "object", "array", "null"],
      "description": "new value, provider ID, or item"
    },
    "id": {
      "type": "string",
      "description": "remove item ID"
    },
    "changes": {
      "type": "array",
      "minItems": 1,
      "items": {
        "type": "object",
        "required": ["action", "key"],
        "properties": {
          "action": {"type": "string", "enum": ["set", "add", "remove"]},
          "key": {"type": "string"},
          "value": {"type": ["string", "number", "integer", "boolean", "object", "array", "null"]},
          "id": {"type": "string"}
        },
        "additionalProperties": false
      },
      "description": "atomic batch changes in one card"
    },
    "reason": {
      "type": "string"
    },
    "user_quote": {
      "type": "string",
      "description": "exact owner words; never invent"
    }
  },
  "additionalProperties": false
}
```
