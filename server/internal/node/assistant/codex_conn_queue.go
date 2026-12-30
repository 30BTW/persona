package assistant

import (
	"context"
	"errors"
	"time"

	"github.com/nwverse/persona/server/internal/node/agentexec/agentutil"
	"github.com/nwverse/persona/server/internal/node/nodekit"
	"github.com/nwverse/persona/server/internal/node/sessionexec"
)

// QueuedTurnStarted: Codex took p's queued input up in a turn of its own.
func (p *Process) QueuedTurnStarted() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.busy, p.turnInterrupted, p.lastActive = true, false, time.Now()
}

// Turns is the thread, the turn that runs and the last one that ended.
func (c *CodexConn) Turns() (thread, turn, ended string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.threadID, c.turnID, c.endedTurnID
}

// SentNow: the app-server runs turn for a message sent now, whatever it said ended before.
func (c *CodexConn) SentNow(turn string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.turnID, c.endedTurnID = turn, ""
}

// QueueRecovery keeps what a queue edit of c may have lost.
func (c *CodexConn) QueueRecovery() *QueueRecovery { return &c.queueRecovery }

// DoubtedSend is the submission of thread a Send now steered whose removal from the queue is not confirmed.
// steerUnknown: whether the steer itself arrived is not known either.
func (c *CodexConn) DoubtedSend(thread string) (submissionID, clientMsgID string, steerUnknown bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if doubt := c.sendNowDoubt; doubt != nil && c.threadID == thread {
		return doubt.submissionID, doubt.clientMsgID, doubt.steerUnknown
	}
	return "", "", false
}

// DoubtSend notes that submission, and "" that none is in doubt any more.
func (c *CodexConn) DoubtSend(thread, submissionID, clientMsgID string, steerUnknown bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.threadID != thread {
		return
	}
	c.sendNowDoubt = nil
	if submissionID != "" {
		c.sendNowDoubt = &codexSendNowDoubt{steerUnknown: steerUnknown, submissionID: submissionID, clientMsgID: clientMsgID}
	}
}

// QueueInput is the assistant's own Codex process's; a connection to an app-server sends through its turns.
func (c *CodexConn) QueueInput(ctx context.Context, thread, clientID string, input []map[string]any) error {
	if clientID == "" {
		clientID = agentutil.NewUUID()
	}
	params := map[string]any{"threadId": thread, "input": input, "clientUserMessageId": clientID}
	var ack struct {
		QueuedSubmission struct {
			ID string `json:"id"`
		} `json:"queuedSubmission"`
	}
	err := c.Call(ctx, "thread/queue/add", params, &ack)
	var rejected *nodekit.CodexError
	if errors.As(err, &rejected) {
		return rejected
	}
	if err != nil {
		return sessionexec.Uncertain(err)
	}
	if ack.QueuedSubmission.ID == "" {
		return sessionexec.Uncertain(errors.New("Codex returned no queued message receipt"))
	}
	sessionexec.MarkQueued(ctx, false)
	return nil
}
