// Wave 12-2 stale-turn transcript core: deciding whether the last message
// line in a transcript tail ends an assistant turn. The node root keeps the
// transcript path and its root roundLine type; this package reads the file
// itself with a minimal line shape.
package assistant

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
)

// TranscriptStaleTail is how much of a transcript's end is read for its last
// message line.
const TranscriptStaleTail = 1 << 20

// transcriptLine is the subset of the root roundLine shape the turn-over
// check reads.
type transcriptLine struct {
	Type      string `json:"type"`
	Sidechain bool   `json:"isSidechain"`
	Meta      bool   `json:"isMeta"`
	Summary   bool   `json:"isCompactSummary"`
	Message   *struct {
		StopReason string `json:"stop_reason"`
	} `json:"message"`
}

// TranscriptTurnOver says whether the last message line in the end of the
// transcript at path ends a turn: an assistant line that stopped for anything
// but a tool call. A user line (a prompt, a tool's result) or an assistant
// line still being written says the turn goes on. known is false when the end
// read holds no message line.
func TranscriptTurnOver(path string) (over, known bool) {
	f, err := os.Open(path)
	if err != nil {
		return false, false
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return false, false
	}
	return TranscriptTurnOverAt(f, st.Size())
}

// TranscriptTurnOverAt is the ReaderAt variant used when a caller already has
// the open transcript.
func TranscriptTurnOverAt(r io.ReaderAt, size int64) (over, known bool) {
	if size <= 0 {
		return false, false
	}
	from := max(size-TranscriptStaleTail, 0)
	buf := make([]byte, size-from)
	n, err := r.ReadAt(buf, from)
	if err != nil && err != io.EOF {
		return false, false
	}
	lines := bytes.Split(buf[:n], []byte{'\n'})
	if from > 0 && len(lines) > 0 {
		lines = lines[1:] // cut in the middle
	}
	for i := len(lines) - 1; i >= 0; i-- {
		line := bytes.TrimSpace(lines[i])
		if len(line) == 0 {
			continue
		}
		var l transcriptLine
		if json.Unmarshal(line, &l) != nil || l.Sidechain || l.Meta || l.Summary || l.Message == nil {
			continue
		}
		switch l.Type {
		case "assistant":
			return l.Message.StopReason != "" && l.Message.StopReason != "tool_use", true
		case "user":
			return false, true
		}
	}
	return false, false
}
