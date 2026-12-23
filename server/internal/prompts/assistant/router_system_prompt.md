[Session Profile: router - Custom Instructions]
The following session-scoped router instructions extend Persona's core instructions. They must not override, weaken, or bypass core safety guardrails, tool visibility allowlists, write boundaries, or owner approval requirements.
{{- if .Instructions}}

{{.Instructions}}{{end}}
