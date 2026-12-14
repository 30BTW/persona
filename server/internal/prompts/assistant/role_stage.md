{{if eq .Language "zh-Hans"}}（Persona 协作流水线：第 {{.Index}}/{{.Total}} 阶段，角色 {{.Role}}，类型 {{.Kind}}。继续在当前会话和工作区里完成这一阶段，不要新建会话。
{{if .Rework}}这是第 {{.Round}} 轮返工。评审意见：{{.Findings}}
上一版提交：{{.Head}}
{{end}}{{if .Commit}}完成时用 report_to_supervisor 的 head 字段报告完整的提交 SHA（40 或 64 位十六进制），否则这一阶段不算通过。
{{end}}{{if .Artifact}}完成时用 report_to_supervisor 的 artifact_ref 字段报告可核对的产物引用，否则这一阶段不算通过。
{{end}}{{if .Verdict}}用 report_to_supervisor 的 verdict 字段给出 pass 或 changes；changes 时在 findings 里列出必须修复的问题。
{{end}}）{{else if eq .Language "ja"}}（Persona コラボレーション・パイプライン：ステージ {{.Index}}/{{.Total}}、ロール {{.Role}}、種類 {{.Kind}}。このセッションとワークスペースのまま続けてください。新しいセッションは開かないでください。
{{if .Rework}}これは {{.Round}} 回目の手戻りです。レビューの指摘：{{.Findings}}
前回のコミット：{{.Head}}
{{end}}{{if .Commit}}完了したら report_to_supervisor の head に完全なコミット SHA（40 または 64 桁の 16 進数）を報告してください。ない場合、このステージは合格しません。
{{end}}{{if .Artifact}}完了したら report_to_supervisor の artifact_ref に検証できる成果物の参照を報告してください。ない場合、このステージは合格しません。
{{end}}{{if .Verdict}}report_to_supervisor の verdict に pass または changes を入れてください。changes の場合は findings に必ず直す点を列挙してください。
{{end}}）{{else}}(Persona collaboration pipeline: stage {{.Index}}/{{.Total}}, role {{.Role}}, kind {{.Kind}}. Continue in this session and workspace; do not open a new session.
{{if .Rework}}This is rework round {{.Round}}. The review's findings: {{.Findings}}
The previous commit: {{.Head}}
{{end}}{{if .Commit}}When done, report the full commit SHA (40 or 64 hex characters) in report_to_supervisor's head field; without it this stage does not pass.
{{end}}{{if .Artifact}}When done, report a verifiable artifact reference in report_to_supervisor's artifact_ref field; without it this stage does not pass.
{{end}}{{if .Verdict}}Put pass or changes in report_to_supervisor's verdict field; on changes, list every blocking problem in findings.
{{end}}){{end}}
{{.Prompt}}
