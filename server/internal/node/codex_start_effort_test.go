//go:build !node_shard || node_codex

package node

import (
	"context"
	"strings"
	"testing"
)

func TestModelExecutionCheckCodexUltra(t *testing.T) {
	if err := (modelExecution{Model: "gpt-6.1-sol", Effort: "ultra"}).check("codex"); err != nil {
		t.Errorf("codex start with ultra refused: %v", err)
	}
	for _, launcher := range []string{"", "claude"} {
		err := (modelExecution{Effort: "ultra"}).check(launcher)
		if err == nil || !strings.Contains(err.Error(), "unknown effort level") {
			t.Errorf("check(%q) with ultra = %v, want unknown effort level", launcher, err)
		}
	}
	if err := (modelExecution{Model: "not a model"}).check("codex"); err == nil || err.Error() != "invalid model" {
		t.Errorf("model check changed: %v", err)
	}
}

func TestCheckStartCodexUltraEffort(t *testing.T) {
	n := &Node{home: t.TempDir()}
	if _, _, err := n.checkStart("", "codex", "", "", "ultra", ""); err != nil {
		t.Errorf("codex checkStart with ultra refused: %v", err)
	}
	if _, _, err := n.checkStart("", "claude", "", "", "ultra", ""); err == nil {
		t.Error("claude checkStart accepted ultra")
	}
	if _, _, err := n.checkStart("", "codex", "", "", "huge", ""); err == nil {
		t.Error("codex checkStart accepted an unknown effort")
	}
}

// An explicit agent_type wins over the launcher's name when start picks the agent (its kind): a Claude start on a
// launcher named codex still takes Claude's effort list, so ultra is refused before anything runs.
func TestStartEffortFollowsExplicitAgentType(t *testing.T) {
	_, err := (&Node{}).start(context.Background(), "", "codex", "", "", "", "", "ultra", "", "", "claude")
	if err == nil || !strings.Contains(err.Error(), "unknown effort level") {
		t.Errorf("start(agentType=claude, launcher=codex, effort=ultra) = %v, want unknown effort level", err)
	}
	// The same start as codex passes the effort check; what fails then is the empty directory, not the effort.
	_, err = (&Node{}).start(context.Background(), "", "codex", "", "", "", "", "ultra", "", "", "codex")
	if err != nil && strings.Contains(err.Error(), "unknown effort level") {
		t.Errorf("start(agentType=codex, launcher=codex, effort=ultra) refused on effort: %v", err)
	}
}
