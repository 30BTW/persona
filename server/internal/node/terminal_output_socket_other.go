//go:build !linux && !darwin

package node

import (
	"net"
	"runtime"
)

// Windows checks the socket's DACL when binding and rejects restricted peer
// identities before dispatch. Other platforms lack a supported peer UID check.
func (n *Node) terminalOutputSocketPrivate(net.Conn) bool {
	return runtime.GOOS == "windows"
}
