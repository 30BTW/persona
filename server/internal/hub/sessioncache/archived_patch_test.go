package sessioncache

import (
	"slices"
	"testing"

	"github.com/nwverse/persona/server/internal/assistantwire"
	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/wireids"
)

func intPtr(v int) *int { return &v }

func TestArchivedListApplyAndImmutability(t *testing.T) {
	var state ArchivedList
	epoch := new(byte)

	base := []proto.Session{
		{MachineID: "m1", SessionID: "s1", Title: "One", Archived: true},
		{MachineID: "m1", SessionID: "s2", Title: "Two", Archived: true},
	}
	baseCopy := slices.Clone(base)
	baseAt := ArchivedIndex(base)
	state.Take(epoch, "assistant", false)

	// Patch 0: update s1, remove s2, add s3.
	next, nextAt, ok := state.Apply(epoch, "assistant", base, baseAt, assistantwire.FleetArchivedPatch{
		MachineID: "m1",
		Base:      intPtr(0),
		Upsert: []proto.Session{
			{MachineID: "m1", SessionID: "s1", Title: "One-Updated", Archived: true},
			{MachineID: "m1", SessionID: "s3", Title: "Three", Archived: true},
		},
		Remove: []wireids.SessionID{"s2"},
	})
	if !ok {
		t.Fatal("expected patch 0 to apply")
	}
	// Prior slice must remain completely immutable.
	if base[0].Title != baseCopy[0].Title || base[1].SessionID != baseCopy[1].SessionID {
		t.Fatal("Apply mutated prior archived slice in place")
	}
	if len(next) != 2 || next[nextAt["s1"]].Title != "One-Updated" || next[nextAt["s3"]].Title != "Three" {
		t.Fatalf("unexpected patched rows: %+v %+v", next, nextAt)
	}
	if _, exists := nextAt["s2"]; exists {
		t.Fatal("removed session s2 still present in index")
	}

	// Patch 1: remove s1.
	next2, nextAt2, ok := state.Apply(epoch, "assistant", next, nextAt, assistantwire.FleetArchivedPatch{
		MachineID: "m1",
		Base:      intPtr(1),
		Remove:    []wireids.SessionID{"s1"},
	})
	if !ok || len(next2) != 1 || next2[nextAt2["s3"]].SessionID != "s3" {
		t.Fatalf("patch 1 unexpected: ok=%v rows=%+v", ok, next2)
	}
}

func TestArchivedListMismatchAndEpochResync(t *testing.T) {
	var state ArchivedList
	epoch1 := new(byte)
	epoch2 := new(byte)

	rows := []proto.Session{{MachineID: "m1", SessionID: "s1", Archived: true}}
	at := ArchivedIndex(rows)

	// Before any baseline, patch is rejected.
	if _, _, ok := state.Apply(epoch1, "assistant", rows, at, assistantwire.FleetArchivedPatch{
		MachineID: "m1", Base: intPtr(0),
	}); ok {
		t.Fatal("patch applied before baseline")
	}

	// Incomplete baseline never enables patches.
	state.Take(epoch1, "assistant", true)
	if _, _, ok := state.Apply(epoch1, "assistant", rows, at, assistantwire.FleetArchivedPatch{
		MachineID: "m1", Base: intPtr(0),
	}); ok {
		t.Fatal("patch applied on incomplete baseline")
	}

	// Complete baseline on epoch1.
	state.Take(epoch1, "assistant", false)

	cases := []struct {
		name    string
		epoch   *byte
		manager string
		patch   assistantwire.FleetArchivedPatch
	}{
		{"wrong epoch", epoch2, "assistant", assistantwire.FleetArchivedPatch{MachineID: "m1", Base: intPtr(0)}},
		{"wrong manager", epoch1, "other", assistantwire.FleetArchivedPatch{MachineID: "m1", Base: intPtr(0)}},
		{"nil base", epoch1, "assistant", assistantwire.FleetArchivedPatch{MachineID: "m1"}},
		{"stale base", epoch1, "assistant", assistantwire.FleetArchivedPatch{MachineID: "m1", Base: intPtr(1)}},
		{"remove unknown id", epoch1, "assistant", assistantwire.FleetArchivedPatch{MachineID: "m1", Base: intPtr(0), Remove: []wireids.SessionID{"missing"}}},
		{"duplicate remove", epoch1, "assistant", assistantwire.FleetArchivedPatch{MachineID: "m1", Base: intPtr(0), Remove: []wireids.SessionID{"s1", "s1"}}},
		{"empty upsert id", epoch1, "assistant", assistantwire.FleetArchivedPatch{MachineID: "m1", Base: intPtr(0), Upsert: []proto.Session{{MachineID: "m1"}}}},
		{"overlap remove and upsert", epoch1, "assistant", assistantwire.FleetArchivedPatch{
			MachineID: "m1", Base: intPtr(0),
			Remove: []wireids.SessionID{"s1"},
			Upsert: []proto.Session{{MachineID: "m1", SessionID: "s1", Archived: true}},
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, ok := state.Apply(tc.epoch, tc.manager, rows, at, tc.patch); ok {
				t.Fatalf("case %q unexpectedly succeeded", tc.name)
			}
		})
	}

	// Lost marks Asked on epoch1 and clears on fresh Take.
	state.Lost(epoch1, true)
	if !state.Asked(epoch1) || state.Asked(epoch2) {
		t.Fatal("Asked state wrong after Lost")
	}
	state.Take(epoch1, "assistant", false)
	if state.Asked(epoch1) {
		t.Fatal("Asked not cleared after full Take")
	}
}

