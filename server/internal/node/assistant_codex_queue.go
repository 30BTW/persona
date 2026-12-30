package node

import (
	"context"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/proto"
)

// assistantQueueID is the public id of c's conversation, which its queue is kept under. It is read under the process's
// lock: Codex may name the conversation while a notification about its queue is handled.
func assistantQueueID(c *nodeassistant.CodexConn) string { return string(c.Process().Identity().ID) }

// The private app-server shares the projection cache with the session list.
func (n *Node) rememberAssistantCodexQueue(ctx context.Context, c *nodeassistant.CodexConn, thread string) {
	if c != nil && thread != "" {
		nodeassistant.RememberCodexQueue(ctx, &n.codexQueues, c.QueueRecovery(), nodeassistant.QueueCall(c.Call), c.Process().Identity().ID, thread)
	}
}

func (n *Node) refreshAssistantCodexQueue(c *nodeassistant.CodexConn, thread string) {
	if c == nil || thread == "" {
		return
	}
	nodeassistant.RefreshCodexQueue(&n.codexQueues, &codexRemote{wire: c}, c.Process().Identity().ID, thread, func(r *codexRemote) (*nodeassistant.QueueRecovery, nodeassistant.CodexQueueCallFunc) {
		return r.wire.QueueRecovery(), nodeassistant.QueueCall(r.wire.Call)
	}, func() { n.notifySessionsSoon() })
}

func (n *Node) assistantCodexSendNow(ctx context.Context, p *nodeassistant.Process) (bool, error) {
	c := p.Codex()
	if c == nil {
		return false, refusal("queue_unsupported", "No live Codex connection.", nil)
	}
	defer c.QueueRecovery().Begin()()
	d := w123SendNowDeps{n, c, p}
	thread, _, _ := d.ThreadSnapshot()
	pending, _, _ := d.SendNowDoubt(thread)
	if err := nodeassistant.CodexSendNow(ctx, nodeassistant.QueueCall(c.Call), d); err != nil {
		return false, err
	}
	n.notifySessions()
	return pending == "", nil
}

type w123SendNowDeps struct {
	n *Node
	c *nodeassistant.CodexConn
	p *nodeassistant.Process
}

func (d w123SendNowDeps) ThreadSnapshot() (thread, turnID, endedTurn string) {
	return d.c.Turns()
}

func (d w123SendNowDeps) TurnStarted(id string) {
	d.c.SentNow(id)
	d.p.QueuedTurnStarted()
}

func (d w123SendNowDeps) CachedWant(string) ([]string, string, bool, *nodeassistant.QueueRecovery) {
	texts, revision, fresh := d.n.codexQueues.CachedRevision(assistantQueueID(d.c), time.Now(), codexQueueCacheTTL)
	return texts, revision, fresh, d.c.QueueRecovery()
}

func (d w123SendNowDeps) RememberTexts(_ string, texts []string, revision string) {
	d.n.codexQueues.RememberRevision(assistantQueueID(d.c), texts, revision, time.Now())
}

func (d w123SendNowDeps) RememberQueue(ctx context.Context, thread string) {
	d.n.rememberAssistantCodexQueue(ctx, d.c, thread)
}

func (d w123SendNowDeps) EditState(thread string) (string, *nodeassistant.QueueRecovery) {
	pending, _, _ := d.SendNowDoubt(thread)
	return pending, d.c.QueueRecovery()
}

func (d w123SendNowDeps) FinishEdit(ctx context.Context, thread string, failed bool, move *nodeassistant.QueueMove) {
	if failed {
		d.c.QueueRecovery().Track(move)
		d.n.refreshAssistantCodexQueue(d.c, thread)
		return
	}
	d.RememberQueue(ctx, thread)
	d.n.notifySessions()
}

func (d w123SendNowDeps) SendNowDoubt(thread string) (submissionID, clientMsgID string, steerUnknown bool) {
	return d.c.DoubtedSend(thread)
}

func (d w123SendNowDeps) SetSendNowDoubt(thread, submissionID, clientMsgID string, steerUnknown bool) {
	d.c.DoubtSend(thread, submissionID, clientMsgID, steerUnknown)
}

func (n *Node) assistantCodexEditQueue(ctx context.Context, p *nodeassistant.Process, keep []int, expected []string, revision string) (proto.QueueEdit, error) {
	c := p.Codex()
	if c == nil {
		return proto.QueueEdit{}, refusal("queue_unsupported", "this conversation's agent takes messages as they come: nothing waits", nil)
	}
	defer c.QueueRecovery().Begin()()
	d := w123SendNowDeps{n, c, p}
	thread, _, _ := d.ThreadSnapshot()
	if thread == "" {
		return proto.QueueEdit{}, refusal("nothing_queued", "No Codex thread.", nil)
	}
	return nodeassistant.CodexEditQueue(ctx, nodeassistant.QueueCall(c.Call), d, thread, keep, expected, revision)
}
