package node

import (
	"context"
	"time"

	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/assistant/tuisubmit"
	"github.com/nwverse/persona/server/internal/proto"
)

func init() { nodeRPC("assistant.cancel_supervision", (*Node).assistantCancelSupervisionRPC) }

// A Persona conversation's queue (#4342). A message to a headless claude that is busy waits in Claude Code's own
// queue until its next step takes it in (mid-turn) or its turn ends. Its transcript notes the wait with no words
// (queue-operation enqueue without content, unlike a terminal's), so the node follows its stdout instead: every user
// message goes in with an id of the node's, and Claude Code's command_lifecycle says what became of that id
// (queued, started, cancelled, completed). The ones queued and not started yet are the session's Queued, shown above
// the composer as an Agent's typed-ahead input is (proto.Session.Queued).
//
// The queue strip's actions reach them over stream-json, not keys (an Agent's are keys in its pane, queue.go):
//   - take back, delete, move: cancel_async_message drops a waiting message by its id (cancelled false: it was
//     taken in meanwhile, and stays where it went); moved ones are written again in the new order, with new ids.
//   - send now: an interrupt with send_now, Claude Code's own send-now: the waiting messages reach the model at once,
//     whatever the turn was doing goes to the background or stops ("stopped"), and they start the next request.
//
// Measured on Claude Code 2.1.322. One that sends no command_lifecycle shows no queue, as before; one without these
// control requests answers them with an error, which the strip shows.

// queueNews is what the node does as a queue changes: it lists the sessions, and reads an unsure outcome again.
type queueNews struct{ n *Node }

func (q queueNews) QueueChanged()                 { q.n.notifySessions() }
func (q queueNews) QueueChangesSoon()             { q.n.notifySessionsSoon() }
func (q queueNews) QueueUncertain(id string)      { q.n.scheduleTUIInputReports(id) }
func (q queueNews) QueueJournal(id string) string { return tuisubmit.QueuePath(q.n.tuiInputPath(id)) }

func (n *Node) assistantEditQueue(ctx context.Context, id string, keep []int, expected []string) (proto.QueueEdit, error) {
	return n.assistantEditQueueRevision(ctx, id, keep, expected, "")
}

func (n *Node) assistantEditQueueRevision(ctx context.Context, id string, keep []int, expected []string, revision string) (proto.QueueEdit, error) {
	defer n.execution().Writes().Take(id)() // not while a message is on its way in
	// Nor while the process is taken or let go (assistantLife: a round's process retiring, assistant_round.go
	// roundSettled): the messages cancelled would be written into a process let go (Process.EditQueue).
	defer n.assistantExec().Life().Take(id)()
	return n.processes.EditQueue(ctx, id, keep, expected, revision, queueNews{n})
}

// inputWaiting applies the bridge's word on what waits for its typing, and on the message it took back.
func (n *Node) inputWaiting(p *nodeassistant.Process, waiting []string, withdrawn string) {
	n.echoes.MarkQueuedStatus(p.ID(), p.BridgeWaits(waiting, withdrawn), false, time.Now()) // other clients drop their copy of it
	n.notifySessionsSoon()
}

type cancelSupervisionParams struct {
	SessionID string `json:"session_id"`
}

func (n *Node) assistantCancelSupervisionRPC(ctx context.Context, p cancelSupervisionParams) (map[string]any, error) {
	cancelled, err := n.assistantCancelSupervision(ctx, p.SessionID)
	return map[string]any{"cancelled": cancelled}, err
}

// assistantCancelSupervision takes back the supervision messages written to conversation id that have not started
// yet (the manager's switch for automatic supervision messages, assistant.cancel_supervision): the ones Claude Code
// queued and the ones it has not acknowledged yet. cancel_async_message answers whether each was still waiting, so a
// message that started meanwhile stays where it went, and a turn that has started or what a transcript already shows
// is never taken back. It answers how many were cancelled; a conversation with nothing written, no live process or not
// on claude has none.
func (n *Node) assistantCancelSupervision(ctx context.Context, id string) (int, error) {
	defer n.execution().Writes().Take(id)() // not while a message is on its way in
	defer n.assistantExec().Life().Take(id)()
	cancelled, err := n.processes.Session(id).CancelSupervision(ctx)
	if cancelled > 0 {
		n.notifySessions()
	}
	return cancelled, err
}

// assistantSendNow gives claude what waits in its queue now (#4342), with Claude Code's own send-now: an interrupt with
// send_now, which ends nothing outside the turn and cancels nothing queued.
func (n *Node) assistantSendNow(ctx context.Context, id string) error {
	_, err := n.assistantSendNowResult(ctx, id)
	return err
}

func (n *Node) assistantSendNowRPC(ctx context.Context, id string) error {
	sent, err := n.assistantSendNowResult(ctx, id)
	if err == nil && !sent {
		return refusal("queue_reconciled", "Only the previous delivery was checked. No new message was sent.", nil)
	}
	return err
}

func (n *Node) assistantSendNowResult(ctx context.Context, id string) (bool, error) {
	defer n.execution().Writes().Take(id)()
	return n.processes.SendWaitingNow(ctx, id, displayedRevision(ctx), queueNews{n})
}
