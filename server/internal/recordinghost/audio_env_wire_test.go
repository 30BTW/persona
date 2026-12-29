// Test-only wire-format client for the host audio bridge. It sends the bridge's
// HTTP/JSON protocol directly over the granted Unix socket; it is a test helper
// in this package, not a relocated client package, and production code never
// imports it.
package recordinghost

import "os"

// Environment variables the host injects into one authorized recording run.
// They are the only way the extension learns where the seam is; the token is
// per run instance and is revoked when the run exits, is replaced or disabled.
const (
	wireAudioEnvSocket = "PERSONA_AUDIO_BRIDGE_SOCKET"
	wireAudioEnvToken  = "PERSONA_AUDIO_BRIDGE_TOKEN"
)

// Paths on the host seam. They mirror extmgr/audio_bridge.go's mux patterns.
const (
	wireAudioPathAppend   = "/audio/append"
	wireAudioPathSync     = "/audio/sync"
	wireAudioPathPutRange = "/audio/put-range"
	wireAudioPathRead     = "/audio/read"
	wireAudioPathState    = "/audio/state"
	wireAudioPathFinal    = "/audio/final"
	wireAudioPathDelete   = "/audio/delete"
)

// DefaultReadMost is the largest bounded read the client requests unless a
// caller passes a smaller limit; the host clamps to the same 1 MiB ceiling.
const wireAudioDefaultReadMost = int64(1 << 20)

// Env reads one host-injected variable, treating an empty value as unset.
func wireAudioEnv(key string) string { return os.Getenv(key) }

// FromEnv builds a Client from the host-injected environment. It returns
// ErrConfigMissing when the host did not grant the seam.
func wireAudioFromEnv() (*wireAudioClient, error) {
	return wireAudioNew(wireAudioEnv(wireAudioEnvSocket), wireAudioEnv(wireAudioEnvToken))
}
