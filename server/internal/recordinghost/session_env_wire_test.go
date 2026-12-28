// Test-only wire-format client for the host session bridge. It sends the
// bridge's HTTP/JSON protocol directly over the granted Unix socket; it is a
// test helper in this package, not a relocated client package, and production
// code never imports it.
package recordinghost

import (
	"errors"
	"fmt"
	"os"
)

// Environment variables the host injects into one authorized recording run.
// The token is per run instance and is revoked when that run exits, is replaced
// or is disabled.
const (
	wireSessionEnvSocket = "PERSONA_SESSION_BRIDGE_SOCKET"
	wireSessionEnvToken  = "PERSONA_SESSION_BRIDGE_TOKEN"
)

// ErrConfigMissing says the host did not grant both the socket and token.
var wireSessionErrConfigMissing = errors.New("session bridge: host did not grant a session bridge socket and token")

// FromEnv builds a client from the host-injected environment. It fails closed
// when either value is absent or empty.
func wireSessionFromEnv() (*wireSessionClient, error) {
	socket, token := os.Getenv(wireSessionEnvSocket), os.Getenv(wireSessionEnvToken)
	switch {
	case socket == "" && token == "":
		return nil, wireSessionErrConfigMissing
	case socket == "":
		return nil, fmt.Errorf("%w: %s is missing", wireSessionErrConfigMissing, wireSessionEnvSocket)
	case token == "":
		return nil, fmt.Errorf("%w: %s is missing", wireSessionErrConfigMissing, wireSessionEnvToken)
	}
	return wireSessionNewClient(socket, token)
}
