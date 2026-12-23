//go:build unix

package nodecmd

import (
	"os"
	"os/signal"
	"syscall"
)

// handleStdioSIGPIPE tells the Go runtime to deliver SIGPIPE to a channel
// rather than terminating the process when writes to stdout or stderr hit a
// broken pipe (such as an SSH session closing while the stdio node stops its
// companions). It uses signal.Notify instead of signal.Ignore so child
// processes spawned via exec keep the default SIGPIPE disposition.
func handleStdioSIGPIPE() func() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, syscall.SIGPIPE)
	return func() {
		signal.Stop(ch)
	}
}
