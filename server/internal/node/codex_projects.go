package node

import (
	"github.com/nwverse/persona/server/internal/node/agentexec/codex/codexdesktop"
)

// Native project metadata is read to place new desktop chats in an existing
// project. Persona does not write the desktop project's database or sidebar state.
// The pagination, most-specific-root selection and alias parsing rules live in
// agentexec/codex/codexdesktop (W10-1a2).

// readCodexProjectSelection is a read-only snapshot seam for selection tests.
var readCodexProjectSelection = codexDesktopProjectSnapshot

// parseCodexDesktopProjectID resolves a catalog source id to the current home's
// native API id. Migrated projects keep their legacy catalog identity, so a
// verified native-to-legacy alias must be reversed before using projectId.
func parseCodexDesktopProjectID(home, sourceID string) (string, error) {
	return codexdesktop.ParseProjectID(
		home, sourceID,
		func(h string) string { return canonicalCodexHome(h, "") },
		func(h, id string) string { return codexDesktopProjectID(h, id) },
		func(h string) (codexdesktop.ProjectSnapshot, error) {
			return readCodexProjectSelection(h)
		},
	)
}