func TestArchivedListOldManagerFullSyncCompatibility(t *testing.T) {
	var state ArchivedList
	epoch := new(byte)

	// Old Manager sends repeated full fleet.archived lists; Take resets patch counter cleanly each time.
	state.Take(epoch, "assistant", false)
	rows := []proto.Session{{MachineID: "m1", SessionID: "s1", Archived: true}}
	at := ArchivedIndex(rows)
	if _, _, ok := state.Apply(epoch, "assistant", rows, at, assistantwire.FleetArchivedPatch{
		MachineID: "m1", Base: intPtr(0), Upsert: []proto.Session{{MachineID: "m1", SessionID: "s2", Archived: true}},
	}); !ok {
		t.Fatal("patch 0 failed")
	}
	// Another full baseline resets base back to 0.
	state.Take(epoch, "assistant", false)
	if _, _, ok := state.Apply(epoch, "assistant", rows, at, assistantwire.FleetArchivedPatch{
		MachineID: "m1", Base: intPtr(1),
	}); ok {
		t.Fatal("base 1 applied after fresh full Take")
	}
	if _, _, ok := state.Apply(epoch, "assistant", rows, at, assistantwire.FleetArchivedPatch{
		MachineID: "m1", Base: intPtr(0),
	}); !ok {
		t.Fatal("base 0 did not apply after fresh full Take")
	}
}

func TestApplyArchivedPatchNormalizesLegacyMeetingOrigin(t *testing.T) {
	var state ArchivedList
	epoch := new(byte)
	rows := []proto.Session{{MachineID: "m1", SessionID: "s1", Archived: true}}
	at := ArchivedIndex(rows)
	state.Take(epoch, "assistant", false)

	applied, asked := ApplyArchivedPatch(&rows, &at, &state, epoch, "assistant", assistantwire.FleetArchivedPatch{
		MachineID: "m1",
		Base:      intPtr(0),
		Upsert: []proto.Session{{
			MachineID: "m1",
			SessionID: "s2",
			Archived:  true,
			Cwd:       "/state/guest-meeting/room-1",
		}},
	})
	if asked || !applied {
		t.Fatalf("patch not applied: applied=%v asked=%v", applied, asked)
	}
	idx, ok := at["s2"]
	if !ok {
		t.Fatalf("upserted session s2 missing from index: %+v", at)
	}
	got := rows[idx]
	if got.Origin != MeetingOrigin {
		t.Fatalf("legacy meeting cwd stored without origin: %+v", got)
	}
}
