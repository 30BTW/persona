package assistant

import (
	"context"
	"encoding/json"

	"github.com/nwverse/persona/server/internal/node/agentexec"
)

// Serve registers the ask before it returns. ready, when given, is waited for before the question is put; false means
// it is no longer open and the ask is dropped. cancel ends ctx.
func (c *CodexConn) Serve(ctx context.Context, cancel context.CancelFunc, m agentexec.CodexMessage, ready func(context.Context) bool, decide CodexDecider) {
	key := string(m.ID)
	c.mu.Lock()
	if c.refuseAsks {
		// The process was atomically detached for a role-change restart: this ask
		// arrived too late to be answered, so refuse it outright rather than
		// registering a phone question that the stopping process would abandon.
		c.mu.Unlock()
		c.ReplyError(json.RawMessage(m.ID), -32000, "codex app-server is stopping")
		cancel()
		return
	}
	c.asks[key] = cancel
	c.mu.Unlock()
	go func() {
		defer func() {
			c.mu.Lock()
			delete(c.asks, key)
			c.mu.Unlock()
			cancel()
		}()
		if ready != nil && !ready(ctx) {
			return
		}
		result, err := decide(ctx, m.Method, json.RawMessage(m.Params))
		if err != nil {
			c.ReplyError(json.RawMessage(m.ID), -32601, err.Error())
			return
		}
		c.Reply(json.RawMessage(m.ID), result)
	}()
}

// CodexDecider works out the answer to one app-server request.
type CodexDecider func(ctx context.Context, method string, params json.RawMessage) (any, error)
