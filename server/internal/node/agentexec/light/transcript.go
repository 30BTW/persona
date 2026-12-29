package light

// Read-only disk transcript reader for stopped omp sessions. omp is Oh My Pi and
// writes the same JSONL session entries as pi (integrations/pi/lib/map.js is the reference mapping): header lines
// {"type":"title"|"session",...} followed by one entry per line (type "message" with message.role/content blocks,
// "custom", "compaction", ...). The reader maps those entries to proto.Items with the line number as Seq (the same
// convention the pi runtime uses: item ids "<line>#<within-line index>"), preserves the persisted timestamps, and
// pages with the node's after_seq / more_after contract so the extension's forward paging reads the whole transcript
// instead of the old single stopped notice.

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/nwverse/persona/server/internal/proto"
	"github.com/nwverse/persona/server/internal/transcript/diskindex"
)

// transcriptMaxBytes bounds one session file read; larger transcripts are still listed but their items are not
// mapped here (the live omp extension/pi reader owns running sessions).
const transcriptMaxBytes = 64 << 20

// transcriptCacheEntry is a parsed file keyed by its mtime/size stamp.
type transcriptCacheEntry struct {
	info   os.FileInfo
	digest []byte
	items  []proto.Item
	lines  int
}

// TranscriptCache keeps parsed transcripts until the file changes; at most TranscriptCacheMax files.
type transcriptCache struct {
	mu     sync.Mutex
	ByPath map[string]transcriptCacheEntry
}

// transcriptCacheMax is the cache size cap.
const transcriptCacheMax = 32

// NewTranscriptCache returns an empty transcript cache.
func NewTranscriptCache() *TranscriptCache {
	return &TranscriptCache{ByPath: map[string]transcriptCacheEntry{}}
}

// Read returns the mapped items and the number of physical lines (the seq space's end).
func (c *TranscriptCache) Read(path string) ([]proto.Item, int, time.Time, error) {
	st, err := os.Stat(path)
	if err != nil {
		return nil, 0, time.Time{}, err
	}
	if !st.Mode().IsRegular() {
		return nil, 0, time.Time{}, fmt.Errorf("omp transcript %s is not a regular file", path)
	}
	if st.Size() > transcriptMaxBytes {
		return nil, 0, st.ModTime(), fmt.Errorf("omp transcript exceeds the supported read size")
	}
	c.mu.Lock()
	prev := c.ByPath[path]
	c.mu.Unlock()
	if prev.info == nil || !os.SameFile(prev.info, st) {
		prev = transcriptCacheEntry{}
	} else if prev.info.ModTime().Equal(st.ModTime()) && prev.info.Size() == st.Size() &&
		diskindex.FileChangeTime(prev.info).Equal(diskindex.FileChangeTime(st)) {
		return append([]proto.Item(nil), prev.items...), prev.lines, st.ModTime(), nil
	}
	next, err := parseTranscript(path, st, prev)
	if err != nil {
		return nil, next.lines, st.ModTime(), err
	}
	c.mu.Lock()
	c.ByPath[path] = next
	if len(c.ByPath) > transcriptCacheMax {
		for k := range c.ByPath {
			delete(c.ByPath, k)
			break
		}
	}
	c.mu.Unlock()
	return append([]proto.Item(nil), next.items...), next.lines, st.ModTime(), nil
}

// entry is the subset of a pi/omp session line the mapper reads.
type entry struct {
	ID        json.RawMessage `json:"id"`
	Type      string          `json:"type"`
	Timestamp json.RawMessage `json:"timestamp"`
	Display   *bool           `json:"display"`
	Content   json.RawMessage `json:"content"`
	Message   *message        `json:"message"`
}

// Message is the message object of a pi/omp session line.
type message struct {
	Role         string          `json:"role"`
	Content      json.RawMessage `json:"content"`
	ToolCallID   string          `json:"toolCallId"`
	IsError      bool            `json:"isError"`
	Command      string          `json:"command"`
	Output       string          `json:"output"`
	ExitCode     *int            `json:"exitCode"`
	Cancelled    bool            `json:"cancelled"`
	StopReason   string          `json:"stopReason"`
	ErrorMessage string          `json:"errorMessage"`
	Display      *bool           `json:"display"`
}

