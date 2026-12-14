{{if eq .Language "zh-Hans"}}（Persona 协作角色交接：{{.FromRole}} → {{.ToRole}}，第 {{.Index}}/{{.Total}} 阶段。保持当前工作区和权限上限不变，直接在这个会话里接手。
{{if .Summary}}上一阶段的结果：{{.Summary}}
{{end}}{{if .Findings}}需要接着处理：{{.Findings}}
{{end}}{{if .Reason}}交接原因：{{.Reason}}
{{end}}）{{else if eq .Language "ja"}}（Persona コラボレーション・ロールの引き継ぎ：{{.FromRole}} → {{.ToRole}}、ステージ {{.Index}}/{{.Total}}。ワークスペースと権限の上限はそのままに、このセッションで引き継いでください。
{{if .Summary}}前のステージの結果：{{.Summary}}
{{end}}{{if .Findings}}続けて対応する点：{{.Findings}}
{{end}}{{if .Reason}}引き継ぎの理由：{{.Reason}}
{{end}}）{{else}}(Persona collaboration role handoff: {{.FromRole}} → {{.ToRole}}, stage {{.Index}}/{{.Total}}. Keep this workspace and your permission ceiling; take over in this session.
{{if .Summary}}What the previous stage concluded: {{.Summary}}
{{end}}{{if .Findings}}What still needs handling: {{.Findings}}
{{end}}{{if .Reason}}Why the role changed: {{.Reason}}
{{end}}){{end}}
{{.Prompt}}
