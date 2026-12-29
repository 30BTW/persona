// Package history reads the Codex-family append-only history indexes:
//
//   - history.jsonl: one {"session_id","text","ts"} line per submitted prompt
//     (ts is epoch seconds);
//   - session_index.jsonl: one {"id","thread_name","updated_at"} line per
//     indexed thread.
//
// Both files are plain JSONL and may be appended to concurrently with reads, so
// the Reader uses the same offset-accurate, half-line-safe machinery as
// package rollout.
package history

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/nwverse/persona/integrations/codex-sdk-go/internal/jsonline"
)

// Entry is one history.jsonl prompt record.
type Entry struct {
	// SessionID is the rollout/thread UUID the prompt belongs to.
	SessionID string `json:"session_id"`
	// Text is the submitted prompt text.
	Text string `json:"text"`
	// TS is the event time as epoch seconds (the wire format is an integer).
	TS int64 `json:"ts"`
	// Time is TS as UTC; zero when TS is absent.
	Time time.Time `json:"-"`
}

// UnmarshalJSON accepts the wire integer ts and tolerates fractional epoch
// seconds, numeric strings, and RFC3339 timestamps for forks. Time is always
// normalized to UTC. Non-object JSON values (such as null) return an error.
func (e *Entry) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return errors.New("history: entry must be a JSON object")
	}
	type alias Entry
	var head struct {
		alias
		TSRaw json.RawMessage `json:"ts"`
	}
	if err := json.Unmarshal(trimmed, &head); err != nil {
		return err
	}
	*e = Entry(head.alias)
	tsRaw := bytes.TrimSpace(head.TSRaw)
	if len(tsRaw) > 0 && !bytes.Equal(tsRaw, []byte("null")) {
		parseEntryTimestamp(tsRaw, e)
	}
	if e.TS != 0 && e.Time.IsZero() {
		e.Time = time.Unix(e.TS, 0).UTC()
	}
	return nil
}

func parseEntryTimestamp(tsRaw []byte, e *Entry) {
	if len(tsRaw) > 0 && tsRaw[0] == '"' {
		var s string
		if err := json.Unmarshal(tsRaw, &s); err != nil {
			return
		}
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
			t = t.UTC()
			e.TS = t.Unix()
			e.Time = t
			return
		}
		parseDecimalTimestamp(s, true, e)
		return
	}
	parseDecimalTimestamp(string(tsRaw), false, e)
}

// parseDecimalTimestamp parses an integer, fractional decimal, or scientific
// epoch-seconds value into e.TS and e.Time without float64 precision loss.
// Sub-nanosecond digits are truncated rather than rounded so an event never
// advances into the following second.
func parseDecimalTimestamp(s string, allowPlus bool, e *Entry) bool {
	const maxEpochSec int64 = 1_000_000_000_000_000 // 1e15
	if s == "" {
		return false
	}
	neg := false
	switch s[0] {
	case '-':
		neg = true
		s = s[1:]
	case '+':
		if !allowPlus {
			return false
		}
		s = s[1:]
	}
	if s == "" {
		return false
	}

	mantissa := s
	var exp int64
	if idx := strings.IndexAny(s, "eE"); idx >= 0 {
		mantissa = s[:idx]
		expStr := s[idx+1:]
		if expStr == "" {
			return false
		}
		expNeg := false
		if expStr[0] == '-' {
			expNeg = true
			expStr = expStr[1:]
		} else if expStr[0] == '+' {
			expStr = expStr[1:]
		}
		if expStr == "" || !allASCIIDigits(expStr) {
			return false
		}
		// Accumulate in int64 with saturation so large exponents cannot wrap on
		// 32-bit platforms (e.g. 1e4294967297).
		const expCap int64 = 1_000_000_000
		var val int64
		for i := range len(expStr) {
			if val < expCap {
				val = val*10 + int64(expStr[i]-'0')
				if val > expCap {
					val = expCap
				}
			}
		}
		if expNeg {
			exp = -val
		} else {
			exp = val
		}
	}

	intPart, fracPart, hasDot := strings.Cut(mantissa, ".")
	if hasDot {
		if strings.Contains(fracPart, ".") {
			return false
		}
		if !allowPlus && (intPart == "" || fracPart == "") {
			return false
		}
	}
	if intPart == "" && fracPart == "" {
		return false
	}
	if !allASCIIDigits(intPart) || !allASCIIDigits(fracPart) {
		return false
	}

	totalDigits := len(intPart) + len(fracPart)
	firstNZ := -1
	for i := range totalDigits {
		var b byte
		if i < len(intPart) {
			b = intPart[i]
		} else {
			b = fracPart[i-len(intPart)]
		}
		if b != '0' {
			firstNZ = i
			break
		}
	}
	if firstNZ < 0 {
		return true
	}

	effDot := int64(len(intPart)) + int64(exp) - int64(firstNZ)
	if effDot > 16 {
		return false
	}
	if effDot <= -9 {
		return true
	}

	digitAt := func(pos int64) byte {
		if pos < 0 {
			return '0'
		}
		idx := int64(firstNZ) + pos
		if idx >= int64(totalDigits) {
			return '0'
		}
		if idx < int64(len(intPart)) {
			return intPart[idx]
		}
		return fracPart[idx-int64(len(intPart))]
	}

	var sec int64
	for pos := int64(0); pos < effDot; pos++ {
		sec = sec*10 + int64(digitAt(pos)-'0')
	}
	var nsec int64
	for k := int64(0); k < 9; k++ {
		nsec = nsec*10 + int64(digitAt(effDot+k)-'0')
	}
	if sec > maxEpochSec || (sec == maxEpochSec && nsec > 0) {
		return false
	}
	if sec == 0 && nsec == 0 {
		return true
	}
	var t time.Time
	if neg {
		if nsec == 0 {
			t = time.Unix(-sec, 0).UTC()
		} else {
			t = time.Unix(-sec-1, 1_000_000_000-nsec).UTC()
		}
	} else {
		t = time.Unix(sec, nsec).UTC()
	}
	e.TS = t.Unix()
	e.Time = t
	return true
}

