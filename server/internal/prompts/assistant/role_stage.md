(Persona collaboration pipeline: stage {{.Index}}/{{.Total}}, role {{.Role}}, kind {{.Kind}}. Continue in this session and workspace; do not open a new session. Write your reply in {{if .Language}}{{.Language}}{{else}}Simplified Chinese{{end}}.
{{if .Rework}}This is rework round {{.Round}}. The review's findings: {{.Findings}}
The previous commit: {{.Head}}
{{end}}{{if .Commit}}When done, report the full commit SHA (40 or 64 hex characters) in report_to_supervisor's head field; without it this stage does not pass.
{{end}}{{if .Artifact}}When done, report a verifiable artifact reference in report_to_supervisor's artifact_ref field; without it this stage does not pass.
{{end}}{{if .Verdict}}Put pass or changes in report_to_supervisor's verdict field. On changes, list every blocking problem in report_to_supervisor's evidence field; findings is reserved for multi_issue_report and does not reach this pipeline.
{{end}})
{{.Prompt}}
