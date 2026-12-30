package assistant

import (
	"context"

	"github.com/nwverse/persona/server/internal/node/agentexec"
	"github.com/nwverse/persona/server/internal/node/agentexec/cursor"
)

// cursorCarrier is a conversation Cursor runs over ACP. A message goes to it once, and its answer accepts no input of the
// owner's: a Stop before it stays what ended the conversation.
type cursorCarrier struct {
	driver       agentexec.Sender
	modeExplicit bool
}

// ThroughCursor has the request's message go to d. modeExplicit: the caller chose the permission mode.
func (t *Target) ThroughCursor(d agentexec.Sender, modeExplicit bool) {
	t.in.carrier = cursorCarrier{driver: d, modeExplicit: modeExplicit}
}

func (c cursorCarrier) send(ctx context.Context, t Target, r agentexec.SendRequest) (agentexec.SendAnswer, error) {
	id := string(t.Binding().SessionID)
	return c.driver.Send(ctx, agentexec.SessionBinding(id),
		cursor.AssistantSend(ctx, id, r.Text, r.Context, r.Images, c.modeExplicit, r.Mode, r.Model, r.Effort))
}
