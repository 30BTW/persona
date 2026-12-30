package node

import (
	"context"
	"crypto/sha256"
	"strings"
	"time"

	"github.com/nwverse/persona/server/internal/host"
	"github.com/nwverse/persona/server/internal/node/agentexec/codex"
	"github.com/nwverse/persona/server/internal/node/agentexec/modelpool"
	"github.com/nwverse/persona/server/internal/node/sessionexec/panes"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/screen"
)

// foregroundStallHostExcluded keeps hosts whose panes are not readable foreground terminals out of stall sampling.
func foregroundStallHostExcluded(s *proto.Session) bool {
	return host.ParsePane(s.PaneID).Kind == host.Botmux
}

func foregroundScreenUsable(agent, text string) bool {
	plain := screen.Plain(text)
	if strings.TrimSpace(plain) == "" || screen.Choosing(plain) || screen.ParseDialog(plain) != nil {
		return false
	}
	switch agent {
	case "codex", traexAgent:
		return codex.ForegroundScreen(plain)
	case "claude":
		return !screen.ClaudeHasRunningTask(plain)
	}
	return true
}

func (n *Node) captureForegroundStall(o *panes.ForegroundStallObservation) {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	text, err := n.readPane(ctx, o.Pane(), "visible", 80)
	usable := err == nil && foregroundScreenUsable(o.Agent(), text)
	var fingerprint [sha256.Size]byte
	if usable {
		fingerprint = screen.ProgressFingerprint(text)
	}
	n.foregroundStall.Finish(o, time.Now(), usable, fingerprint)
}

// The manager fills PendingInteractions. The node can already see these
// local approvals and asks, even when the pane host still says Working.
func (n *Node) waitsForInput(id string) bool {
	return n.questionWaits(id) || n.cx.hasApproval(id) || n.cx.hasOutsideAsk(id) || n.allowDialog(id) != ""
}

// waitsOnNotice: all that is known to wait in session id is what its terminal showed after an allow, and that is the
// notice or /effort picker on its screen, text: dismiss_notice may close it.
func (n *Node) waitsOnNotice(id, text string) bool {
	return !n.questionWaits(id) && !n.cx.hasApproval(id) && !n.cx.hasOutsideAsk(id) && n.allowDialog(id) == screen.DialogHead(text) &&
		(screen.NoticeOnly(text) || modelpool.EffortPickerShown(text))
}

// questionWaits: a hook or Persona's plugin waits for the answer to a question of session id.
func (n *Node) questionWaits(id string) bool {
	return n.activeAskTable().Active(id) || n.ccPlugins.hasActivePermission(id)
}
