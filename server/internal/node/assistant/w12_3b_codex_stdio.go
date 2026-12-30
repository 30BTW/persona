// Wave 12-3b Codex app-server stderr watcher. The process struct and its
// mutex stay in the node root; this package owns line scanning, ANSI cleanup,
// the bounded tail and error logging through the narrow CodexStderrProc port.
package assistant

import (
	"io"
	"log"
	"strings"

	"github.com/nwverse/persona/server/internal/node/agentexec/light"
	"github.com/nwverse/persona/server/internal/node/nodekit"
)

// WatchCodexStderr keeps the last sanitized lines an app-server printed on
// stderr (what a failed start said) and logs its ERROR lines, until stderr
// ends. It closes the process's stderr-done channel on return.
func (p *Process) WatchCodexStderr(logger *log.Logger, agent, key string, stderr io.Reader) {
	if p.stderrDone != nil {
		defer close(p.stderrDone)
	}
	var tail []string
	light.LogLines(stderr, func(l string) {
		if strings.Contains(l, "ERROR") && !strings.Contains(l, "unrecognized configuration") {
			logger.Printf("assistant %s %s: %s", agent, key, nodekit.RedactSecrets(l))
		}
		if clean := strings.TrimSpace(stripANSI(l)); clean != "" {
			if tail = append(tail, clean); len(tail) > assistantStderrTail {
				tail = tail[1:]
			}
			p.keepStderr(tail)
		}
	})
}
