//go:build !persona_without_computer_use && !persona_core_only

package node

// control.go wires the first-party persona_native control dialer to the Persona Input helper (PR1). It lives in the
// composition root rather than internal/node so the node root package keeps its size ratchet, and it reuses the
// shared screenport helper mechanics (private 0600 socket, one-time token, LaunchServices launch). The legacy scroll
// and Phone Screen protocols are untouched: the helper gets the additive --control mode on a separate connection.

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"

	"github.com/nwverse/persona/server/internal/node/computerport"
	"github.com/nwverse/persona/server/internal/node/screenport"
)

const controlHelperName = "Persona Input.app"

func init() {
	computerport.ProvideControlHost(controlHost{})
}

type controlHost struct{}

// ControlAvailable reports whether this node can currently serve persona_native: macOS with the Persona Input helper
// bundle installed. It is the static gate behind proto.PersonaControlStatus.Available; per-call handshake and
// permission readiness stay enforced on the helper connection.
func (controlHost) ControlAvailable(context.Context) bool {
	return runtime.GOOS == "darwin" && controlHelperPath() != ""
}

// DialControl opens one authenticated connection to Persona Input in --control mode.
func (controlHost) DialControl(ctx context.Context) (net.Conn, error) {
	if runtime.GOOS != "darwin" {
		return nil, errors.New("persona native control is only available on macOS")
	}
	helper := controlHelperPath()
	if helper == "" {
		return nil, errors.New("Persona Input helper is not installed")
	}
	return screenport.DialHelper(ctx, helper, "--control")
}

// controlHelperPath resolves the helper bundle without duplicating the node root's signing lifecycle: the managed
// signed copy under the Persona data bin directory first, then the installed Persona Link bundle, then an explicit
// PERSONA_INPUT_HELPER override for tests and unusual installs.
func controlHelperPath() string {
	if p := os.Getenv("PERSONA_INPUT_HELPER"); p != "" {
		if isHelperBundle(p) {
			return p
		}
	}
	candidates := []string{
		filepath.Join(screenport.HelperCopyDir(), controlHelperName),
		"/Applications/Persona Link.app/Contents/Helpers/" + controlHelperName,
		filepath.Join(homeDir(), "Applications/Persona Link.app/Contents/Helpers/"+controlHelperName),
	}
	for _, p := range candidates {
		if isHelperBundle(p) {
			return p
		}
	}
	return ""
}

func isHelperBundle(p string) bool {
	st, err := os.Stat(filepath.Join(p, "Contents", "MacOS", "PersonaInput"))
	return err == nil && !st.IsDir() && st.Mode()&0o111 != 0
}

func homeDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return home
}

var _ computerport.ControlHostBridge = controlHost{}
