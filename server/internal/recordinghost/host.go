// Package recordinghost owns the host-side seams of the recording module: the
// private Unix-socket bridges for audio ranges, meeting sessions and
// transcription, their per-run bearer grants, and the recording-specific route
// rules they serve. The extension manager only calls the small runtime lifecycle
// interface declared by the host; it never reads this package's state.
//
//persona:layer application
package recordinghost

import (
	"context"
	"time"

	"github.com/coder/websocket"

	"github.com/nwverse/persona/server/internal/db"
	"github.com/nwverse/persona/server/internal/extwire"
)

// Host is the generic extension-host capability this package needs. The extmgr
// manager implements it; the composition root supplies it lazily so the service
// can be constructed before the manager. Every method is a domain-neutral host
// fact (a data directory, logging, the running instance registry or the
// transcription provider seam); none is named after recording.
type Host interface {
	// DataDir is the manager's private state directory used for socket files.
	DataDir() string
	// Logf writes a host log line.
	Logf(format string, args ...any)
	// TranscriptionInstall returns the pinned installation identity of a ref.
	TranscriptionInstall(ref string) string
	// TranscriptionInfo reads a transcription contribution's metadata.
	TranscriptionInfo(ctx context.Context, ref string) (extwire.TranscriptionInfo, error)
	// TranscriptionDial opens one transcription job socket.
	TranscriptionDial(ctx context.Context, ref string) (conn *websocket.Conn, done func(), err error)
	// InstanceStorageKey is the installed extension's durable storage key.
	InstanceStorageKey(id string) string
	// InstanceScopeGranted reports whether the live install grants a hub scope.
	InstanceScopeGranted(id, scope string) bool
	// InstanceGeneration is the running process generation (0 when it is absent).
	InstanceGeneration(id string) uint64
}

// OwnerActions is the durable one-time owner-approval store (the *db.DB type
// satisfies it). It is passed as a narrow dependency; nil fails closed.
type OwnerActions interface {
	PutOwnerActionGrant(ctx context.Context, raw string, action db.RecordingOwnerAction) error
	ConsumeOwnerActionGrant(ctx context.Context, raw, recordingID, purpose, machineID, sessionID,
		extensionKey, generation string, now time.Time) (db.RecordingOwnerActionClaim, error)
}
