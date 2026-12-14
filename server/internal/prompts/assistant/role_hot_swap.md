(Persona collaboration role handoff: {{.FromRole}} → {{.ToRole}}, stage {{.Index}}/{{.Total}}. Keep this workspace and your permission ceiling; take over in this session. Write your reply in {{if .Language}}{{.Language}}{{else}}Simplified Chinese{{end}}.
{{if .Summary}}What the previous stage concluded: {{.Summary}}
{{end}}{{if .Findings}}What still needs handling: {{.Findings}}
{{end}}{{if .Reason}}Why the role changed: {{.Reason}}
{{end}})
{{.Prompt}}
