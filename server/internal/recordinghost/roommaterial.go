package recordinghost

import (
	"github.com/nwverse/persona/server/internal/moduleswitch"
	"github.com/nwverse/persona/server/internal/recordingwire"
)

// RoomMaterialReader is the narrow read-only recording data the candidate room tools need while the legacy Layer is
// not the writer. Implementations must not create, update or delete recording state. *writers.Writers satisfies it;
// the composition root supplies a factory without letting the Assistant core import the recording module.
type RoomMaterialReader interface {
	EarlierMaterial(rawID, query string) ([]recordingwire.EarlierMeeting, error)
	Artifacts(rawID string) ([]recordingwire.Artifact, int64, error)
	MeetingRead(rawID string) (recordingwire.Meeting, recordingwire.Recording, error)
}

// RoomMaterialFactory makes the reader for one knowledge base's recordings.
type RoomMaterialFactory = func(recordingwire.Core) RoomMaterialReader

// RoomMaterial is the module's reader factory; nil when the module is not in this build or s switched it off.
func RoomMaterial(s moduleswitch.Set) RoomMaterialFactory {
	p, _ := port.Get(s)
	return p.material
}
