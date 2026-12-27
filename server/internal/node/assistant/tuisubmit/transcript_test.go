package tuisubmit

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func writeTranscript(t *testing.T, lines ...string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "s.jsonl")
	var b []byte
	for _, l := range lines {
		b = append(b, l...)
		b = append(b, '\n')
	}
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTranscriptSeesPlainUserPrompt(t *testing.T) {
	p := writeTranscript(t, `{"type":"user","message":{"role":"user","content":"please fix the login flow now"}}`)
	tr := newTranscript(p, 0, "please fix the login flow now")
	if !tr.seen() {
		t.Fatal("plain user prompt not seen")
	}
}

func TestTranscriptSeesLongPasteWrapped(t *testing.T) {
	body := "line one of the incident report\nline two with enough words to identify it uniquely"
	content, _ := json.Marshal("<pasted_content id=\"123\">\n" + body + "\n</pasted_content id=\"123\">")
	line, _ := json.Marshal(map[string]any{"type": "user", "message": map[string]any{"content": json.RawMessage(content)}})
	p := writeTranscript(t, string(line))
	tr := newTranscript(p, 0, body)
	if !tr.seen() {
		t.Fatal("wrapped long paste not seen")
	}
}

func TestTranscriptIgnoresOldBytesBeforeOffset(t *testing.T) {
	old := `{"type":"user","message":{"content":"an older unrelated message that was already there"}}`
	p := writeTranscript(t, old)
	st, _ := os.Stat(p)
	tr := newTranscript(p, st.Size(), "new prompt after restart")
	if tr.seen() {
		t.Fatal("old transcript bytes counted as the new prompt")
	}
	f, _ := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0o600)
	_, _ = f.WriteString(`{"type":"user","message":{"content":"new prompt after restart"}}` + "\n")
	_ = f.Close()
	if !tr.seen() {
		t.Fatal("new prompt after offset not seen")
	}
}

func TestTranscriptQueueEnqueueCounts(t *testing.T) {
	line := `{"type":"queue-operation","operation":"enqueue","content":"queued words that identify this prompt"}`
	p := writeTranscript(t, line)
	tr := newTranscript(p, 0, "queued words that identify this prompt")
	if !tr.seen() {
		t.Fatal("queued enqueue prompt not seen")
	}
}

func TestNormalizedPrefixStable(t *testing.T) {
	a := normalizedPrefix("hello   world\nagain")
	b := normalizedPrefix("hello world again")
	if string(a) != string(b) {
		t.Fatalf("normalization differs: %q vs %q", a, b)
	}
}

// TestTranscriptMatchesAttributedSourceAfterTagNormalization reproduces the
// #33116 rework false negatives (scheduled/direction sessions 612ed26e etc.):
// the pasted source starts with an ATTRIBUTED <persona-context kind=… title=…>
// block, but Claude Code persists that leading tag as a BARE <persona-context>.
// Whitespace-only prefix comparison could never match the two, so a message
// that had already landed in the transcript and completed its turn was reported
// as "did not confirm the message in the transcript" after one Enter.
func TestTranscriptMatchesAttributedSourceAfterTagNormalization(t *testing.T) {
	// The context block body is preserved verbatim by Claude Code; only the
	// opening tag's attributes are dropped on persist (real 612ed26e row).
	inner := "\n实时快照（这条消息发出时的；之后的变化用工具查）：\n- 现在：2026-12-16 周三 06:11（Asia/Shanghai）\n- 模型档位：经济 (economy)\n"
	// What the bridge pasted (the manager-produced prompt with attributes).
	source := `<persona-context kind="context" title="项目 · Persona 上游贡献 · 方向记忆" url="">` + inner + `</persona-context>

定时巡检任务：现在 2026-12-16 周三 06:11，请检查币安盯盘与软止盈状态并只读复核。
`
	// What Claude Code actually wrote to the jsonl: bare opening tag, same body.
	stored := "\n\n<pasted_content id=\"f967\">\n<persona-context>" + inner + `</persona-context>

定时巡检任务：现在 2026-12-16 周三 06:11，请检查币安盯盘与软止盈状态并只读复核。
</pasted_content id="f967">` // real rows carry the id on the closing tag too
	line, err := json.Marshal(map[string]any{
		"type":    "user",
		"message": map[string]any{"role": "user", "content": stored},
	})
	if err != nil {
		t.Fatal(err)
	}
	p := writeTranscript(t, string(line))
	tr := newTranscript(p, 0, source)
	if !tr.seen() {
		t.Fatal("attributed source must match the attribute-stripped transcript row (false negative)")
	}
}

