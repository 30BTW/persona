package fleetinventory

import (
	"testing"

	"github.com/nwverse/persona/server/internal/devices"
)

func TestDirtyBookConsumeDeltaUntilBindsCursorToSnapshot(t *testing.T) {
	var book DirtyBook
	var gotSince, gotUntil []uint64

	first := book.ConsumeDeltaUntil("mac", 2, func(since, until uint64) (devices.SessionDelta, bool) {
		gotSince = append(gotSince, since)
		gotUntil = append(gotUntil, until)
		return devices.NewPatchSessionDelta(2, map[string]struct{}{"a": {}}, nil, false), true
	})
	if first.Revision() != 2 {
		t.Fatalf("first revision=%d, want 2", first.Revision())
	}

	// The second event's snapshot revision is 5, but the cursor still points at 2 until the first event is processed.
	second := book.ConsumeDeltaUntil("mac", 5, func(since, until uint64) (devices.SessionDelta, bool) {
		gotSince = append(gotSince, since)
		gotUntil = append(gotUntil, until)
		if since != 2 {
			t.Fatalf("second fetch since=%d, want cursor 2", since)
		}
		return devices.NewPatchSessionDelta(5, map[string]struct{}{"b": {}}, nil, false), true
	})
	if second.Revision() != 5 {
		t.Fatalf("second revision=%d, want 5", second.Revision())
	}
	if len(gotSince) != 2 || gotSince[0] != 0 || gotSince[1] != 2 {
		t.Fatalf("since inputs=%v, want [0 2]", gotSince)
	}
	if len(gotUntil) != 2 || gotUntil[0] != 2 || gotUntil[1] != 5 {
		t.Fatalf("until inputs=%v, want [2 5]", gotUntil)
	}
}
