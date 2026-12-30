package sessionexec

import "strings"

// IsExitCommand reports whether text is the agent's exit slash command.
func IsExitCommand(text string) bool {
	switch strings.TrimSpace(text) {
	case "/exit", "/quit":
		return true
	}
	return false
}
