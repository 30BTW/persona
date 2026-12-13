{{- /* Covered-by look-back wake (#31238): the task another task covered reached a terminal state. */ -}}
{{- if eq .Language "English"}}The task "{{.SourceTitle}}" ({{.SourceID}}) was registered as covered by "{{.TargetTitle}}" ({{.TargetID}}), which has now {{if eq .Outcome "cancelled"}}been cancelled{{else if eq .Outcome "start_failed"}}failed to start{{else}}been completed{{end}}.
Look back at "{{.SourceTitle}}": confirm the remaining work is actually finished by what the covering task delivered, then close, reopen or hand out any gap. Do not message the owner unless they are waiting.
{{- else if or (eq .Language "Japanese") (eq .Language "日本語")}}「{{.SourceTitle}}」（{{.SourceID}}）は「{{.TargetTitle}}」（{{.TargetID}}）に引き継がれていましたが、その引継ぎタスクが{{if eq .Outcome "cancelled"}}キャンセルされました{{else if eq .Outcome "start_failed"}}起動失敗しました{{else}}完了しました{{end}}。
「{{.SourceTitle}}」を見直し、引継ぎタスクの成果で残りの作業が本当に終わっているか確認し、必要ならクローズ・再開・追加の手配をしてください。オーナーが待っている場合を除き、オーナーには連絡しないでください。
{{- else}}「{{.SourceTitle}}」（{{.SourceID}}）登记为由「{{.TargetTitle}}」（{{.TargetID}}）承接；承接任务现在{{if eq .Outcome "cancelled"}}已取消{{else if eq .Outcome "start_failed"}}启动失败{{else}}已完成{{end}}。
请回看「{{.SourceTitle}}」：确认承接任务的交付是否真的覆盖了剩余工作，再决定关闭、重开或补派缺口。除非用户正在等结果，否则不要打扰用户。
{{- end}}
