package node

// The 1Password CLI guard of the sessions this node starts: node/secgate/op_guard.go has its layers and the marker of the
// owner's per-machine choice.

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/nwverse/persona/server/internal/node/secgate"
)

// setOpGuard is node.configure op_guard: whether the sessions this node starts from now on get the 1Password CLI
// guard. It is a marker on disk (secgate.SetOpGuardAllowed) because the environment builders only know the node's directory
// and the shim of a running session reads it too.
func (n *Node) setOpGuard(on bool) {
	if err := secgate.SetOpGuardAllowed(n.dir, !on); err != nil {
		n.logf("op guard: keep the owner's choice (on=%t): %v", on, err)
	}
}

// prependPathList puts dir first in a colon/ListSeparator-delimited PATH without duplicating an existing entry.
func prependPathList(pathVal, dir string) string {
	if dir == "" {
		return pathVal
	}
	sep := string(os.PathListSeparator)
	cleanDir := filepath.Clean(dir)
	var parts []string
	parts = append(parts, dir)
	for _, p := range strings.Split(pathVal, sep) {
		if p == "" {
			continue
		}
		if filepath.Clean(p) == cleanDir {
			continue
		}
		parts = append(parts, p)
	}
	return strings.Join(parts, sep)
}

// withOpGuardEnv returns env with the 1Password CLI guard variables set and the shim directory prepended to PATH.
func withOpGuardEnv(env []string, nodeDir string) []string {
	if !secgate.OpGuardActive(nodeDir) {
		return env
	}
	_ = secgate.EnsureOpGuard(nodeDir)
	curPath := envValue(env, "PATH")
	if curPath == "" {
		curPath = os.Getenv("PATH")
	}
	out := withoutEnv(env, []string{secgate.OpBiometricUnlockEnv, secgate.OpConfigDirEnv, "PATH"})
	out = append(out,
		secgate.OpBiometricUnlockEnv+"=false",
		secgate.OpConfigDirEnv+"="+secgate.OpGuardConfigDir(nodeDir),
		"PATH="+prependPathList(curPath, secgate.OpGuardBinDir(nodeDir)),
	)
	return out
}
