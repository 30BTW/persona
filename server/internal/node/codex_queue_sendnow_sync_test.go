//go:build !node_shard || node_codex

package node

import (
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func waitNodeCond(t *testing.T, label string, cond func() bool) {
	t.Helper()
	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(2 * time.Millisecond)
	defer tick.Stop()
	for !cond() {
		select {
		case <-deadline.C:
			t.Fatalf("timed out waiting for %s", label)
		case <-tick.C:
		}
	}
}

// fakeCodexQueue is the native queue of a thread that works on "review-turn", as its app-server "one" serves it.
type fakeCodexQueue struct {
	*remoteFixture
	id      string // the session
	listing func() // before each answer to thread/queue/list
	steer   func() // before each answer to turn/steer

	mu      sync.Mutex
	entries []map[string]any
	steered []string
}

func workingCodexQueue(t *testing.T, entries ...map[string]any) (*Node, *fakeCodexQueue) {
	t.Helper()
	n := remoteTestNode(t)
	home := t.TempDir()
	f, _ := connectRemoteFixture(t, n, home, "one", remoteRaw)
	q := &fakeCodexQueue{remoteFixture: f, id: n.registerCodex(home, remoteRaw, ""), listing: func() {}, steer: func() {}, entries: entries}
	if err := n.send(t.Context(), q.id, "seed", nil, sendOpts{}); err != nil {
		t.Fatal(err)
	}
	changeThread(n.codices.remotes["one"], func(t *remoteThread) { t.status, t.turn = proto.StatusWorking, "review-turn" })
	f.mu.Lock()
	f.response = q.answer
	f.mu.Unlock()
	return n, q
}

func (q *fakeCodexQueue) answer(method string, p map[string]any) (any, bool) {
	switch method {
	case "thread/queue/list":
		q.listing()
		q.mu.Lock()
		defer q.mu.Unlock()
		return map[string]any{"data": append([]map[string]any{}, q.entries...)}, true
	case "turn/steer":
		q.steer()
		q.mu.Lock()
		defer q.mu.Unlock()
		if inputs, ok := p["input"].([]any); ok && len(inputs) > 0 {
			if m, ok := inputs[0].(map[string]any); ok {
				if text, ok := m["text"].(string); ok {
					q.steered = append(q.steered, text)
				}
			}
		}
		return map[string]any{"turnId": "review-turn"}, true
	case "thread/queue/delete":
		q.mu.Lock()
		defer q.mu.Unlock()
		q.entries = slices.DeleteFunc(q.entries, func(e map[string]any) bool { return e["id"] == p["queuedSubmissionId"] })
		return map[string]any{"deleted": true}, true
	}
	return nil, false
}

// staleRow leaves queued in the last session list, as a list from before the queue changed.
func (q *fakeCodexQueue) staleRow(n *Node, queued ...string) {
	n.codices.mu.Lock()
	defer n.codices.mu.Unlock()
	if n.codices.lastRows == nil {
		n.codices.lastRows = map[string]proto.Session{}
	}
	n.codices.lastRows[q.id] = proto.Session{SessionID: q.id, Queued: queued}
}

func TestCodexSendNowUnderAppServerRouteWithoutPaneAgent(t *testing.T) {
	entry := queuedEntryFixture("q1", "app-server only marker")
	entry["clientUserMessageId"] = "sent-now"
	n, f := workingCodexQueue(t, entry)
	id := f.id
	n.echoes.expect(echoRecord{SessionID: id, ClientMsgID: "sent-now", SentAt: time.Now()})

	// Pure app-server session (no entry in the live rows) must still dispatch send_now directly to sendCodexQueuedNow.
	ctx := withSessionRoute(t.Context(), proto.SessionRouteRef{
		Kind: proto.SessionRouteAppServer, ID: "one",
	})
	if _, err := n.handleMethod(ctx, "session.queue.send_now", []byte(`{"session_id":"`+id+`"}`)); err != nil {
		t.Fatalf("pure app-server send_now must succeed without a pane agent: %v", err)
	}
	if f.count("turn/steer") != 1 || f.count("thread/queue/delete") != 1 {
		t.Fatalf("want 1 steer and 1 delete, got steer=%d delete=%d", f.count("turn/steer"), f.count("thread/queue/delete"))
	}

	if rec, _ := n.echoes.record(id, "sent-now"); rec.Consumed.IsZero() {
		t.Fatalf("Send now left no durable mark that the message ran: %+v", rec)
	}

	// A stale leased app_server route must surface route_unavailable rather than send_now_unsupported.
	staleCtx := withSessionRoute(t.Context(), proto.SessionRouteRef{
		Kind: proto.SessionRouteAppServer, ID: "gone",
	})
	_, err := n.handleMethod(staleCtx, "session.queue.send_now", []byte(`{"session_id":"`+id+`"}`))
	if got := rpcCode(err); got != codeRouteUnavailable {
		t.Fatalf("stale app_server route: want %s, got %q (%v)", codeRouteUnavailable, got, err)
	}
}

func TestCodexSendNowSerializesConcurrentCallsWithInputTurn(t *testing.T) {
	n, f := workingCodexQueue(t, queuedEntryFixture("q1", "only once"))
	id := f.id

	steerEntered := make(chan struct{})
	releaseSteer := make(chan struct{})
	var releaseOnce sync.Once
	release := func() { releaseOnce.Do(func() { close(releaseSteer) }) }
	t.Cleanup(release)
	var enterOnce sync.Once
	f.steer = func() {
		enterOnce.Do(func() { close(steerEntered) })
		<-releaseSteer
	}

	err1 := make(chan error, 1)
	go func() { err1 <- n.sendCodexQueuedNow(t.Context(), id) }()

	<-steerEntered

	err2 := make(chan error, 1)
	go func() { err2 <- n.sendCodexQueuedNow(t.Context(), id) }()

	// Wait until the second caller is serialized behind the first caller's inputTurn.
	waitNodeCond(t, "second sendCodexQueuedNow queued on inputTurn", func() bool {
		pending := n.execution().Input().Pending(id)
		return pending >= 2
	})

	if got := f.count("turn/steer"); got != 1 {
		t.Fatalf("concurrent sendCodexQueuedNow bypassed inputTurn serialization: steer=%d", got)
	}

	release()

	e1, e2 := <-err1, <-err2
	if e1 != nil {
		t.Fatalf("first sendCodexQueuedNow failed: %v", e1)
	}
	if rpcCode(e2) != "nothing_queued" {
		t.Fatalf("second concurrent sendCodexQueuedNow must see empty queue (nothing_queued), got %v", e2)
	}
	if steer, del := f.count("turn/steer"), f.count("thread/queue/delete"); steer != 1 || del != 1 {
		t.Fatalf("concurrent send_now must steer and delete once, got steer=%d delete=%d", steer, del)
	}
}

func TestCodexSendNowConsecutiveSendsIgnoreStaleLastCodexRow(t *testing.T) {
	n, f := workingCodexQueue(t, queuedEntryFixture("q1", "first follow-up"), queuedEntryFixture("q2", "second follow-up"))
	id := f.id

	// Stale sessions.list snapshot still holds both items across consecutive Send-now calls.
	f.staleRow(n, "first follow-up", "second follow-up")

	if err := n.sendCodexQueuedNow(t.Context(), id); err != nil {
		t.Fatalf("first sendCodexQueuedNow failed: %v", err)
	}
	if err := n.sendCodexQueuedNow(t.Context(), id); err != nil {
		t.Fatalf("second consecutive sendCodexQueuedNow must use fresh queue cache, not stale lastCodexRow: %v", err)
	}

	f.mu.Lock()
	gotSteered := slices.Clone(f.steered)
	f.mu.Unlock()
	if !slices.Equal(gotSteered, []string{"first follow-up", "second follow-up"}) {
		t.Fatalf("steered = %v, want [first follow-up, second follow-up]", gotSteered)
	}
	if got := n.codexQueuedTexts(id); len(got) != 0 {
		t.Fatalf("expected empty queue projection after both sends, got %v", got)
	}
}

func TestCodexQueueEditUpdatesProjectionCacheSynchronouslyAndUnblocksSendNow(t *testing.T) {
	n, f := workingCodexQueue(t, queuedEntryFixture("q1", "drop me"), queuedEntryFixture("q2", "send me next"))
	id := f.id

	n.rememberCodexQueueTexts(id, []string{"drop me", "send me next"})
	f.staleRow(n, "drop me", "send me next")

	refreshBlocked := make(chan struct{})
	releaseRefresh := make(chan struct{})
	var blockOnce sync.Once
	f.listing = func() {
		if f.count("thread/queue/delete") > 0 {
			blockOnce.Do(func() {
				close(refreshBlocked)
				<-releaseRefresh
			})
		}
	}

	ctx := withSessionRoute(t.Context(), proto.SessionRouteRef{Kind: proto.SessionRouteAppServer, ID: "one"})
	if _, err := n.editCodexQueue(ctx, id, []int{1}, []string{"drop me", "send me next"}); err != nil {
		t.Fatalf("editCodexQueue delete index 0: %v", err)
	}

	// Even before the background refresh completes, the projected queue cache must drop the deleted item.
	if got := n.codexQueuedTexts(id); !slices.Equal(got, []string{"send me next"}) {
		close(releaseRefresh)
		t.Fatalf("projected queue cache not updated synchronously after editCodexQueue: got %v, want [send me next]", got)
	}
	<-refreshBlocked
	close(releaseRefresh)
	waitNodeCond(t, "async codex queue refresh done", func() bool {
		return n.codexQueues.ActiveRefreshDone(id) == nil
	})

	// Immediate Send-now must send the remaining head ("send me next") even though lastCodexRow is stale.
	if err := n.sendCodexQueuedNow(ctx, id); err != nil {
		t.Fatalf("sendCodexQueuedNow after editCodexQueue failed: %v", err)
	}
	if got := n.codexQueuedTexts(id); len(got) != 0 {
		t.Fatalf("expected empty queue after sending remaining item, got %v", got)
	}

	// Deleting the sole queued item must synchronously clear the cache to a fresh empty state.
	f.mu.Lock()
	f.entries = []map[string]any{queuedEntryFixture("q3", "only item")}
	f.mu.Unlock()
	n.rememberCodexQueueTexts(id, []string{"only item"})
	if _, err := n.editCodexQueue(ctx, id, []int{}, []string{"only item"}); err != nil {
		t.Fatalf("editCodexQueue delete sole item: %v", err)
	}
	if got := n.codexQueuedTexts(id); len(got) != 0 {
		t.Fatalf("expected empty queue cache after deleting sole item, got %v", got)
	}
	if cached, fresh := n.codexCachedQueue(id); !fresh || len(cached) != 0 {
		t.Fatalf("expected fresh empty cached queue, got cached=%v fresh=%v", cached, fresh)
	}
	waitNodeCond(t, "final async codex queue refresh done", func() bool {
		return n.codexQueues.ActiveRefreshDone(id) == nil
	})
}
