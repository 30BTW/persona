The chat's last messages, oldest first:
{{range .Turns}}
{{if eq .Role "user"}}User{{else}}Assistant{{end}}:
{{.Text}}
{{end}}{{if .Signals}}
Latest turn work signals:
{{range .Signals}}- {{.}}
{{end}}{{end}}
What does the user send next?
