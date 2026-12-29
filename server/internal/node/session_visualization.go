package node

import (
	"cmp"
	"context"
	"fmt"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orcahost"
	filelocal "github.com/nwverse/persona/server/internal/node/machineops/local"
	"github.com/nwverse/persona/server/internal/node/secgate"
	"github.com/nwverse/persona/server/internal/transcript"
)

// visualizationHTML reads one visualization item's HTML/SVG fragment: an Orca chat's page through Orca, by its bare name,
// any other after strict session-scoped containment, symlink, extension, and size checks in secgate.
func (n *Node) visualizationHTML(ctx context.Context, sessionID, itemID string) (string, error) {
	f, err := n.file(sessionID)
	if err != nil {
		return "", n.readErr(sessionID, err)
	}
	n.refresh(sessionID, f)
	it, err := f.Full(itemID)
	if err != nil {
		return "", fmt.Errorf("session %s: %w", sessionID, err)
	}
	if it.Visualization == nil {
		return "", fmt.Errorf("no visualization %s in session %s", itemID, sessionID)
	}
	src, _ := n.codexSource(sessionID)
	if page, ok := transcript.OrcaVisualFile(it.Visualization.Path); ok {
		parent, _, _ := strings.Cut(sessionID, subagentSep)
		return orcahost.ReadVisual(ctx, orcaClient(), orca.ChatOf(n.orcaChatSessions(), orcaBookPath(), parent, src.thread), page, filelocal.PreviewSessionImage)
	}
	if !f.Meta().Codex {
		return secgate.ReadClaude(f.Where(), sessionID, it.Visualization.Path)
	}
	home, ownerID := n.codexHome(), cmp.Or(src.thread, sessionID)
	if n.sessionScope == nil {
		home = cmp.Or(src.home, n.legacyCodexHome())
	}
	return secgate.ReadCodex(home, ownerID, mainThread(home, ownerID), it.Visualization.Path, validID)
}
