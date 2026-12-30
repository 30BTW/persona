//go:build !node_shard || node_codex

package node

import (
	"context"
	"strings"
	"testing"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
)

// queuedEntryFixture is one app-server queue entry as the fake Codex wire sends it.
func queuedEntryFixture(id, text string) map[string]any {
	return map[string]any{"id": id, "input": []map[string]any{{"type": "text", "text": text}}}
}

// How one entry of the queue is found, steered and removed is codexqueue's (act_test.go). Here: which turn it may join.

func TestCodexSendNowRefusesWhenTurnJustEndedWithoutStartingOne(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, c := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.registerCodex(home, remoteRaw, "")
	changeThread(c, func(t *remoteThread) { t.status, t.turn, t.ended = proto.StatusDone, "", "ended-turn" })
	f.mu.Lock()
	f.response = func(method string, _ map[string]any) (any, bool) {
		return map[string]any{"data": []any{queuedEntryFixture("q1", "queued while it worked")}}, method == "thread/queue/list"
	}
	f.mu.Unlock()
	if err := n.sendCodexQueuedNow(t.Context(), id); rpcCode(err) != "send_now_unsupported" {
		t.Fatalf("a queue Send now with no active turn = %v, want send_now_unsupported", err)
	}
	if got := f.count("turn/steer") + f.count("turn/start") + f.count("thread/queue/start") + f.count("thread/queue/delete"); got != 0 {
		t.Fatalf("ended turn must not steer/start/delete, calls=%d", got)
	}
}

func TestCodexSendNowWithoutAppServerOwnerIsUnsupported(t *testing.T) {
	// A pane Codex with no registered codex registry/owner must be refused honestly by the
	// sendQueuedNow codex branch rather than falling into the Claude key path.
	n := &Node{
		hosts: host.NewRegistry(&bareHost{kind: host.Orca}),
		panes: panes.SeededForTest(nil, map[string]host.Agent{"cx1": {Agent: "codex", PaneID: "orca:t9:l1"}}, nil),
	}
	err := n.sendQueuedNow(context.Background(), "cx1")
	if err == nil || rpcCode(err) != "send_now_unsupported" {
		t.Fatalf("expected send_now_unsupported, got %v", err)
	}
	// It must be the Codex reconcile refusal (no app-server route), not the legacy
	// "only Claude Code and Antigravity" pane-key refusal: proves the codex dispatch exists.
	if !strings.Contains(err.Error(), "app-server route") {
		t.Fatalf("expected the Codex app-server refusal, got %v", err)
	}

	// Unknown agents stay on the original hard refusal.
	n2 := &Node{panes: panes.SeededForTest(nil, map[string]host.Agent{"x1": {Agent: "some-other-cli"}}, nil)}
	if err := n2.sendQueuedNow(context.Background(), "x1"); err == nil || rpcCode(err) != "send_now_unsupported" {
		t.Fatalf("unknown agent must stay unsupported, got %v", err)
	}
}
