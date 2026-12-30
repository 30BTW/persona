//go:build !assistant_shard || assistant_conversation

package assistant

import (
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

// Relays meant only for the assistant (Internal or superviseTool) stay in delivery state but are omitted above the composer.
func TestInternalRelaysStayOutOfTheComposerQueue(t *testing.T) {
	s, _ := newQuietService(t)
	at := time.Now().UTC()
	for _, msg := range []relayMsg{
		{FromTitle: "Card ledger", Text: "internal ledger", At: at, Internal: true},
		{From: superviseTool, FromTitle: "督办", Tool: superviseTool, Text: "later supervision", At: at},
		{FromTitle: "Lead", Text: "visible later note", At: at},
	} {
		if _, ok := s.keepRelayLater("conv1", msg); !ok {
			t.Fatalf("could not keep %q", msg.FromTitle)
		}
	}
	b := &s.relays
	b.mu.Lock()
	setQueueIn(&b.st.Queue, "conv1", []relayMsg{
		{From: "agent_question", FromTitle: "agent_question", Tool: "agent_question", Text: "internal routing note", At: at, Internal: true},
		{From: superviseTool, FromTitle: "督办", Tool: superviseTool, Text: "queued supervision", At: at},
		{From: "conv2", FromTitle: "Lead", Tool: "conversation_send", Text: "visible queue note", At: at},
	})
	b.mu.Unlock()
	queue, ok := s.queuedRelays()
	lines := queue["conv1"]
	all := strings.Join(lines, "\n")
	if !ok || len(lines) != 2 || strings.Contains(all, "internal") || strings.Contains(all, "Card ledger") || strings.Contains(all, "督办") || strings.Contains(all, "supervision") || !strings.Contains(all, "visible later note") || !strings.Contains(all, "visible queue note") {
		t.Fatalf("unexpected visible queue lines (ok=%v) = %v", ok, lines)
	}
	if s.taskAgentsSettledCurrent(Todo{Agents: []TodoAgent{{MachineID: "server", SessionID: "conv1"}}}, []proto.Session{{MachineID: "server", SessionID: "conv1", Assistant: true, Status: proto.StatusDone}}, nil) {
		t.Fatal("queued supervision relay failed to veto task settlement")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if len(b.st.Later["conv1"]) != 3 || len(queueIn(b.st.Queue, "conv1")) != 3 {
		t.Fatalf("internal/supervision relays dropped from delivery state: later=%d queue=%d", len(b.st.Later["conv1"]), len(queueIn(b.st.Queue, "conv1")))
	}
}
