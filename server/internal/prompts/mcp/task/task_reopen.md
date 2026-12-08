{{if eq .Lang "ja"}}依頼されたタスクを再開します。担当者や作業履歴がある場合は本人の確認が必要なことがあります。resume を true にし text を渡すと、確認後に直近の停止中エージェントを同じセッションで再開します。{{else if eq .Lang "en"}}Reopen a task at the person's request. Linked work can require confirmation. With resume true and text, also resumes its latest stopped Agent in the same session after confirmation.{{else}}按用户要求重新打开任务。已有执行记录时可能需要确认。传入 resume 为 true 和 text 时，会在确认后用同一会话恢复该任务最近停止的 Agent。{{end}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "required": ["id"],
  "properties": {
    "id": {"type": "string"},
    "resume": {"type": "boolean"},
    "resume_why": {"type": "string"},
    "resume_session": {"type": "string"},
    "text": {"type": "string"}
  }
}
```
