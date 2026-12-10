package turnrecovery

import (
	"strings"
	"testing"
)

const (
	desyncText  = "agent executor error: expected pending tool step at index 7, got status CORTEX_STEP_STATUS_CANCELED"
	doneText    = "agent executor error: expected pending tool step at index 5, got status CORTEX_STEP_STATUS_DONE"
	plannerText = "agent executor error: expected tool step at index 6, got CORTEX_STEP_TYPE_PLANNER_RESPONSE"
	bareText    = "INVALID_ARGUMENT (code 400): Request contains an invalid argument."
)

func TestDesyncWords(t *testing.T) {
	withTools := desyncText + " (not run: mcp_github_search, run_command)"
	for _, text := range []string{desyncText, withTools, strings.Replace(desyncText, "CANCELED", "CANCELLED", 1), doneText, plannerText} {
		if !DesyncWords(text) {
			t.Errorf("%q: not read as a runtime step desync", text)
		}
	}
	// Words that only look like a desync are never read as one.
	for _, text := range []string{
		"agent executor error: expected pending model step at index 4, got status CORTEX_STEP_STATUS_DONE",
		"agent executor error: expected tool step at index N, got CORTEX_STEP_TYPE_PLANNER_RESPONSE",
		"agent executor error: expected pending tool step at index 4, got status cortex_step_status_done",
		"expected pending tool step at index 4, got status CORTEX_STEP_STATUS_DONE",
		"Request was canceled by the user",
	} {
		if DesyncWords(text) || DesyncCollision(text) {
			t.Errorf("%q: read as a runtime step desync", text)
		}
	}
	if got := DesyncTools(withTools); strings.Join(got, "|") != "mcp_github_search|run_command" {
		t.Fatalf("DesyncTools = %v", got)
	}
	if DesyncCollision(desyncText) || DesyncCollision(withTools) || !DesyncCollision(doneText) || !DesyncCollision(plannerText) ||
		DesyncCollision("Request was canceled") {
		t.Fatal("DesyncCollision does not tell the cancelled variant from a collision")
	}
	for _, text := range []string{desyncText, desyncText + " (not run: a b)", desyncText + " (not run: {\"q\":1})",
		doneText + " (not run: run_command)", plannerText + " (not run: run_command)"} {
		if got := DesyncTools(text); got != nil {
			t.Fatalf("DesyncTools(%q) = %v, want none", text, got)
		}
	}
}

// The service's bare 400, as the Antigravity runtime words it (sanitized from real turns), and nothing that names more.
func TestInvalidArgumentWords(t *testing.T) {
	for _, text := range []string{bareText, " " + bareText + "\n", "Request contains an invalid argument.",
		strings.TrimSuffix(bareText, "."), bareText + " (not run: run_command, call_mcp_tool)"} {
		if !InvalidArgumentWords(text) {
			t.Errorf("%q: not read as the bare 400", text)
		}
	}
	for _, text := range []string{
		"",
		bareText + " (INVALID_MEDIA)",
		bareText + " The input token count exceeds the maximum number of tokens allowed.",
		"INVALID_ARGUMENT (code 400): Unable to process input image.",
		"INVALID_ARGUMENT (code 400): Request contains an invalid argument: context window exceeded.",
		"FAILED_PRECONDITION (code 400): Request contains an invalid argument.",
		"INVALID_ARGUMENT (code 403): Request contains an invalid argument.",
		"API Error: 400 Request contains an invalid argument.",
		bareText + " (not run: a b)",
		bareText + " (not run: 1, 2, 3, 4, 5, 6, 7, 8, 9)",
		desyncText,
	} {
		if InvalidArgumentWords(text) {
			t.Errorf("%q: read as the bare 400", text)
		}
	}
}
