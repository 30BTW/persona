package computerport

// control.go is the first-party persona_native control seam (PR1 of the unified Computer Use / Skydive base).
// The actual AX semantic tree, HID execution and single-writer arbiter live in the optional computer-use module
// (internal/modules/computer-use/nodecua) and the Persona Input helper; this package only declares the narrow
// interfaces the node composition root and the always-on host wiring share. It deliberately adds no file to the
// internal/node root package, whose size is ratcheted.
//
// The wire contract is additive: the node announces nodeproto.PersonaControlV1 and friends, and a hub that does not
// see them keeps the cua/lcu path. Nothing here changes the legacy scroll/Phone Screen socket protocol.

import (
	"context"
	"net"

	"github.com/nwverse/persona/server/internal/proto"
)

// ErrControlUnavailable is returned when no node-core control host is wired (trimmed builds, tests, or a helper that
// does not speak control_protocol_version 1). The module maps it to a typed computer.call refusal, never a panic.
var ErrControlUnavailable = controlUnavailableError{}

type controlUnavailableError struct{}

func (controlUnavailableError) Error() string {
	return "persona native control is unavailable on this node"
}

// ControlBridge is the typed surface of the persona_native control backend. The computer-use module implements it;
// the composition adapter (internal/modules/all/node) is the only place that touches both sides. Methods use the
// strong proto types rather than map[string]any, matching CuaBridge.
type ControlBridge interface {
	// ControlStatus reports the kernel's current capability and arbiter state without acting.
	ControlStatus(ctx context.Context) proto.PersonaControlStatus
	// Control runs one validated control request (lease/tree/batch/preempt/release/close).
	Control(ctx context.Context, req proto.PersonaControlRequest) (*proto.PersonaControlResult, error)
}

// ControlHostBridge is the node-core side the control module needs but does not own: an authenticated connection to
// the Persona Input helper's versioned control socket. The composition root provides it through screenport's shared
// helper dial mechanics; a build without the helper leaves it unwired and the module answers unavailable.
type ControlHostBridge interface {
	// DialControl opens one control-protocol connection after the same private 0600 socket and one-time token
	// handshake used by Persona Screen and Persona Input scroll sessions.
	DialControl(ctx context.Context) (net.Conn, error)
}

var controlHost ControlHostBridge

// ProvideControlHost registers the node core's control dialer. Called once by the node composition root; nil is
// ignored so a wiring-order gap never replaces a working host with nothing.
func ProvideControlHost(h ControlHostBridge) {
	if h != nil {
		controlHost = h
	}
}

// ControlHost returns the registered host, nil in a build or test that did not wire one.
func ControlHost() ControlHostBridge { return controlHost }
