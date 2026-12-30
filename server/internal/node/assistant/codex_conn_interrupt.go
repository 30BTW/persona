package assistant

import (
	"context"
	"slices"

	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdaemon"
)

// writesHeldLocked reports a message written to the CLI that it has not taken yet; p.mu is held.
func (p *Process) writesHeldLocked() bool { return slices.ContainsFunc(p.written, p.holdsLocked) }

// readThread asks the app-server for the thread without its turns or history.
func (c *CodexConn) readThread(ctx context.Context, threadID string) (W122InterruptThreadRead, error) {
	var native struct {
		Thread struct {
			ID     string
			Status struct {
				Type        string
				ActiveFlags []string
			}
		}
	}
	err := c.Call(ctx, "thread/read", struct {
		IncludeTurns bool   `json:"includeTurns"`
		ThreadID     string `json:"threadId"`
	}{IncludeTurns: false, ThreadID: threadID}, &native)
	return NewW122InterruptThreadRead(native.Thread.ID, native.Thread.Status.Type,
		codexdaemon.SessionStatus(native.Thread.Status.Type, native.Thread.Status.ActiveFlags)), err
}

func (c *CodexConn) interruptTurn(ctx context.Context, threadID, turnID string) error {
	return c.Call(ctx, "turn/interrupt", struct {
		ThreadID string `json:"threadId"`
		TurnID   string `json:"turnId"`
	}{ThreadID: threadID, TurnID: turnID}, nil)
}
