//go:build windows

package nodeclient

import (
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/identity"
)

// SocketPath is where hook and mcp subprocesses reach the node. On Windows, node.sock lives inside
// the DACL-isolated subdirectory <dataDir>\run\sock\node.sock (protected current-user + SYSTEM
// DACL) so it never inherits broader parent ACEs such as CodexSandboxUsers:(I)(M).
func SocketPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(identity.SocketDir(home), "run", "sock", "node.sock")
}

// LegacySocketPath is the pre-isolation top-level node.sock path on Windows, used only as a
// dial fallback during N/N-1 rolling upgrades while an older node still listens there.
func LegacySocketPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(identity.SocketDir(home), "node.sock")
}

// socketPathFor is SocketPath for the node using dataDir. Unlike SocketPath it does not read
// PERSONA_HOME, so a second node can probe another data directory.
func socketPathFor(dataDir string) string {
	return filepath.Join(dataDir, "run", "sock", "node.sock")
}

func socketPathsFor(dataDir string) []string {
	return []string{socketPathFor(dataDir), filepath.Join(dataDir, "node.sock")}
}
