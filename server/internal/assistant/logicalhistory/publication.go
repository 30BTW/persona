package logicalhistory

import (
	"github.com/nwverse/persona/server/internal/assistant/fleetinventory"
	"github.com/nwverse/persona/server/internal/assistant/ports"
	"github.com/nwverse/persona/server/internal/devices"
	"github.com/nwverse/persona/server/internal/proto"
)

// SessionDeltaSince reads the machine's SessionDelta since sinceRev through logicalDevices when present,
// or directly from the physical device layer when unwrapped.
func SessionDeltaSince(devs ports.Devices, machine string, sinceRev uint64) (devices.SessionDelta, bool) {
	if devs == nil {
		return devices.NewFullSessionDelta(0), false
	}
	if d, ok := devs.(*LogicalDevices); ok {
		return d.SessionDeltaSince(machine, sinceRev)
	}
	if src, ok := devs.(sessionDeltaSource); ok {
		return src.SessionDeltaSince(machine, sinceRev)
	}
	return devices.NewFullSessionDelta(0), false
}

// SegmentGenerations records each contributing machine that supplied a
// complete list. Publication owns the map and retains it after a good send.
type SegmentGenerations map[string]*byte

// Current rejects a snapshot if a contributing connection changed while its
// rows were being projected or decorated.
func (segments SegmentGenerations) Current(devs ports.Devices) bool {
	for id, generation := range segments {
		if PublicationGeneration(devs, id) != generation {
			return false
		}
	}
	return true
}

// ReadSnapshot distinguishes a missing machine from a failed read. Only a
// publication needs to collect the active segment generations. The physical
// source and pruning gates stay independent of those generations.
func ReadSnapshot(devs ports.Devices, machine string, buf []proto.Session, useLastGood bool, segments SegmentGenerations) ([]proto.Session, bool, bool, bool) {
	list, known, complete, _, sourceComplete := ReadSnapshotState(devs, machine, buf, useLastGood, segments)
	return list, known, complete, sourceComplete
}

// ReadSnapshotState extends ReadSnapshot with sourceListed, distinguishing a
// live connection that supplied a partial list from an offline or pre-list source.
func ReadSnapshotState(devs ports.Devices, machine string, buf []proto.Session, useLastGood bool, segments SegmentGenerations) ([]proto.Session, bool, bool, bool, bool) {
	if devs == nil {
		return buf[:0], true, true, true, true
	}
	if d, ok := devs.(*LogicalDevices); ok {
		list, found, complete, sourceListed, sourceComplete, err := d.ReadSessionsSnapshotState(buf[:0], machine, useLastGood, segments)
		if err != nil {
			return buf[:0], false, false, false, false
		}
		return list, found || !d.Devices.Has(machine), complete, sourceListed, sourceComplete
	}
	list, found, listed, complete := fleetinventory.SnapshotDeviceSessionsState(devs, buf[:0], machine)
	return list, found || !devs.Has(machine), complete, listed, complete
}

// Delta uses the logical wrapper so changed segment IDs still map to roots.
func (p Projection) Delta(book *fleetinventory.DirtyBook, devs ports.Devices, machine string) devices.SessionDelta {
	if p.full {
		return devices.NewFullSessionDelta(0)
	}
	return book.ConsumeDeltaUntil(machine, p.revision, func(since, until uint64) (devices.SessionDelta, bool) {
		if until == 0 {
			return SessionDeltaSince(devs, machine, since)
		}
		if source, ok := devs.(sessionDeltaUntilSource); ok {
			return source.SessionDeltaUntil(machine, since, until)
		}
		return devices.NewFullSessionDelta(until), true
	})
}
