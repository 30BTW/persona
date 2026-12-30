（督办：验收未过，返工第 {{.Round}}/{{.Max}} 轮）
{{with .Checks}}逐条验收：
{{range .}}- {{if .Met}}✅{{else}}❌{{end}} {{.Criterion}}{{with .Evidence}}：{{.}}{{end}}
{{end}}{{end}}{{with .Note}}
要求：
{{.}}
{{end}}
先写依据：单点遗漏直接修，设计问题查同类再改，超范围报主管。每条验收标准给证据（PR、CI、截图、线上命令和输出），做不到说明原因、谁决定。
