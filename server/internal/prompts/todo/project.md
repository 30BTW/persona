{{if eq .Language "日本語"}}{{if .IndexOnly}}<persona-context kind="context" title="プロジェクト · {{attr .Name}} · 背景" url="">
プロジェクト背景の段階的インデックス（概要のみ。過去のタスク履歴は下の共有ナレッジ検索で必要時に取得してください）。
{{template "todo/worker_knowledge" .Lookup}}{{with .OneLine}}
プロジェクト：{{ctx .}}
{{end}}{{if or .RecentOutcomes .HasFullSummary}}
オンデマンド索引（{{if .Slug}}プロジェクト {{ctx .Slug}}{{else}}{{ctx .Name}}{{end}}）：最近完了したタスク {{.RecentOutcomes}} 件{{if .HasFullSummary}}、完全なプロジェクト要約あり{{end}}；過去の履歴が必要な場合のみ kb_agent_search{{if .Lookup.NotePath}} や kb_agent_read{{end}} で取得してください。
{{end}}{{range .Extensions}}
拡張機能「{{ctx .Name}}」がまとめたプロジェクトの背景：
{{ctx .Text}}
{{end}}</persona-context>{{else}}<persona-context kind="context" title="プロジェクト · {{attr .Name}} · 背景" url="">
作業ディレクトリから、このタスクはこのプロジェクトに属します。まず背景を確認してください。以下は同じプロジェクトの過去のタスクが完了したときの記録です。作業を続ける際はその内容に従い、同じ問題を避けてください。
{{template "todo/worker_knowledge" .Lookup}}{{with .OneLine}}
プロジェクト：{{.}}
{{end}}{{if .Outcomes}}
最近完了したタスク（新しい順）：
{{range .Outcomes}}- {{.When}} 「{{.Title}}」{{.Text}}
{{end}}{{end}}{{range .Extensions}}
拡張機能「{{ctx .Name}}」がまとめたプロジェクトの背景：
{{ctx .Text}}
{{end}}</persona-context>{{end}}{{else if .Language}}{{if .IndexOnly}}<persona-context kind="context" title="Project · {{attr .Name}} · Background" url="">
Progressive project background index (overview only; pull earlier task history on demand via the shared KB lookup below).
{{template "todo/worker_knowledge" .Lookup}}{{with .OneLine}}
Project: {{ctx .}}
{{end}}{{if or .RecentOutcomes .HasFullSummary}}
On-demand index ({{if .Slug}}project {{ctx .Slug}}{{else}}{{ctx .Name}}{{end}}): {{.RecentOutcomes}} recent finished tasks{{if .HasFullSummary}}, full project summary available{{end}}; query via kb_agent_search{{if .Lookup.NotePath}} or kb_agent_read{{end}} only if this task needs earlier history.
{{end}}{{range .Extensions}}
Project background from extension “{{ctx .Name}}”:
{{ctx .Text}}
{{end}}</persona-context>{{else}}<persona-context kind="context" title="Project · {{attr .Name}} · Background" url="">
This task belongs to this project, based on your working directory. Read the background first. These outcomes were recorded when earlier tasks in this project finished. Follow them and avoid the same pitfalls.
{{template "todo/worker_knowledge" .Lookup}}{{with .OneLine}}
Project: {{.}}
{{end}}{{if .Outcomes}}
Recent finished tasks (newest first):
{{range .Outcomes}}- {{.When}} “{{.Title}}” {{.Text}}
{{end}}{{end}}{{range .Extensions}}
Project background from extension “{{ctx .Name}}”:
{{ctx .Text}}
{{end}}</persona-context>{{end}}{{else}}{{if .IndexOnly}}<persona-context kind="context" title="项目 · {{attr .Name}} · 背景" url="">
项目背景精简索引（首轮仅提供一句话定位；如需历史任务记录，请按下方共享知识库方式按需检索）。
{{template "todo/worker_knowledge" .Lookup}}{{with .OneLine}}
项目：{{ctx .}}
{{end}}{{if or .RecentOutcomes .HasFullSummary}}
按需检索索引（{{if .Slug}}项目 {{ctx .Slug}}{{else}}{{ctx .Name}}{{end}}）：{{.RecentOutcomes}} 条近期已完成任务{{if .HasFullSummary}}、完整项目摘要可查{{end}}；仅在需要历史背景时通过 kb_agent_search{{if .Lookup.NotePath}} 或 kb_agent_read{{end}} 按需拉取。
{{end}}{{range .Extensions}}
扩展「{{ctx .Name}}」为这个项目整理的背景：
{{ctx .Text}}
{{end}}</persona-context>{{else}}<persona-context kind="context" title="项目 · {{attr .Name}} · 背景" url="">
这件事属于这个项目（按你的工作目录找到的）。先看背景；下面的结论是之前同项目的任务做完时记下的，接着做的时候照着来，别再踩同样的坑。
{{template "todo/worker_knowledge" .Lookup}}{{with .OneLine}}
项目：{{.}}
{{end}}{{if .Outcomes}}
最近几件做完的事（新的在前）：
{{range .Outcomes}}- {{.When}} 「{{.Title}}」{{.Text}}
{{end}}{{end}}{{range .Extensions}}
扩展「{{ctx .Name}}」为这个项目整理的背景：
{{ctx .Text}}
{{end}}</persona-context>{{end}}{{end}}
