package fakeexe

import "strings"

// claudeToolsReady makes a fake Claude's read answer the node's mcp_status control request, which an assistant's first
// message waits for, as Claude Code does once Persona's tools are connected. The script does not see the request.
const claudeToolsReady = `read() {
  while command read "$@"; do
    case "${line-}" in *'"subtype":"mcp_status"'*) ;; *) return 0 ;; esac
    tools_id=${line#*'"request_id":"'}
    printf '{"type":"control_response","response":{"subtype":"success","request_id":"%s","response":{"mcpServers":[{"name":"persona","status":"connected","tools":[{"name":"kb_search"},{"name":"kb_get"},{"name":"decisions_query"}]}]}}}\n' "${tools_id%%'"'*}"
  done
  return 1
}
`

// ClaudeToolsReady is script, a fake Claude that reads its input into $line, with Persona's tools connected. A script
// that handles control requests itself is returned as it is.
func ClaudeToolsReady(script string) string {
	if strings.Contains(script, "control_request") {
		return script
	}
	if body, ok := strings.CutPrefix(script, "#!/bin/sh\n"); ok {
		return "#!/bin/sh\n" + claudeToolsReady + body
	}
	return claudeToolsReady + script
}
