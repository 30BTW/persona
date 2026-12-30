//go:build !node_shard || node_assistant

package node

import (
	"context"
	"testing"
	"time"
)

// A stream-json line longer than the scanner takes (a big image or tool result) ends the read: the process is
// stopped, instead of blocking on its next write with the conversation left answering and the node busy for good.
func TestAssistantOverlongLineStopsTheProcess(t *testing.T) {
	fakeClaudeHome(t, fakeClaudeSignedIn+"read line\necho '{\"type\":\"system\",\"subtype\":\"init\"}'\nhead -c 17000000 /dev/zero | tr '\\0' a\necho\nsleep 30\n")
	n := codexTestNode(t)
	withFakeHub(t, n)
	id, err := n.admitAssistant(context.Background(), assistantMessage{cwd: t.TempDir(), launcher: "claude", text: "hello"})
	if err != nil {
		t.Fatal(err)
	}
	defer n.stopAssistant(id)
	n.mu.Lock()
	p := n.processes.Session(id)
	n.mu.Unlock()
	if p == nil {
		t.Fatal("no process")
	}
	select {
	case <-p.Exited():
	case <-time.After(10 * time.Second):
		t.Fatal("the process that printed an overlong line is still running")
	}
	waitFor(t, "the node no longer busy", func() bool { return !AssistantsBusy() })
}
