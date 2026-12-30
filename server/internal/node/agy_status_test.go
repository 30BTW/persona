//go:build !node_shard || node_agy

package node

import (
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/herdrcore"
	"github.com/nwverse/persona/server/internal/proto"
)

// Pure cross-verification cases and conversation_summaries.db reads live in
// server/internal/node/agentexec/agy/status_test.go. Keep the terminal-mapping
// and Node.liveStatusIn wiring check here.
func TestAgyStatusBlockedTerminalWiring(t *testing.T) {
	now := time.Now()
	a := fromTerminal(herdrcore.Terminal{
		Address:    "t1",
		Foreground: &herdrcore.Foreground{Name: "agy"},
		Status:     &herdrcore.Status{App: "antigravity", State: "blocked"},
	})
	if a.Agent != agyAgent || a.AgentStatus != proto.StatusBlocked {
		t.Fatalf("terminal mapping lost AGY blocked: %+v", a)
	}
	n := &Node{home: t.TempDir()}
	n.workSent.mark(a.PaneID, now)
	if got := n.liveStatusIn("agy-test", a, now, nil); got != proto.StatusBlocked {
		t.Fatalf("unhealed blocked liveStatus = %q, want %q", got, proto.StatusBlocked)
	}
	a.AgentStatus = proto.StatusIdle
	if got := n.liveStatusIn("agy-test", a, now, nil); got != proto.StatusWorking {
		t.Fatalf("recent-send idle liveStatus = %q, want %q", got, proto.StatusWorking)
	}
}
