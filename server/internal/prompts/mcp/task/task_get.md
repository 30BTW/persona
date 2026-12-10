{{if .Sota}}Read task state, runs and criteria by ID.{{else}}{{if eq .Lang "ja"}}ID でタスクの状態、実行状況、レビュー基準を確認します。ID が不明なら task_list を使います。{{else if eq .Lang "en"}}Read a task's state, runs and review criteria by ID. Use task_list to find the ID.{{else}}按 ID 查看任务状态、运行情况和验收标准。可用 task_list 查找 ID。{{end}}{{end}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["id"],
  "properties": {
    "id": {"type": "string"}
  }
}
```
