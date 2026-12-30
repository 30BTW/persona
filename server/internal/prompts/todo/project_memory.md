{{if eq .Language "日本語"}}{{if .IndexOnly}}<persona-context kind="context" title="プロジェクト · {{attr .Name}} · 方向メモリー" url="">
プロジェクトメモリーの段階的インデックス（概要と確認済みの注意点のみ。詳細履歴は下の共有ナレッジ検索で必要時に取得してください）。
{{template "todo/worker_knowledge" .Lookup}}{{with .Summary}}
プロジェクト（{{ctx $.Owner}} 保守）：{{ctx .}}
{{end}}{{if .Pitfalls}}
確認済みの注意点（新しい順）：
{{range .Pitfalls}}- {{ctx .Text}}{{if .When}} · {{ctx .When}}{{end}}{{if .Unaccepted}} · agent_reported · スーパーバイザー未承認{{else if .Verification}} · {{ctx .Verification}}{{end}}
{{end}}{{end}}{{if or .ActiveDecisions .RecentOutcomes .HasFullSummary}}
オンデマンド索引（{{if .Slug}}プロジェクト {{ctx .Slug}}{{else}}{{ctx .Name}}{{end}}）：有効な決定 {{.ActiveDecisions}} 件、最近の結果 {{.RecentOutcomes}} 件{{if .HasFullSummary}}、完全なプロジェクト要約あり{{end}}；共有インターフェースや履歴が必要な場合のみ kb_agent_search{{if .Lookup.NotePath}} や kb_agent_read{{end}} で取得してください。
{{end}}{{range .Extensions}}
拡張機能「{{ctx .Name}}」がまとめたプロジェクトの背景：
{{ctx .Text}}
{{end}}</persona-context>{{else}}<persona-context kind="context" title="プロジェクト · {{attr .Name}} · 方向メモリー" url="">
このタスクの明示されたプロジェクトと方向の記録です。要約、結果、決定と理由、失敗からの教訓の順に読んでください。agent_reported はスーパーバイザーがまだ承認していない報告であることを意味します。
{{template "todo/worker_knowledge" .Lookup}}{{with .Summary}}
プロジェクト要約：
この記録は {{ctx $.Owner}} が保守しています。要約に残る「私」はすべて {{ctx $.Owner}} を指します。
{{ctx .}}
{{end}}{{if .Outcomes}}
最近の結果（新しい順）：
{{range .Outcomes}}- {{ctx .Text}}{{range .Links}} {{ctx .}}{{end}}{{if .When}} · {{ctx .When}}{{end}}{{if .Unaccepted}} · agent_reported · スーパーバイザー未承認{{else if .Verification}} · {{ctx .Verification}}{{end}}
{{end}}{{end}}{{if .Decisions}}
有効な決定と理由（新しい順。異なる ID の矛盾する決定も保持）：
{{range .Decisions}}- [{{ctx .ID}}] {{ctx .Question}} → {{ctx .Choice}}{{if .Reason}}；理由：{{ctx .Reason}}{{end}}{{if .When}} · {{ctx .When}}{{end}}{{if .Unaccepted}} · agent_reported · スーパーバイザー未承認{{else if .Verification}} · {{ctx .Verification}}{{end}}
{{end}}{{end}}{{if .Pitfalls}}
失敗からの教訓（新しい順）：
{{range .Pitfalls}}- {{ctx .Text}}{{if .When}} · {{ctx .When}}{{end}}{{if .Unaccepted}} · agent_reported · スーパーバイザー未承認{{else if .Verification}} · {{ctx .Verification}}{{end}}
{{end}}{{end}}{{range .Extensions}}
拡張機能「{{ctx .Name}}」がまとめたプロジェクトの背景：
{{ctx .Text}}
{{end}}</persona-context>{{end}}{{else if .Language}}{{if .IndexOnly}}<persona-context kind="context" title="Project · {{attr .Name}} · Direction memory" url="">
Progressive project memory index (overview and verified pitfalls only; pull deeper history on demand via the shared KB lookup below).
{{template "todo/worker_knowledge" .Lookup}}{{with .Summary}}
Project (maintained by {{ctx $.Owner}}): {{ctx .}}
{{end}}{{if .Pitfalls}}
Verified pitfalls (newest first):
{{range .Pitfalls}}- {{ctx .Text}}{{if .When}} · {{ctx .When}}{{end}}{{if .Unaccepted}} · agent_reported · not supervisor-accepted{{else if .Verification}} · {{ctx .Verification}}{{end}}
{{end}}{{end}}{{if or .ActiveDecisions .RecentOutcomes .HasFullSummary}}
On-demand index ({{if .Slug}}project {{ctx .Slug}}{{else}}{{ctx .Name}}{{end}}): {{.ActiveDecisions}} active decisions, {{.RecentOutcomes}} recent outcomes{{if .HasFullSummary}}, full project summary available{{end}}; query via kb_agent_search{{if .Lookup.NotePath}} or kb_agent_read{{end}} only if this task touches shared interfaces or history.
{{end}}{{range .Extensions}}
Project background from extension “{{ctx .Name}}”:
{{ctx .Text}}
{{end}}</persona-context>{{else}}<persona-context kind="context" title="Project · {{attr .Name}} · Direction memory" url="">
This is the record of the task's explicit project and direction. Read the summary, outcomes, decisions with reasons, and pitfalls in that order. agent_reported means the supervisor has not accepted the report.
{{template "todo/worker_knowledge" .Lookup}}{{with .Summary}}
Project summary:
This record is maintained by {{ctx $.Owner}}; any “I” left in the summary refers to {{ctx $.Owner}}.
{{ctx .}}
{{end}}{{if .Outcomes}}
Recent outcomes (newest first):
{{range .Outcomes}}- {{ctx .Text}}{{range .Links}} {{ctx .}}{{end}}{{if .When}} · {{ctx .When}}{{end}}{{if .Unaccepted}} · agent_reported · not supervisor-accepted{{else if .Verification}} · {{ctx .Verification}}{{end}}
{{end}}{{end}}{{if .Decisions}}
Effective decisions and reasons (newest first; conflicting decisions with distinct IDs are kept):
{{range .Decisions}}- [{{ctx .ID}}] {{ctx .Question}} → {{ctx .Choice}}{{if .Reason}}; reason: {{ctx .Reason}}{{end}}{{if .When}} · {{ctx .When}}{{end}}{{if .Unaccepted}} · agent_reported · not supervisor-accepted{{else if .Verification}} · {{ctx .Verification}}{{end}}
{{end}}{{end}}{{if .Pitfalls}}
Pitfalls (newest first):
{{range .Pitfalls}}- {{ctx .Text}}{{if .When}} · {{ctx .When}}{{end}}{{if .Unaccepted}} · agent_reported · not supervisor-accepted{{else if .Verification}} · {{ctx .Verification}}{{end}}
{{end}}{{end}}{{range .Extensions}}
Project background from extension “{{ctx .Name}}”:
{{ctx .Text}}
{{end}}</persona-context>{{end}}{{else}}{{if .IndexOnly}}<persona-context kind="context" title="项目 · {{attr .Name}} · 方向记忆" url="">
项目记忆精简索引（首轮仅提供定位与已验证踩坑红线；如需完整历史，请按下方共享知识库方式按需检索）。
{{template "todo/worker_knowledge" .Lookup}}{{with .Summary}}
项目（由 {{ctx $.Owner}} 维护）：{{ctx .}}
{{end}}{{if .Pitfalls}}
已验证踩坑红线（新的在前）：
{{range .Pitfalls}}- {{ctx .Text}}{{if .When}} · {{ctx .When}}{{end}}{{if .Unaccepted}} · agent_reported · 主管未验收{{else if .Verification}} · {{ctx .Verification}}{{end}}
{{end}}{{end}}{{if or .ActiveDecisions .RecentOutcomes .HasFullSummary}}
按需检索索引（{{if .Slug}}项目 {{ctx .Slug}}{{else}}{{ctx .Name}}{{end}}）：{{.ActiveDecisions}} 条有效决策、{{.RecentOutcomes}} 条近期产出{{if .HasFullSummary}}、完整项目摘要可查{{end}}；仅在涉及共享接口或历史背景时通过 kb_agent_search{{if .Lookup.NotePath}} 或 kb_agent_read{{end}} 按需拉取。
{{end}}{{range .Extensions}}
扩展「{{ctx .Name}}」为这个项目整理的背景：
{{ctx .Text}}
{{end}}</persona-context>{{else}}<persona-context kind="context" title="项目 · {{attr .Name}} · 方向记忆" url="">
这是这件事明确所属项目和方向的记录。按顺序先看摘要，再看结果、决定和原因，最后看踩过的坑。agent_reported 表示主管还没有验收。
{{template "todo/worker_knowledge" .Lookup}}{{with .Summary}}
项目摘要：
该档案由 {{ctx $.Owner}} 维护；摘要中若残留「我」，均指 {{ctx $.Owner}}。
{{ctx .}}
{{end}}{{if .Outcomes}}
最近的结果（新的在前）：
{{range .Outcomes}}- {{ctx .Text}}{{range .Links}} {{ctx .}}{{end}}{{if .When}} · {{ctx .When}}{{end}}{{if .Unaccepted}} · agent_reported · 主管未验收{{else if .Verification}} · {{ctx .Verification}}{{end}}
{{end}}{{end}}{{if .Decisions}}
仍有效的决定和原因（新的在前；不同 ID 的矛盾决定都保留）：
{{range .Decisions}}- [{{ctx .ID}}] {{ctx .Question}} → {{ctx .Choice}}{{if .Reason}}；理由：{{ctx .Reason}}{{end}}{{if .When}} · {{ctx .When}}{{end}}{{if .Unaccepted}} · agent_reported · 主管未验收{{else if .Verification}} · {{ctx .Verification}}{{end}}
{{end}}{{end}}{{if .Pitfalls}}
踩过的坑（新的在前）：
{{range .Pitfalls}}- {{ctx .Text}}{{if .When}} · {{ctx .When}}{{end}}{{if .Unaccepted}} · agent_reported · 主管未验收{{else if .Verification}} · {{ctx .Verification}}{{end}}
{{end}}{{end}}{{range .Extensions}}
扩展「{{ctx .Name}}」为这个项目整理的背景：
{{ctx .Text}}
{{end}}</persona-context>{{end}}{{end}}
