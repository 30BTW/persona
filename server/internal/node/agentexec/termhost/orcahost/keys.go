package orcahost

import "github.com/nwverse/persona/server/internal/node/agentexec/termhost/xtermkeys"

// KeyBytes is a key name's xterm bytes; false for a key with no bytes Persona knows.
func KeyBytes(k string) (string, bool) {
	return xtermkeys.KeyBytes(k)
}

// orcaTypes reports whether the key's bytes type text into the program (a printable character,
// alone or after alt's ESC), as opposed to a control or navigation key.
func orcaTypes(b string) bool {
	return xtermkeys.IsTypingKey(b)
}
