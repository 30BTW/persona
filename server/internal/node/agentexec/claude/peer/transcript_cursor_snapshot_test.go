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
	if !obs.Candidate || !obs.Seen || !obs.Alive || obs.Started || obs.Consistent || !obs.SameFile || obs.Checkpoint() != nil {
		t.Fatalf("cold large history obs = %+v", obs)
	}
	maxExpected := coldObserveWindow + int64(len(cand)) + 1
	if cursor.core.bytesRead > maxExpected {
		t.Fatalf("cold scan read %d bytes, want <= %d (file size %d)", cursor.core.bytesRead, maxExpected, anchor.Offset+int64(len(cand)))
	}
	if len(cursor.core.tracker.slots) != 2 {
		t.Fatalf("expected OLDER and candidate in bounded window tracker, got %d slots", len(cursor.core.tracker.slots))
	}

	// Build a verified checkpoint from byte 0 across >coldObserveWindow in bounded steps,
	// then verify reusing the checkpoint reads strictly O(delta) bytes with Consistent=true.
	stepPath := filepath.Join(t.TempDir(), "stepped-large.jsonl")
	if err := os.WriteFile(stepPath, []byte(older), 0o600); err != nil {
		t.Fatal(err)
	}
	stepAnchor := NewTranscriptAnchor(stepPath)
	stepChunk := `{"type":"progress","pad":"` + string(bytes.Repeat([]byte("S"), 192<<10)) + `"}` + "\n"
	appendLine := func(p, line string) {
		t.Helper()
		f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.WriteString(line); err != nil {
			f.Close()
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}
	appendLine(stepPath, stepChunk)
	seedObs := ObservePluginTranscriptFile(stepAnchor, "seed-noop")
	cp := seedObs.Checkpoint()
	if cp == nil || !seedObs.Consistent {
		t.Fatalf("seed checkpoint = %+v", seedObs)
	}
	for range 3 { // total file size > 768 KiB > coldObserveWindow
		nextStep := NewTranscriptAnchor(stepPath)
		nextStep.Checkpoint = cp
		appendLine(stepPath, stepChunk)
		stepObs := ObservePluginTranscriptFile(nextStep, "step-noop")
		if !stepObs.Consistent || stepObs.Checkpoint() == nil {
			t.Fatalf("stepped checkpoint = %+v", stepObs)
		}
		cp = stepObs.Checkpoint()
	}

	anchor2 := NewTranscriptAnchor(stepPath)
	anchor2.Checkpoint = cp
	if anchor2.Checkpoint.Offset() != anchor2.Offset {
		t.Fatalf("checkpoint = %+v, want offset %d", anchor2.Checkpoint, anchor2.Offset)
	}
	nextLine := `{"type":"queue-operation","operation":"enqueue","content":"second needle"}` + "\n"
	appendLine(stepPath, nextLine)
	cursor2 := NewPluginTranscriptCursor("second needle")
	obs2 := cursor2.Observe(anchor2)
	if !obs2.Candidate || !obs2.Seen || !obs2.Alive || obs2.Started || !obs2.Consistent || !obs2.SameFile || obs2.Checkpoint() == nil {
		t.Fatalf("checkpointed obs2 = %+v", obs2)
	}
	if cursor2.core.bytesRead != int64(len(nextLine)) {
		t.Fatalf("checkpointed scan read %d bytes, want exact delta %d", cursor2.core.bytesRead, len(nextLine))
	}
	if len(cursor2.core.tracker.slots) != 2 {
		t.Fatalf("expected pre-window OLDER plus second needle via checkpoint, got %d slots", len(cursor2.core.tracker.slots))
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
	if !obs.Candidate || !obs.Alive || obs.Consistent || !obs.SameFile || obs.Checkpoint() != nil {
		t.Fatalf("exact window boundary should preserve leading line while failing closed on omitted prefix: %+v", obs)
	}
}

func TestTranscriptCursorExactColdWindowUnclippedBoundary(t *testing.T) {
	older := `{"type":"queue-operation","operation":"enqueue","content":"BOUNDARY"}` + "\n"
	fillerPrefix := `{"type":"progress","pad":"`
	fillerSuffix := `"}` + "\n"

	buildAtSize := func(t *testing.T, target int64) string {
		t.Helper()
		padLen := int(target) - len(older) - len(fillerPrefix) - len(fillerSuffix)
		if padLen < 0 {
			t.Fatalf("invalid target size %d", target)
		}
		filler := fillerPrefix + string(bytes.Repeat([]byte("F"), padLen)) + fillerSuffix
		path := filepath.Join(t.TempDir(), "exact-window.jsonl")
		if err := os.WriteFile(path, []byte(older+filler), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	// Exactly coldObserveWindow bytes before anchor: start == 0, complete baseline stays Consistent.
	unclipped := buildAtSize(t, coldObserveWindow)
	anchorExact := NewTranscriptAnchor(unclipped)
	if anchorExact.Offset != coldObserveWindow {
		t.Fatalf("offset = %d, want %d", anchorExact.Offset, coldObserveWindow)
	}
	f, err := os.OpenFile(unclipped, os.O_APPEND|os.O_WRONLY, 0o600)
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
	obsExact := ObservePluginTranscriptFile(anchorExact, "needle now")
	if !obsExact.Candidate || !obsExact.Seen || !obsExact.Alive || obsExact.Duplicate || !obsExact.Consistent || !obsExact.SameFile || obsExact.Checkpoint() == nil {
		t.Fatalf("exact unclipped cold window must stay consistent: %+v", obsExact)
	}

	// One byte past coldObserveWindow before anchor: start == 1 > 0, omits byte 0 so fails closed.
	clipped := buildAtSize(t, coldObserveWindow+1)
	anchorOver := NewTranscriptAnchor(clipped)
	if anchorOver.Offset != coldObserveWindow+1 {
		t.Fatalf("offset = %d, want %d", anchorOver.Offset, coldObserveWindow+1)
	}
	f, err = os.OpenFile(clipped, os.O_APPEND|os.O_WRONLY, 0o600)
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
	obsOver := ObservePluginTranscriptFile(anchorOver, "needle now")
	if !obsOver.Candidate || !obsOver.Seen || obsOver.Consistent || !obsOver.SameFile || obsOver.Checkpoint() != nil {
		t.Fatalf("cold window clipped by 1 byte must fail closed: %+v", obsOver)
	}
}
