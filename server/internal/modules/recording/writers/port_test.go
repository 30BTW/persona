package writers

import (
	"errors"
	"testing"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

type providerCore struct {
	recordingwire.Core
	previous recordingwire.Provider
}

func (c providerCore) Provider() recordingwire.Provider { return c.previous }

func TestProviderReusesStateOnlyForTheSameStore(t *testing.T) {
	first := New(providerCore{}, nil)
	second := New(providerCore{previous: first}, nil)
	if second == first || second.state != first.state {
		t.Fatal("replacing the provider lost its store state")
	}
	if fresh := New(providerCore{}, nil); fresh.state == nil || fresh.state == first.state {
		t.Fatal("writers of another store share the audio state")
	}
}

type snapshotCore struct{ recordingwire.Core }

func (snapshotCore) RecordingSnapshot(id recordingwire.ID) (recordingwire.Files, error) {
	if id != recID {
		return nil, ErrNotFound
	}
	return recordingwire.Files{recordingwire.FileMeta: []byte("metadata"), recordingwire.FileMinutes: []byte("minutes")}, nil
}

// The writer sees the file names used in the undo journal, including on a failed lookup.
func TestRecordingSnapshotNames(t *testing.T) {
	st := store{core: snapshotCore{}}
	files, err := st.recordingSnapshot(recID)
	if err != nil || len(files) != 2 || string(files["meta.json"]) != "metadata" || string(files["minutes.json"]) != "minutes" {
		t.Fatalf("snapshot %q: %v", files, err)
	}
	if files, err := st.recordingSnapshot(recID2); files != nil || !errors.Is(err, ErrNotFound) {
		t.Fatalf("absent recording: %q %v", files, err)
	}
}
