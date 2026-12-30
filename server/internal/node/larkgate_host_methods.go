package node

import (
	"context"
	"errors"
	"time"

	larkgate "github.com/nwverse/persona/server/internal/node/larkgate"
	"github.com/nwverse/persona/server/internal/proto"
)

// larkCLI is what this connection knows of lark-cli, asking the user's login shell for the rest.
func (n *Node) larkCLI() larkgate.CLILookup { return n.larkKnown.Through(larkShellOutput) }

// larkMessagePreviewForVerdict previews a whole-command card (a command_gate rule or an unclassified wrapper) only
// when inline preview is enabled and the command is one clean send/reply call. The metadata lookup is the same
// bounded, read-only one the summary uses.
func (n *Node) larkMessagePreviewForVerdict(ctx context.Context, cfg proto.AssistantLark, v larkgate.LarkVerdict) *proto.ApprovalMessagePreview {
	if !larkgate.LarkPreviewEnabled(cfg) || !larkgate.LarkPreviewVerdictEligible(v) || !larkgate.LarkPreviewCallStatic(v.Calls[0]) {
		return nil
	}
	return larkgate.LarkMessagePreviewForCalls(cfg, v.Calls, larkgate.LarkCardContexts(ctx, n, cfg, v.Calls))
}

func larkShellOutput(ctx context.Context, script string) []byte {
	cmd := loginShell(ctx, script)
	run := oneShot(cmd)
	cmd.WaitDelay = time.Second
	out, _ := run.Output()
	return out
}

// Call adapts the node's RPC peer to larkgate.RelayPeer for card-context reads.
func (n *Node) Call(ctx context.Context, method string, in, out any) error {
	if n == nil || n.peer == nil {
		return errors.New("lark relay peer unavailable")
	}
	return n.peer.Call(ctx, method, in, out)
}
