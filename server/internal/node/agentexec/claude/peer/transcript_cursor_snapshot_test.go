package peer

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestTranscriptCursorReadSnapshotLimit(t *testing.T) {
	first := `{"type":"queue-operation","operation":"enqueue","content":"OLDER"}` + "\n"
	second := `{"type":"queue-operation","operation":"enqueue","content":"needle now"}` + "\n"
	cursor := NewPluginTranscriptCursor("needle now")
	cursor.core.out.Consistent = true
	if err := cursor.core.readSnapshot(context.Background(), bytes.NewReader([]byte(first+second)), int64(len(first))); err != nil {
		t.Fatal(err)
	}
	if cursor.core.offset != int64(len(first)) || cursor.core.out.Candidate {
		t.Fatalf("read beyond the stat snapshot: offset=%d observation=%+v", cursor.core.offset, cursor.core.out)
	}
	if err := cursor.core.readSnapshot(context.Background(), bytes.NewReader([]byte(second)), int64(len(second))); err != nil {
		t.Fatal(err)
	}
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

func TestTranscriptCursorBoundedBytesReadOnLargeHistory(t *testing.T) {
	path := filepath.Join(t.TempDir(), "large-append.jsonl")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	big := `{"type":"user","message":{"role":"user","content":[{"type":"tool_result","tool_use_id":"tool-1","content":"` + string(bytes.Repeat([]byte("X"), 512<<10)) + `"}]}}` + "\n"
	for range 4 {
		if _, err := f.WriteString(big); err != nil {
			f.Close()
			t.Fatal(err)
		}
	}
	// Place an older enqueue inside the bounded cold window before anchor.Offset.
	older := `{"type":"queue-operation","operation":"enqueue","content":"OLDER"}` + "\n"
	if _, err := f.WriteString(older); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	anchor := NewTranscriptAnchor(path)
	cand := `{"type":"queue-operation","operation":"enqueue","content":"needle now"}` + "\n"
	f, err = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(cand); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	cursor := NewPluginTranscriptCursor("needle now")
	obs := cursor.Observe(anchor)
	if !obs.Candidate || !obs.Seen || !obs.Alive || obs.Started || !obs.Consistent || !obs.SameFile {
		t.Fatalf("cold large history obs = %+v", obs)
	}
	maxExpected := coldObserveWindow + int64(len(cand)) + 1
	if cursor.core.bytesRead > maxExpected {
		t.Fatalf("cold scan read %d bytes, want <= %d (file size %d)", cursor.core.bytesRead, maxExpected, anchor.Offset+int64(len(cand)))
	}
	if len(cursor.core.tracker.slots) != 2 {
		t.Fatalf("expected OLDER and candidate in bounded window tracker, got %d slots", len(cursor.core.tracker.slots))
	}

	// Next send reusing the checkpoint reads strictly O(delta) bytes.
	anchor2 := NewTranscriptAnchor(path)
	anchor2.Checkpoint = obs.Checkpoint()
	if anchor2.Checkpoint == nil || anchor2.Checkpoint.Offset() != anchor2.Offset {
		t.Fatalf("checkpoint = %+v, want offset %d", anchor2.Checkpoint, anchor2.Offset)
	}
	nextLine := `{"type":"queue-operation","operation":"enqueue","content":"second needle"}` + "\n"
	f, err = os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(nextLine); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	cursor2 := NewPluginTranscriptCursor("second needle")
	obs2 := cursor2.Observe(anchor2)
	if !obs2.Candidate || !obs2.Seen || !obs2.Alive || obs2.Started || !obs2.Consistent || !obs2.SameFile {
		t.Fatalf("checkpointed obs2 = %+v", obs2)
	}
	if cursor2.core.bytesRead != int64(len(nextLine)) {
		t.Fatalf("checkpointed scan read %d bytes, want exact delta %d", cursor2.core.bytesRead, len(nextLine))
	}
}

func TestTranscriptCursorExactWindowBoundaryPreservesLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "boundary.jsonl")
	// Build a prefix whose length ends on a newline at anchor.Offset - coldObserveWindow,
	// immediately followed by an older enqueue right at the window start boundary.
	older := `{"type":"queue-operation","operation":"enqueue","content":"BOUNDARY"}` + "\n"
	padLen := int(coldObserveWindow) - len(older)
	prefixLine := `{"type":"progress","pad":"` + string(bytes.Repeat([]byte("P"), 1024)) + `"}` + "\n"
	// Make exact bytes after prefixLine equal coldObserveWindow: older + filler == coldObserveWindow.
	fillerPrefix := `{"type":"progress","pad":"`
	fillerSuffix := `"}` + "\n"
	fillerPad := padLen - len(fillerPrefix) - len(fillerSuffix)
	fillerLine := fillerPrefix + string(bytes.Repeat([]byte("F"), fillerPad)) + fillerSuffix
	if int64(len(older)+len(fillerLine)) != coldObserveWindow {
		t.Fatalf("boundary math error: %d != %d", len(older)+len(fillerLine), coldObserveWindow)
	}
	if err := os.WriteFile(path, []byte(prefixLine+older+fillerLine), 0o600); err != nil {
		t.Fatal(err)
	}
	anchor := NewTranscriptAnchor(path)
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString(`{"type":"queue-operation","operation":"enqueue","content":"needle now"}` + "\n" + `{"type":"queue-operation","operation":"dequeue"}` + "\n"); err != nil {
		f.Close()
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	obs := ObservePluginTranscriptFile(anchor, "needle now")
	if !obs.Candidate || !obs.Alive || !obs.Consistent || !obs.SameFile {
		t.Fatalf("exact window boundary dropped leading line: %+v", obs)
	}
}
