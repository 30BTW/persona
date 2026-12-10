{{if .Sota}}List scheduled follow-ups and routines with IDs and end times.{{else}}List every scheduled task (with ids): follow-ups that have not run yet, repeating ones, daily routines. A repeating task with an end time shows that time.{{template "shared/mcp_language" .}}{{end}}

```json
{
  "type": "object",
  "properties": {}
}
```
