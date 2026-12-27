package kb

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/recordingwire"
)

// What an answer may draw on from other meetings: only a meeting its owner marked not private. One without the mark, as
// every meeting recorded before it, counts as private.
func TestEarlierMeetingsAreOnlyThoseMarkedNotPrivate(t *testing.T) {
	store, err := NewStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write := func(id, name string, value any) {
		t.Helper()
		path := filepath.Join(store.Dir, KindRecording, id, name)
		raw, err := json.Marshal(value)
		if err == nil {
			err = os.MkdirAll(filepath.Dir(path), 0o700)
		}
		if err == nil {
			err = os.WriteFile(path, raw, 0o600)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	const (
		asking   = "11111111-1111-4111-8111-111111111111"
		open     = "22222222-2222-4222-8222-222222222222"
		private  = "33333333-3333-4333-8333-333333333333"
		unmarked = "44444444-4444-4444-8444-444444444444"
	)
	start := time.Now().Add(-48 * time.Hour).UTC().Truncate(time.Second)
	for id, meeting := range map[string]string{asking: `{"private":false}`, open: `{"private":false}`, private: `{"private":true}`, unmarked: `{}`} {
		write(id, "meta.json", recordingwire.Recording{ID: recordingwire.ID(id), Kind: RecordingMeeting, Device: "phone", StartedAt: start,
			Complete: true, Updated: start, MinutesState: MinutesReady})
		write(id, "meeting.json", json.RawMessage(meeting))
		write(id, "minutes.json", recordingwire.Minutes{Version: 1, Title: "Export cap " + id[:1]})
	}
	e := &Engine{Store: store, EarlierMeetingsInAnswers: true}
	got, err := e.EarlierMaterial(asking, "the export cap")
	if err != nil || len(got) != 1 || got[0].ID != open {
		t.Fatalf("material %+v, %v, want only %s", got, err, open)
	}
	e.EarlierMeetingsInAnswers = false
	if got, err := e.EarlierMaterial(asking, "the export cap"); err != nil || len(got) != 0 {
		t.Errorf("turned off: %+v, %v", got, err)
	}
}
