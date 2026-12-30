package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/assistantwire"
	nodeassistant "github.com/nwverse/persona/server/internal/node/assistant"
	"github.com/nwverse/persona/server/internal/node/compactbeforeinput"
	"github.com/nwverse/persona/server/internal/proto"
)

type idleCompactionInputKey struct{}

type idleCompactionInput struct {
	At     time.Time
	Policy *assistantwire.IdleCompaction
	Source *proto.MessageSource
}

// Called with typing and assistantLife held, after resuming a stopped process
// but before computing the snapshot delta or writing the unattended message.
func (n *Node) idleCompactBeforeInput(ctx context.Context, p *nodeassistant.Process) error {
	if _, a2a := ctx.Value(a2aIdleKey{}).(bool); a2a {
		if busy, compacting, _, _ := p.Activity(); busy || compacting {
			return a2aBusy()
		}
		// An A2A delivery has a short deadline and cannot start compaction.
		return nil
	}
	input, ok := ctx.Value(idleCompactionInputKey{}).(idleCompactionInput)
	if !ok {
		return nil
	}
	n.state.noteIdleCompactionInput(p.ID(), input.At, input.Policy, input.Source == nil) // a newly started main chat now has a record
	return compactbeforeinput.RunIdle(ctx, &compactGate{n: n, p: p}, n.state, p.ID(),
		compactbeforeinput.NewIdleInput(input.Policy, input.Source))
}
