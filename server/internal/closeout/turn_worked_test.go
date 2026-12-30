package closeout

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func turnWorkedTranscript(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "t.jsonl")
	if err := os.WriteFile(p, []byte(strings.Join(lines, "\n")+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

const (
	twUserAsk    = `{"type":"user","message":{"role":"user","content":"fix the retry"}}`
	twUserBlocks = `{"type":"user","message":{"role":"user","content":[{"type":"text","text":"and now explain it"}]}}`
	twToolResult = `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"t1","content":"ok"}]}}`
	twEditCall   = `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"editing"},{"type":"tool_use","id":"t1","name":"Edit","input":{}}]}}`
	twReadCall   = `{"type":"assistant","message":{"role":"assistant","content":[{"type":"tool_use","id":"t1","name":"Read","input":{}}]}}`
	twSideEdit   = `{"type":"assistant","isSidechain":true,"message":{"role":"assistant","content":[{"type":"tool_use","id":"t9","name":"Edit","input":{}}]}}`
	twAnswer     = `{"type":"assistant","message":{"role":"assistant","content":[{"type":"text","text":"done"}]}}`
)

func TestTurnWorked(t *testing.T) {
	for name, tc := range map[string]struct {
		lines []string
		want  bool
	}{
		"edited":                   {[]string{twUserAsk, twEditCall, twToolResult, twAnswer}, true},
		"only read":                {[]string{twUserAsk, twReadCall, twToolResult, twAnswer}, false},
		"plain answer":             {[]string{twUserAsk, twAnswer}, false},
		"edit was the turn before": {[]string{twUserAsk, twEditCall, twToolResult, twAnswer, twUserBlocks, twReadCall, twToolResult, twAnswer}, false},
		"a subagent's edit":        {[]string{twUserAsk, twSideEdit, twAnswer}, false},
		"cut first line":           {[]string{`"content":"half a line"}}`, twUserAsk, twEditCall, twToolResult, twAnswer}, true},
	} {
		if got := TurnWorked(turnWorkedTranscript(t, tc.lines...)); got != tc.want {
			t.Errorf("%s: TurnWorked = %v, want %v", name, got, tc.want)
		}
	}
	if TurnWorked("") || TurnWorked(filepath.Join(t.TempDir(), "missing.jsonl")) {
		t.Error("an unreadable transcript counts as a turn that worked")
	}
}
