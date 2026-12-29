package node

import (
	"context"
	"time"

	"github.com/nwverse/persona/server/internal/dialogwire"
	"github.com/nwverse/persona/server/internal/node/agentexec/claude/peer"
)

// The Claude Code peer-inbox wire, socket dial and transcript confirmation
// core live in the execution-domain package node/agentexec/claude/peer. This
// file retains only the thin constants and wrappers still referenced by sibling
// root files outside the W13-3H slice.
const (
	peerSender        = peer.Sender
	peerModeBypass    = peer.ModeBypass
	peerModePrompting = peer.ModePrompting

	peerNext = peer.Next
	peerNow  = peer.Now

	peerUnsupported = peer.CodeUnsupported
	peerUnreachable = peer.CodeUnreachable
	peerUnconfirmed = peer.CodeUnconfirmed
	peerHeld        = peer.CodeHeld
	peerCommand     = peer.CodeCommand

	peerNoInboxMsg     = peer.MsgNoInbox
	peerUnreachMsg     = peer.MsgUnreach
	peerUnconfirmedMsg = peer.MsgUnconfirmed
	peerHeldMsg        = peer.MsgHeld
	peerCommandMsg     = peer.MsgCommand
)

// peerConfirmWait is how long a send waits for the session to write that it
// took the message. It stays in node so shared testkit_shard_claude_test.go
// can shorten it.
var peerConfirmWait = 6 * time.Second

func withRelayFrom(ctx context.Context, from dialogwire.HeldSend, machine string) context.Context {
	return peer.WithRelayFrom(ctx, from, machine)
}

// peerOf is c's inbox, ok false when its file names none.
func peerOf(c claudeProc) (peer.Peer, bool) {
	return peer.NewPeer(c.pid, c.MessagingSocketPath, c.PeerProtocol, c.dir)
}

func peerSendAt(ctx context.Context, p peer.Peer, sessionID, text, priority string) error {
	return peer.SendAt(ctx, p, sessionID, text, priority, agentPromptLanguage(ctx))
}

func peerReachable(p peer.Peer) bool { return peer.Reachable(p) }

func peerNeedle(text string) string { return peer.Needle(text) }

func peerSeen(path string, offset int64, needle string) bool { return peer.Seen(path, offset, needle) }