// A bare-tagged source must still match a bare stored tag.
func TestNormalizedPrefixStripsTags(t *testing.T) {
	a := string(normalizedPrefix(`<persona-context kind="x" title="t" url="">abc</persona-context> 定时消息`))
	b := string(normalizedPrefix(`<persona-context>abc</persona-context>定时消息`))
	if a != b {
		t.Fatalf("tag normalization mismatch:\nwant %q\ngot  %q", b, a)
	}
}

func TestTranscriptNullTimestampWithinSince(t *testing.T) {
	p := writeTranscript(t, `{"type":"user","timestamp":null,"message":{"role":"user","content":"please check the null timestamp row"}}`)
	tr := newTranscript(p, 0, "please check the null timestamp row")
	tr.markPasted(time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC))
	if !tr.seen() {
		t.Fatal("user prompt with JSON null timestamp must be accepted by withinSince")
	}
}

func TestTranscriptReadErrorDoesNotAdvanceOffset(t *testing.T) {
	dir := t.TempDir()
	// Ensure directory size is non-zero across filesystems so Stat().Size() > 0 while ReadAt fails with EISDIR.
	if err := os.WriteFile(filepath.Join(dir, "dummy"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if st.Size() <= 0 {
		t.Skipf("directory stat size is %d on this filesystem", st.Size())
	}
	tr := newTranscript(dir, 0, "any prompt")
	if tr.seen() {
		t.Fatal("expected seen() to return false on ReadAt error")
	}
	if tr.off != 0 {
		t.Fatalf("tr.off advanced to %d after ReadAt error, want 0", tr.off)
	}
	if len(tr.rest) != 0 {
		t.Fatalf("tr.rest polluted with %d bytes after ReadAt error, want 0", len(tr.rest))
	}
}

type shortReaderAt struct {
	data     []byte
	maxChunk int
}

func (s *shortReaderAt) ReadAt(p []byte, off int64) (int, error) {
	if off >= int64(len(s.data)) {
		return 0, io.EOF
	}
	avail := s.data[off:]
	limit := len(p)
	if s.maxChunk > 0 && limit > s.maxChunk {
		limit = s.maxChunk
	}
	if len(avail) <= limit {
		n := copy(p, avail)
		if n < len(p) {
			return n, io.EOF
		}
		return n, nil
	}
	n := copy(p[:limit], avail[:limit])
	return n, io.EOF
}

func TestTranscriptShortReadAdvancesOnlyByBytesRead(t *testing.T) {
	line := []byte(`{"type":"user","message":{"role":"user","content":"verify short read does not inject zero bytes"}}` + "\n")
	reader := &shortReaderAt{data: line, maxChunk: 17}
	tr := newTranscript("virtual.jsonl", 0, "verify short read does not inject zero bytes")

	// First read returns only 17 bytes with io.EOF even though stat size is full len(line).
	if tr.readNew(reader, int64(len(line))) {
		t.Fatal("partial line should not match before newline arrives")
	}
	if tr.off != 17 {
		t.Fatalf("tr.off = %d after 17-byte short read, want 17", tr.off)
	}

	// Remaining reads complete the line cleanly without zero-byte corruption.
	reader.maxChunk = len(line)
	if !tr.readNew(reader, int64(len(line))) {
		t.Fatal("expected prompt to match once remaining bytes were read")
	}
	if tr.off != int64(len(line)) {
		t.Fatalf("tr.off = %d, want %d", tr.off, len(line))
	}
}
