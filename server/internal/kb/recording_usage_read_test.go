package kb

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestHasRecordings(t *testing.T) {
	const id = "11111111-2222-4333-8444-555555555555"
	assert := func(t *testing.T, dir string, want bool) {
		t.Helper()
		if got, err := HasRecordings(dir); err != nil || got != want {
			t.Fatalf("HasRecordings = %v, %v, want %v", got, err, want)
		}
	}

	t.Run("no knowledge base", func(t *testing.T) {
		assert(t, "", false)
		dir := filepath.Join(t.TempDir(), "data")
		assert(t, dir, false)
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Fatalf("the check created the knowledge base: %v", err)
		}
	})

	t.Run("a stored recording, until it is deleted", func(t *testing.T) {
		e := testEngine(t, nil)
		assert(t, e.Store.Dir, false)
		start := time.Date(2026, 12, 1, 8, 0, 0, 0, time.UTC)
		if _, err := e.PutRecording(id, RecordingUpload{Revision: 1, StartedAt: start, Segments: []RecordingSegment{{End: 5, Text: "hello"}}}, start); err != nil {
			t.Fatal(err)
		}
		assert(t, e.Store.Dir, true)
		if _, err := e.DeleteRecording(id, start); err != nil {
			t.Fatal(err)
		}
		assert(t, e.Store.Dir, false) // the tombstones file is left
	})

	t.Run("other names are not recordings", func(t *testing.T) {
		dir := t.TempDir()
		for i := range 150 { // more than one page of names
			if err := os.MkdirAll(filepath.Join(dir, KindRecording, fmt.Sprintf(".tmp-%d", i)), 0o700); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.WriteFile(filepath.Join(dir, KindRecording, id), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		assert(t, dir, false)
		if err := os.Mkdir(filepath.Join(dir, KindRecording, "a"+id[1:]), 0o700); err != nil {
			t.Fatal(err)
		}
		assert(t, dir, true)
	})

	t.Run("an unreadable directory is an error", func(t *testing.T) {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, KindRecording), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if got, err := HasRecordings(dir); err == nil || got {
			t.Fatalf("HasRecordings on a file = %v, %v, want an error", got, err)
		}
	})
}
