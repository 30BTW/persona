package claudemodels_test

import (
	"io"
	"slices"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/node/agentexec/claude/claudemodels"
	"github.com/nwverse/persona/server/internal/proto"
)

// Claude Code's initialize answer, as a 2.1 CLI with a gateway gives it: the /model menu's aliases resolved with the
// launcher's settings, then the gateway's models.
const claudeInitAnswer = `{"type":"control_response","response":{"subtype":"success","request_id":"persona-models","response":{"commands":[],"models":[` +
	`{"value":"default","resolvedModel":"claude-opus-5-5[1m]","displayName":"Default (recommended)","description":"Use the default model","supportsEffort":true,"supportedEffortLevels":["low","medium","high","max"]},` +
	`{"value":"haiku","resolvedModel":"example-small","displayName":"example-small","description":"Custom Haiku model"},` +
	`{"value":"gateway/model-a","resolvedModel":"gateway/model-a","displayName":"model-a","description":"From gateway","supportsEffort":true,"supportedEffortLevels":["low","high","ultra"]},` +
	`{"value":"","displayName":"nameless"}]}}}`

func TestClaudeModelListReadsInitialize(t *testing.T) {
	var sent strings.Builder
	out := "zsh: a banner from ~/.zshrc\n" + `{"type":"system","subtype":"status"}` + "\n" + claudeInitAnswer + "\n"
	got, err := claudemodels.List(&sent, strings.NewReader(out))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(sent.String(), `"subtype":"initialize"`) {
		t.Fatalf("asked %q", sent.String())
	}
	want := []proto.AgentModel{
		{ID: "default", Name: "Default (recommended)", Description: "Use the default model", Resolved: "claude-opus-5-5[1m]", Default: true, Efforts: []string{"low", "medium", "high", "max"}},
		{ID: "haiku", Name: "example-small", Description: "Custom Haiku model", Resolved: "example-small"},
		// "ultra" is no effort a Claude start takes
		{ID: "gateway/model-a", Name: "model-a", Description: "From gateway", Efforts: []string{"low", "high"}},
	}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i := range want {
		if got[i].ID != want[i].ID || got[i].Name != want[i].Name || got[i].Resolved != want[i].Resolved ||
			got[i].Default != want[i].Default || !slices.Equal(got[i].Efforts, want[i].Efforts) {
			t.Fatalf("model %d: got %+v want %+v", i, got[i], want[i])
		}
	}
}

// With "model": "default" in its settings, Claude Code's list names default twice (#9998): one row of it reaches the apps.
func TestClaudeModelListKeepsOneRowPerID(t *testing.T) {
	out := `{"type":"control_response","response":{"subtype":"success","request_id":"persona-models","response":{"models":[` +
		`{"value":"default","resolvedModel":"claude-opus-5-5","displayName":"Default (recommended)"},` +
		`{"value":"opus","resolvedModel":"claude-opus-5-5","displayName":"Opus"},` +
		`{"value":"default","resolvedModel":"default","displayName":"default","description":"Custom model"}]}}}`
	got, err := claudemodels.List(io.Discard, strings.NewReader(out+"\n"))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != "default" || got[0].Name != "Default (recommended)" || got[1].ID != "opus" {
		t.Fatalf("got %+v, want default (the first one) and opus", got)
	}
}

func TestClaudeModelListErrors(t *testing.T) {
	for name, out := range map[string]string{
		"refused":   `{"type":"control_response","response":{"subtype":"error","request_id":"persona-models","error":"Not logged in"}}`,
		"old CLI":   `{"type":"control_response","response":{"subtype":"success","request_id":"persona-models","response":{"commands":[]}}}`,
		"no answer": `zsh: command not found: claude`,
	} {
		if _, err := claudemodels.List(io.Discard, strings.NewReader(out+"\n")); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestJSONLinesStripsLeadingTerminalEscapes(t *testing.T) {
	// iTerm2 shell integration prints an unterminated OSC 1337 sequence right before the first JSON line.
	stream := "\x1b]1337;RemoteHost=user@example\x07\x1b]1337;ShellIntegrationVersion=14;shell=zsh\x07" + claudeInitAnswer + "\n"
	got, err := claudemodels.List(io.Discard, strings.NewReader(stream))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) == 0 || got[0].ID != "default" {
		t.Fatalf("got %+v", got)
	}
}
