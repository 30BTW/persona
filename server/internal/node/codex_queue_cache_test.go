//go:build !node_shard || node_codex

package node

import (
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/proto"
)

func activeCodexQueueRefreshDone(n *Node, threadID string) <-chan struct{} {
	return n.codexQueues.ActiveRefreshDone(threadID)
}

func waitCodexQueueRefreshDone(t *testing.T, done <-chan struct{}) {
	t.Helper()
	if done == nil {
		return
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for codex queue refresh goroutine to exit")
	}
}

func TestCodexQueueRefreshCoalescesBurstAndRepollsOnce(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, c := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.codexSessionIDFor(c.spec.Home, remoteRaw)

	started1 := make(chan struct{})
	release1 := make(chan struct{})
	var calls atomic.Int32
	var staleVisibleDuringRepoll atomic.Bool

	f.mu.Lock()
	f.response = func(method string, _ map[string]any) (any, bool) {
		if method != "thread/queue/list" {
			return nil, false
		}
		nCall := calls.Add(1)
		if nCall == 1 {
			close(started1)
			<-release1
			return map[string]any{"data": []any{queuedEntryFixture("q1", "stale-v1")}}, true
		}
		if nCall == 2 && len(n.codexQueuedTexts(id)) > 0 {
			staleVisibleDuringRepoll.Store(true)
		}
		return map[string]any{"data": []any{queuedEntryFixture("q2", "fresh-v2")}}, true
	}
	f.mu.Unlock()

	n.refreshCodexQueueFromWire(c, remoteRaw)
	<-started1
	done := activeCodexQueueRefreshDone(n, id)
	if done == nil {
		t.Fatal("expected active refresh state while list RPC is in flight")
	}

	// Burst of refresh triggers while call #1 is in flight must coalesce into a single repoll.
	n.refreshCodexQueueFromWire(c, remoteRaw)
	n.refreshCodexQueueFromWire(c, remoteRaw)
	n.refreshCodexQueueFromWire(c, remoteRaw)

	close(release1)
	waitCodexQueueRefreshDone(t, done)

	if staleVisibleDuringRepoll.Load() {
		t.Fatal("invalidated pre-repoll snapshot must not be committed before repoll finishes")
	}
	want := []string{"fresh-v2"}
	if got := n.codexQueuedTexts(id); !reflect.DeepEqual(got, want) {
		t.Fatalf("queue projection = %v, want %v", got, want)
	}
	if got := calls.Load(); got != 2 {
		t.Fatalf("expected 1 initial + 1 coalesced repoll list RPC, got %d", got)
	}
	if activeCodexQueueRefreshDone(n, id) != nil {
		t.Fatal("refreshing entry must be cleared after completion")
	}
}

func TestCodexQueueRefreshCancelsWhenRemoteCloses(t *testing.T) {
	n := remoteTestNode(t)
	home := t.TempDir()
	f, c := connectRemoteFixture(t, n, home, "one", remoteRaw)
	id := n.codexSessionIDFor(c.spec.Home, remoteRaw)

	started := make(chan struct{})
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })

	f.mu.Lock()
	f.response = func(method string, _ map[string]any) (any, bool) {
		if method != "thread/queue/list" {
			return nil, false
		}
		close(started)
		<-release
		return map[string]any{"data": []any{}}, true
	}
	f.mu.Unlock()

	n.refreshCodexQueueFromWire(c, remoteRaw)
	<-started
	done := activeCodexQueueRefreshDone(n, id)

	// Closing the remote cancels c.ctx; the refresh must exit immediately rather than waiting 8s.
	c.close()
	waitCodexQueueRefreshDone(t, done)
	if activeCodexQueueRefreshDone(n, id) != nil {
		t.Fatal("refreshing entry must be cleared after cancellation")
	}
}

// Two homes can hold a thread of the same id (a copied home): what waits in one is not shown, or sent, in the other.
func TestCodexQueueTextsStayWithTheirHome(t *testing.T) {
	n := remoteTestNode(t)
	row := func(id string) []string {
		s := proto.Session{SessionID: id, Agent: "codex", Capabilities: &proto.SessionCapabilities{}}
		n.codexPaneControls(&s, quickMeta{})
		return s.Queued
	}
	serve := func(name, text string) (*codexRemote, string) {
		home := t.TempDir()
		f, c := connectRemoteFixture(t, n, home, name, remoteRaw)
		f.mu.Lock()
		f.response = func(method string, _ map[string]any) (any, bool) {
			return map[string]any{"data": []any{queuedEntryFixture("q", text)}}, method == "thread/queue/list"
		}
		f.mu.Unlock()
		return c, n.registerCodex(home, remoteRaw, "")
	}
	first, firstID := serve("one", "waits in the first")
	second, secondID := serve("two", "waits in the second")

	first.message(agentexec.CodexMessage{Method: "thread/queue/changed", Params: agentexec.CodexPayload(`{"threadId":"` + remoteRaw + `"}`)})
	waitNodeCond(t, "the first queue", func() bool { return len(row(firstID)) > 0 })
	if got := row(secondID); len(got) != 0 {
		t.Fatalf("the second home's session shows %q", got)
	}
	n.refreshCodexQueueFromWire(second, remoteRaw)
	waitNodeCond(t, "the second queue", func() bool { return len(row(secondID)) > 0 })
	n.appendCodexQueueText(secondID, "sent to the second")
	if got, want := row(firstID), []string{"waits in the first"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the first home's session shows %q, want %q", got, want)
	}
	if got, want := row(secondID), []string{"waits in the second", "sent to the second"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the second home's session shows %q, want %q", got, want)
	}
}
