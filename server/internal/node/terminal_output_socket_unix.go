//go:build linux || darwin

package node

import (
	"net"
	"os"
	"syscall"

	"github.com/nwverse/persona/server/internal/nodeclient"
)

// The inherited listener may have outlived a change to node.sock's mode.
// Verify the path still names this Node's private socket and authenticate the
// peer's UID, including for connections accepted before a mode was repaired.
func (n *Node) terminalOutputSocketPrivate(c net.Conn) bool {
	path := nodeclient.SocketPath()
	addr, ok := c.LocalAddr().(*net.UnixAddr)
	if !ok || addr.Name != path || !terminalOutputPeerOwner(c) {
		return false
	}
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode()&os.ModeSocket == 0 || fi.Mode().Perm() != 0o600 {
		return false
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok || st.Uid != uint32(os.Geteuid()) {
		return false
	}
	n.sockMu.Lock()
	defer n.sockMu.Unlock()
	return n.sock != nil && os.SameFile(n.sock, fi)
}
