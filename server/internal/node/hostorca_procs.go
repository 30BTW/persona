package node

import (
	"runtime"

	"github.com/nwverse/persona/server/internal/node/agentexec/termhost/orca"
)

// scanOrcaProcs lists this user's supported agent processes in front in Orca's terminals. Linux and the macOS/ps path
// are implemented in the orca execution package; Windows reads the process table through scanOrcaProcsOS here.
func scanOrcaProcs() (map[string][]orca.Proc, error) {
	if runtime.GOOS == "windows" {
		return scanOrcaProcsOS()
	}
	return orca.Scan()
}
