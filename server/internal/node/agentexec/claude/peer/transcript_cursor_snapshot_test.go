package peer

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestTranscriptCursorReadSnapshotLimit(t *testing.T) {
	first := `{"type":"queue-operation","operation":"enqueue","content":"OLDER"}` + "\n"
	second := `{"type":"queue-operation","operation":"enqueue","content":"needle now"}` + "\n"
	cursor := NewPluginTranscriptCursor("needle now")
	cursor.core.out.Consistent = true
	cursor.core.readSnapshot(bytes.NewReader([]byte(first+second)), int64(len(first)))
	if cursor.core.offset != int64(len(first)) || cursor.core.out.Candidate {
		t.Fatalf("read beyond the stat snapshot: offset=%d observation=%+v", cursor.core.offset, cursor.core.out)
	}
	cursor.core.readSnapshot(bytes.NewReader([]byte(second)), int64(len(second)))
	if !cursor.core.out.Candidate || cursor.core.out.EnqueueOffset != int64(len(first)) {
		t.Fatalf("next snapshot did not resume at the complete line: %+v", cursor.core.out)
	}
}

func TestTranscriptCursorResetsWhenOffsetPassesSnapshot(t *testing.T) {
	line := `{"type":"queue-operation","operation":"enqueue","content":"needle now"}` + "\n"
	path := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(path, []byte(line), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	anchor := TranscriptAnchor{Path: path, Identity: st}
	cursor := NewPluginTranscriptCursor("needle now")
	cursor.core.anchor, cursor.core.path = anchor, path
	cursor.core.identity, cursor.core.initialized = st, true
	cursor.core.size, cursor.core.offset = st.Size(), st.Size()+1
	got := cursor.Observe(anchor)
	if !got.Candidate || !got.Seen || !got.Alive || !got.Consistent || got.SameFile {
		t.Fatalf("offset-ahead rebuild = %+v", got)
	}
	if cursor.core.offset != st.Size() {
		t.Fatalf("rebuilt offset = %d, file size = %d", cursor.core.offset, st.Size())
	}
}
