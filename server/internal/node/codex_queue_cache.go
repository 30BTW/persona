package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/node/codexqueue"
	"github.com/nwverse/persona/server/internal/proto"
)

// codexQueueCacheTTL bounds how long a projected app-server queue is shown without a
// thread/queue/changed refresh. Session listing reads this cache only (never an RPC on the
// hot path); a queue/add updates it immediately and queue/changed refreshes it async (#21867).
var codexQueueCacheTTL = 30 * time.Second

func (n *Node) rememberCodexQueueTexts(sessionID string, texts []string) {
	n.codexQueues.Remember(sessionID, texts, time.Now())
}

func (n *Node) appendCodexQueueText(sessionID, text string) {
	n.codexQueues.Append(sessionID, text, time.Now(), codexQueueCacheTTL)
}

func (n *Node) codexCachedQueue(sessionID string) ([]string, bool) {
	return n.codexQueues.Cached(sessionID, time.Now(), codexQueueCacheTTL)
}

func (n *Node) codexQueuedTexts(sessionID string) []string {
	texts, _ := n.codexCachedQueue(sessionID)
	return texts
}

// codexTerminalQueueDispatch is whether a message sent to the terminal of a Codex goes to its app-server instead: the
// one that runs the thread there has a turn under way.
func (n *Node) codexTerminalQueueDispatch(ctx context.Context, id string) (bool, error) {
	route, routed := sessionRouteFrom(ctx)
	if !routed || route.Kind != proto.SessionRouteTerminal {
		return false, nil
	}
	if _, err := n.paneForRoute(id, route); err != nil {
		return false, err
	}
	c, t, err := n.codexOwner(id)
	return err == nil && c.wire != nil && t.id != "" &&
		(t.status == proto.StatusWorking || t.status == proto.StatusBlocked || t.turn != ""), nil
}

// refreshCodexQueueFromWire lists every queue page for one live remote and replaces the
// cached projection. Called from the queue/changed notification and after queue mutations; it
// coalesces per-session refreshes and fences stale responses against newer writes/triggers
// without blocking session listing.
func (n *Node) refreshCodexQueueFromWire(c *codexRemote, threadID string) {
	if c == nil || c.wire == nil || threadID == "" {
		return
	}
	home := c.spec.Home
	sessionID := n.codexSessionIDFor(home, threadID)
	n.codexQueues.Refresh(sessionID, c, func(cur *codexRemote, _ string) ([]string, []string, error) {
		return listCodexQueueSnapshot(cur, threadID)
	}, func(_ *codexRemote, clientIDs []string) {
		n.observeCodexQueueSnapshot(sessionID, home, threadID, clientIDs, codexqueue.SourceWire, true)
		n.notifySessionsSoon()
	})
}

func listCodexQueueSnapshot(c *codexRemote, threadID string) ([]string, []string, error) {
	if c == nil || c.wire == nil {
		return nil, nil, context.Canceled
	}
	baseCtx := c.ctx
	if baseCtx == nil {
		baseCtx = context.Background()
	}
	ctx, cancel := context.WithTimeout(baseCtx, 8*time.Second)
	defer cancel()
	entries, err := codexqueue.NewThread(c.wire.Call, threadID).List(ctx)
	if err != nil {
		return nil, nil, err
	}
	texts, clientIDs := codexqueue.ExtractSnapshot(entries)
	return texts, clientIDs, nil
}

// sendNowTurn is the turn of t a queued message can join now, "" when none runs; interrupted is then whether the thread's
// queue waits because its last turn was stopped.
func (c *codexRemote) sendNowTurn(ctx context.Context, t remoteThread) (turn string, interrupted bool) {
	c.mu.Lock()
	if live, ok := c.threads[t.id]; ok {
		t = live
	}
	c.mu.Unlock()
	if t.turn != "" && t.turn != t.ended && (t.status == proto.StatusWorking || t.status == proto.StatusBlocked || t.status == "") {
		return t.turn, false
	}
	id, paused, ok := c.turnState(ctx, t.id)
	switch {
	case !ok:
		return "", t.interrupted
	case id != "" && id != t.ended:
		return id, false
	}
	return "", paused
}

