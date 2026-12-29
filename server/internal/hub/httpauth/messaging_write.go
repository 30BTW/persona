package httpauth

import (
	"errors"
	"net/http"
	"path"
	"strings"

	"github.com/nwverse/persona/server/internal/hub/federation/voice"
)

// The outward write gate of the messaging routes: what goes out to other people through a messaging source (a message,
// a reply, an attachment, a reaction, a pin, a document comment, a message action) is the user's own hand. The apps
// send them with their own device credential, and an agent's write goes through its connector gate, which asks the
// user on the phone (connector.Confirm, node/larkgate.go) before it runs. Neither comes here with anything else, so a
// write under /api/v1/messaging/<source>/ or the old /api/v1/lark/ is refused to every credential that is not a
// signed-in device of the user's: the hub's own token (on loopback too: any process that read hub.json has it), an
// extension's token whatever its scopes, a pairing code not yet traded, and any other role. A spoken write is refused
// even from the user's own device: voice may not send as the owner.

// CodeMessagingWriteNeedsDevice is the 403 such a write gets.
const CodeMessagingWriteNeedsDevice = "messaging_write_needs_device"

// ErrMessagingWriteNeedsDevice is what the 403 says.
var ErrMessagingWriteNeedsDevice = errors.New("sending through a messaging source needs one of your own signed-in devices; agents send through their connector, which you confirm on the phone")

// messagingOutwardWrite says whether a request is a write under a messaging source or the old Lark API. Every method
// other than GET, HEAD and OPTIONS is one: the routes are the extension's, and a write it adds later is gated from the
// start instead of open until someone lists it.
func messagingOutwardWrite(method, p string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	// The path as the mux will route it: "//", "." and ".." do not take a write past the gate.
	if p = path.Clean("/" + p); p == "/api/v1/messaging" {
		return false // the list of sources; nothing to write there
	}
	return strings.HasPrefix(p, "/api/v1/messaging/") || p == "/api/v1/lark" || strings.HasPrefix(p, "/api/v1/lark/")
}

// RefuseMessagingWrite answers 403 when r is an outward messaging write its sender may not make, and says whether it
// did. ownDevice is whether the credential is one of the user's own signed-in devices, spoken whether voice made it.
func RefuseMessagingWrite(w http.ResponseWriter, r *http.Request, ownDevice, spoken bool) bool {
	switch {
	case !messagingOutwardWrite(r.Method, r.URL.Path):
		return false
	case spoken:
		writeErrCode(w, http.StatusForbidden, voice.CodeGestureRequired, voice.ErrGestureRequired)
	case !ownDevice:
		writeErrCode(w, http.StatusForbidden, CodeMessagingWriteNeedsDevice, ErrMessagingWriteNeedsDevice)
	default:
		return false
	}
	return true
}
