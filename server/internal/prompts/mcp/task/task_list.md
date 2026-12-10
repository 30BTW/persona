{{if .Sota}}{{if eq .Lang "ja"}}タスクを更新順に一覧表示。既定は未完了。タイトルとメモを検索し、next_cursor で次へ。{{else if eq .Lang "en"}}List tasks by update time. Defaults to open tasks. Search titles and notes, or use next_cursor to continue.{{else}}按更新时间列出任务，默认显示未完成项。可搜索标题和备注，或用 next_cursor 翻页。{{end}}{{else}}{{if eq .Lang "ja"}}タスクを更新の新しい順に一覧表示します。既定の active は未完了のタスクを表示します。query はタイトルとメモを大文字・小文字を区別せずに検索します。次のページには next_cursor を cursor に指定します。件数は見える全タスクの集計です。{{else if eq .Lang "en"}}List tasks by latest update. The default active filter shows open tasks. Search titles or notes case-insensitively with query. Pass next_cursor as cursor for the next page. Counts cover all visible tasks.{{else}}按最近更新时间列出任务。默认 active 显示开放任务。query 按标题或备注搜索，不区分大小写。翻页时将 next_cursor 传给 cursor。计数涵盖全部可见任务。{{end}}{{end}}

```json
{
  "type": "object",
  "additionalProperties": false,
  "properties": {
    "filter": {"type": "string", "enum": ["active", "needs_you", "closed", "all"], "default": "active"},
    "query": {"type": "string"},
    "limit": {"type": "integer", "minimum": 1, "maximum": 200, "default": 50},
    "cursor": {"type": "string"}
  }
}
```
