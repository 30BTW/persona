//go:build !windows

package nodeclient

import (
	"os"
	"path/filepath"

	"github.com/nwverse/persona/server/internal/identity"
)

// SocketPath is where hook and mcp subprocesses reach the node.
func SocketPath() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(identity.SocketDir(home), "node.sock")
}

// socketPathFor is SocketPath for the node using dataDir. Unlike SocketPath it does not read
// PERSONA_HOME, so a second node can probe another data directory.
func socketPathFor(dataDir string) string {
	home, _ := os.UserHomeDir()
	return filepath.Join(identity.SocketDirForData(home, dataDir), "node.sock")
}

func socketPathsFor(dataDir string) []string { return []string{socketPathFor(dataDir)} }

// LegacySocketPath returns the former top-level node.sock path on platforms that moved the socket
// into a DACL-isolated subdirectory, or "" elsewhere.
func LegacySocketPath() string { return "" }