func allASCIIDigits(s string) bool {
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// ThreadIndex is one session_index.jsonl row.
type ThreadIndex struct {
	ID         string    `json:"id"`
	ThreadName string    `json:"thread_name"`
	UpdatedAt  time.Time `json:"updated_at"`
}

// Reader incrementally reads a JSONL index file.
type Reader struct {
	jl   *jsonline.Reader
	file *os.File
}

// NewReader opens path at offset zero.
func NewReader(path string) (*Reader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	return &Reader{jl: jsonline.New(f), file: f}, nil
}

// NewReaderAt resumes at a previously persisted byte offset.
func NewReaderAt(path string, offset int64) (*Reader, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	jl, err := jsonline.NewAt(f, offset)
	if err != nil {
		_ = f.Close()
		return nil, err
	}
	return &Reader{jl: jl, file: f}, nil
}

// Offset is the next line's byte offset.
func (r *Reader) Offset() int64 { return r.jl.Offset() }

// Close closes the file.
func (r *Reader) Close() error { return r.file.Close() }

// NextEntry reads the next history.jsonl entry, skipping blank lines. A
// partial trailing line yields jsonline.ErrPartialLine and stays buffered.
func (r *Reader) NextEntry() (*Entry, error) {
	for {
		line, err := r.jl.Next()
		if err != nil {
			return nil, err
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var e Entry
		if err := json.Unmarshal(line, &e); err != nil {
			return nil, fmt.Errorf("history: malformed entry at %d: %w", r.jl.LastStart(), err)
		}
		return &e, nil
	}
}

// NextThread reads the next session_index.jsonl row, skipping blank lines.
func (r *Reader) NextThread() (*ThreadIndex, error) {
	for {
		line, err := r.jl.Next()
		if err != nil {
			return nil, err
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		t, err := decodeThreadIndex(trimmed)
		if err != nil {
			return nil, fmt.Errorf("history: malformed thread index row at %d: %w", r.jl.LastStart(), err)
		}
		return &t, nil
	}
}

func decodeThreadIndex(trimmed []byte) (ThreadIndex, error) {
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return ThreadIndex{}, errors.New("thread index row must be a JSON object")
	}
	var t ThreadIndex
	if err := json.Unmarshal(trimmed, &t); err != nil {
		return ThreadIndex{}, err
	}
	return t, nil
}

// ReadEntries reads every valid entry of history.jsonl, accepting a final line
// without a newline and skipping blank or malformed/half-written lines.
func ReadEntries(path string) ([]Entry, error) {
	r, err := NewReader(path)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var out []Entry
	for {
		line, err := r.jl.NextFinal()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return out, err
		}
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var e Entry
		if err := json.Unmarshal(line, &e); err != nil {
			continue
		}
		out = append(out, e)
	}
	return out, nil
}

// ReadThreadIndex reads every valid row of session_index.jsonl, accepting a
// final line without a newline and skipping blank or malformed/half-written
// lines.
func ReadThreadIndex(path string) ([]ThreadIndex, error) {
	r, err := NewReader(path)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	var out []ThreadIndex
	for {
		line, err := r.jl.NextFinal()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return out, err
		}
		trimmed := bytes.TrimSpace(line)
		if len(trimmed) == 0 {
			continue
		}
		t, err := decodeThreadIndex(trimmed)
		if err != nil {
			continue
		}
		out = append(out, t)
	}
	return out, nil
}

// EntriesBySession groups entries by session id while preserving file order.
func EntriesBySession(entries []Entry) map[string][]Entry {
	out := make(map[string][]Entry)
	for _, e := range entries {
		if e.SessionID == "" {
			continue
		}
		out[e.SessionID] = append(out[e.SessionID], e)
	}
	return out
}