// sendCodexQueuedNow delivers the first queued follow-up now. While a turn runs it joins that turn (#21867). After an
// interrupted turn, which stops Codex from draining its queue, it starts the next one (#34268). After a turn that ended
// by itself it is refused: Codex is about to run it.
func (n *Node) sendCodexQueuedNow(ctx context.Context, id string) error {
	unlock, err := n.inputTurn(ctx, id)
	if err != nil {
		return err
	}
	defer unlock()
	c, t, err := n.codexOwnerCtx(ctx, id)
	if rpcCode(err) == codeRouteUnavailable {
		return err
	}
	if err != nil || c.wire == nil || t.id == "" {
		return refusal("send_now_unsupported", "This Codex conversation has no shared app-server route Persona can send through.", nil)
	}
	want := ""
	if cached, fresh := n.codexCachedQueue(id); fresh {
		if len(cached) > 0 {
			want = cached[0]
		}
	} else if row, ok := n.lastCodexRow(id); ok && len(row.Queued) > 0 {
		want = row.Queued[0]
	}
	queue := codexqueue.NewThread(c.wire.Call, t.id)
	consumed := func(clientID string) { n.markCodexQueuedConsumed(id, clientID) }
	var left []string
	switch turn, interrupted := c.sendNowTurn(ctx, t); {
	case turn != "":
		left, err = queue.Steer(ctx, want, turn, consumed)
	case interrupted:
		left, err = queue.Start(ctx, want, func(clientID, turn string) {
			consumed(clientID)
			c.queueStarted(t.id, turn)
		})
	default:
		err = refusal("send_now_unsupported", "The Codex turn just ended, so Send now cannot steer into it without starting a new turn.", nil)
	}
	if err != nil {
		return err
	}
	n.rememberCodexQueueTexts(id, left)
	n.notifyCodex()
	n.notifySessionsSoon()
	return nil
}

// queueStarted notes the turn a queued message started, before Codex reports it.
func (c *codexRemote) queueStarted(thread, turn string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	t, ok := c.threads[thread]
	if !ok {
		return
	}
	t.interrupted, t.externalTurn, t.status = false, false, proto.StatusWorking
	if turn != "" {
		t.turn, t.personaTurn = turn, turn
	}
	t.revision++
	c.threads[thread] = t
}

// editCodexQueue takes one entry off the queue: a deletion, or the start of an edit, which puts the entry back in the
// composer at its place in the queue this answers with.
func (n *Node) editCodexQueue(ctx context.Context, id string, keep []int, shown []string) ([]string, error) {
	edit, err := codexqueue.PlanEdit(keep, shown)
	if err != nil {
		return nil, err
	}
	unlock, err := n.inputTurn(ctx, id)
	if err != nil {
		return nil, err
	}
	defer unlock()
	c, t, err := n.codexOwnerCtx(ctx, id)
	if err != nil {
		return nil, err
	}
	if c.wire == nil || t.id == "" || t.parent != "" {
		return nil, refusal("queue_edit_unsupported", "This Codex conversation has no writable app-server queue.", nil)
	}
	queue := codexqueue.NewThread(c.wire.Call, t.id)
	entry, err := edit.Find(ctx, queue)
	if err != nil {
		return nil, err
	}
	if err = queue.Delete(ctx, entry); err == nil {
		n.rememberCodexQueueTexts(id, edit.Left())
		n.markCodexQueuedWithdrawn(id, entry.ClientMsgID(), nil)
	}
	n.refreshCodexQueueFromWire(c, t.id)
	if err != nil {
		return nil, err
	}
	n.notifyCodex()
	n.notifySessionsSoon()
	return shown, nil
}
