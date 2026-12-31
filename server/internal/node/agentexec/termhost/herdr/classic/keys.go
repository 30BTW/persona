package classic

import "github.com/nwverse/persona/server/internal/node/agentexec/termhost/xtermkeys"

// KeyBytes is a key name's xterm bytes; false for a key with no bytes Persona knows.
func KeyBytes(k string) (string, bool) {
	return xtermkeys.KeyBytes(k)
}