// Block is one content block of a pi/omp message.
type block struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	Redacted  bool            `json:"redacted"`
	MimeType  string          `json:"mimeType"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// parseTranscript maps a whole JSONL transcript file.
func parseTranscript(path string, st os.FileInfo, prev transcriptCacheEntry) (transcriptCacheEntry, error) {
	next := transcriptCacheEntry{info: st}
	f, err := os.Open(path)
	if err != nil {
		return next, err
	}
	defer f.Close()
	digest := sha256.New()
	samePrefix := false
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 8<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		next.lines++
		digest.Write(line)
		digest.Write([]byte{'\n'})
		if next.lines == prev.lines {
			samePrefix = bytes.Equal(prev.digest, digest.Sum(nil))
		}
		next.items = append(next.items, lineItems(line, next.lines, st.ModTime())...)
	}
	if err := sc.Err(); err != nil {
		return next, err
	}
	next.digest = digest.Sum(nil)
	generation := proto.InputGeneration(diskindex.InputGeneration(st, next.digest))
	for i := range next.items {
		it := &next.items[i]
		if it.Role != "user" || it.Kind != proto.KindText || it.InputGeneration != "" {
			continue
		}
		it.InputGeneration = generation
		if samePrefix && next.lines > prev.lines && i < len(prev.items) {
			it.InputGeneration = prev.items[i].InputGeneration
		}
	}
	return next, nil
}

// lineItems maps one JSONL line to zero or more Persona items, mirroring pi's entryItems. k is the within-line
// item index used in the positional item id.
func lineItems(line []byte, seq int, fallbackTS time.Time) []proto.Item {
	var e entry
	if json.Unmarshal(line, &e) != nil {
		return nil // a cut or corrupt line: what parses is used, as the disk scan does
	}
	ts := timestamp(e.Timestamp, fallbackTS)
	var out []proto.Item
	add := func(it proto.Item) {
		it.ID = fmt.Sprintf("%d#%d", seq, len(out))
		it.Seq = seq
		if it.TS.IsZero() {
			it.TS = ts
		}
		out = append(out, it)
	}
	notice := func(text string) {
		add(proto.Item{Role: "system", Kind: "notice", Text: text, TS: ts})
	}
	switch e.Type {
	case "compaction":
		notice("Context was compacted")
		return out
	case "branch_summary":
		notice("Returned from another branch")
		return out
	case "custom_message":
		if e.Display == nil || *e.Display {
			if text := textOf(e.Content); strings.TrimSpace(text) != "" {
				notice(text)
			}
		}
		return out
	case "message":
	default:
		return nil // title/session headers, model/level changes, labels, usage, persona custom entries…
	}
	m := e.Message
	if m == nil {
		return nil
	}
	switch m.Role {
	case "user":
		// A native entry ID survives a cold reparse. Include the entire record
		// so an edit under that same ID invalidates the old block.
		var id string
		var generation proto.InputGeneration
		if json.Unmarshal(e.ID, &id) == nil && id != "" {
			sum := sha256.Sum256(line)
			generation = proto.InputGeneration(fmt.Sprintf("%x", sum[:16]))
		}
		for _, b := range blocks(m.Content) {
			switch {
			case b.Type == "text" && strings.TrimSpace(b.Text) != "":
				add(proto.Item{Role: "user", Kind: "text", Text: b.Text, TS: ts, InputGeneration: generation})
			case b.Type == "image":
				add(proto.Item{Role: "user", Kind: "image", Image: lazyImage(b.MimeType), TS: ts})
			}
		}
	case "assistant":
		for _, b := range blocks(m.Content) {
			switch {
			case b.Type == "thinking" && b.Thinking != "" && !b.Redacted:
				add(proto.Item{Role: "assistant", Kind: "thinking", Text: b.Thinking, TS: ts})
			case b.Type == "text" && strings.TrimSpace(b.Text) != "":
				add(proto.Item{Role: "assistant", Kind: "text", Text: b.Text, TS: ts})
			case b.Type == "toolCall":
				add(proto.Item{Role: "assistant", Kind: "tool_use", ToolName: toolName(b.Name),
					ToolUseID: b.ID, ToolInput: toolInput(b.Arguments), TS: ts})
			}
		}
		switch m.StopReason {
		case "aborted":
			notice("Turn interrupted")
		case "error":
			if strings.TrimSpace(m.ErrorMessage) != "" {
				notice("Error: " + m.ErrorMessage)
			} else {
				notice("An error occurred")
			}
		case "length":
			notice("Output limit reached; the turn stopped")
		}
	case "toolResult":
		add(proto.Item{Role: "user", Kind: "tool_result", ToolUseID: m.ToolCallID, IsError: m.IsError,
			Text: textOf(m.Content), TS: ts})
		for _, b := range blocks(m.Content) {
			if b.Type == "image" {
				add(proto.Item{Role: "user", Kind: "image", ToolUseID: m.ToolCallID, Image: lazyImage(b.MimeType), TS: ts})
			}
		}
	case "bashExecution":
		id := "bash-" + fmt.Sprint(seq)
		add(proto.Item{Role: "assistant", Kind: "tool_use", ToolName: "Bash", ToolUseID: id,
			ToolInput: json.RawMessage(`{"command":` + jsonString(m.Command) + `}`), TS: ts})
		isErr := m.ExitCode != nil && *m.ExitCode != 0
		text := m.Output
		if m.Cancelled {
			text = text + "\n(cancelled)"
		}
		add(proto.Item{Role: "user", Kind: "tool_result", ToolUseID: id, IsError: isErr, Text: text, TS: ts})
	case "custom":
		if m.Display == nil || *m.Display {
			if text := textOf(m.Content); strings.TrimSpace(text) != "" {
				notice(text)
			}
		}
	}
	return out
}

// blocks decodes a content field that is either a block array or a plain string (pi accepts both).
func blocks(raw json.RawMessage) []block {
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return nil
	}
	var out []block
	if err := json.Unmarshal(raw, &out); err == nil {
		return out
	}
	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return []block{{Type: "text", Text: text}}
	}
	return nil
}

// textOf joins the text blocks of a content field.
func textOf(raw json.RawMessage) string {
	var b strings.Builder
	for _, blk := range blocks(raw) {
		if blk.Type == "text" && blk.Text != "" {
			if b.Len() > 0 {
				b.WriteByte('\n')
			}
			b.WriteString(blk.Text)
		}
	}
	return b.String()
}

// lazyImage builds a lazy image reference for a mime type.
func lazyImage(mime string) *proto.Image {
	if strings.TrimSpace(mime) == "" {
		mime = "image/png"
	}
	return &proto.Image{Mime: mime, Lazy: true} // bytes come from session.image when that route supports it
}

// toolInput keeps a tool call's arguments as a JSON object; absent or non-object arguments become nil.
func toolInput(raw json.RawMessage) json.RawMessage {
	t := bytes.TrimSpace(raw)
	if len(t) == 0 || string(t) == "null" || t[0] != '{' {
		return nil
	}
	return raw
}

// jsonString marshals a string as a JSON string literal.
func jsonString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// toolName maps pi/omp tool names to the names the apps render (same table as integrations/pi/lib/map.js plus
// the SDK's common tool map).
func toolName(name string) string {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "bash", "shell", "exec", "execute", "execute_command", "exec_command", "run_command",
		"run_terminal_command", "terminal":
		return "Bash"
	case "read", "read_file":
		return "Read"
	case "write", "write_file":
		return "Write"
	case "edit", "edit_file":
		return "Edit"
	case "multi_edit", "multi-edit":
		return "MultiEdit"
	case "find", "glob":
		return "Glob"
	case "grep", "search_files":
		return "Grep"
	case "ls", "list_directory":
		return "LS"
	case "web_fetch", "web_extract":
		return "WebFetch"
	case "web_search":
		return "WebSearch"
	case "todo_write":
		return "TodoWrite"
	case "ask_user":
		return "AskUserQuestion"
	default:
		return name
	}
}

// timestamp resolves a pi entry timestamp (epoch milliseconds, epoch seconds as a number or numeric string, or
// RFC 3339) to UTC; an absent or invalid value uses the stable file modification time.
func timestamp(raw json.RawMessage, fallback time.Time) time.Time {
	if len(bytes.TrimSpace(raw)) == 0 || string(bytes.TrimSpace(raw)) == "null" {
		return fallback.UTC()
	}
	var n float64
	if err := json.Unmarshal(raw, &n); err == nil {
		return epochMS(int64(n), fallback)
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		if ms, ok := numericSeconds(s); ok {
			return epochMS(ms, fallback)
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			return t.UTC()
		}
		if t, err := time.Parse(time.RFC3339, s); err == nil {
			return t.UTC()
		}
	}
	return fallback.UTC()
}

// numericSeconds parses a non-negative decimal integer string without overflowing int64.
func numericSeconds(s string) (int64, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	n, err := strconv.ParseInt(s, 10, 64)
	if err != nil {
		return 0, false
	}
	return n, true
}

// epochMS normalizes an epoch value that may be seconds or milliseconds.
func epochMS(n int64, fallback time.Time) time.Time {
	ms := n
	if abs64(n) < 1e11 { // seconds
		ms = n * 1000
	}
	if ms <= 0 || abs64(ms) > 8.64e15 {
		return fallback.UTC()
	}
	return time.UnixMilli(ms).UTC()
}

func abs64(n int64) int64 {
	if n < 0 {
		return -n
	}
	return n
}
