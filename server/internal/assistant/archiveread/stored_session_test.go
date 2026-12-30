package archiveread

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
)

func TestColdArchiveSnapshotRoundTrip(t *testing.T) {
	s := Snapshot(proto.Session{MachineID: "machine", SessionID: "session", Title: "Release notes", LastText: "Ready", UpdatedAt: time.Now().UTC(), Agent: "example", Worktree: "checkout"})
	s.SetAliases([]string{"previous"})
	if reflect.TypeOf(storedSession{}).Size()*2 >= reflect.TypeOf(s).Size() {
		t.Fatal("archive representation no longer saves half a row")
	}
	for _, legacy := range []bool{false, true} {
		if legacy {
			s.Queued = []string{"legacy detail"}
		}
		kept := KeepSession(s)
		if (kept.extra != nil) != legacy || !reflect.DeepEqual(kept.Expand(), s) {
			t.Fatalf("snapshot lost fields, legacy %v", legacy)
		}
		raw, err := json.Marshal(kept)
		want, e := json.Marshal(s)
		if err != nil || e != nil || string(raw) != string(want) {
			t.Fatalf("wire mismatch %v %v", err, e)
		}
		var loaded storedSession
		if err := json.Unmarshal(raw, &loaded); err != nil {
			t.Fatal(err)
		}
		var original proto.Session
		if err := json.Unmarshal(raw, &original); err != nil || !reflect.DeepEqual(loaded.Expand(), original) {
			t.Fatalf("restored session differs, legacy %v", legacy)
		}
	}
}

func TestArchiveAlternatingMachinesAcrossHotBoundary(t *testing.T) {
	fleet := newFleetArchive(4, 800)
	records := fleet.generation()
	for range 2 {
		for _, keys := range fleet.tails {
			rows := AppendArchiveRows(nil, &records, records, keys, fleetRow)
			for i, key := range keys {
				if rows[i].Title != key || !rows[i].Archived {
					t.Fatalf("invalid archive row %d", i)
				}
			}
		}
		if got := cachedRowCount(&records); got != 2048 {
			t.Fatalf("hot row count %d", got)
		}
	}
}
