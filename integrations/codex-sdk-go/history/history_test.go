package history

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/integrations/codex-sdk-go/internal/jsonline"
	"pgregory.net/rapid"
)

func TestReadEntriesRealShape(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "history.jsonl")
	content := `{"session_id":"11111111-1111-4111-8111-111111111111","text":"first prompt","ts":1780043779}
{"session_id":"11111111-1111-4111-8111-111111111111","text":"second prompt","ts":1780043800}
{"session_id":"22222222-2222-4222-8222-222222222222","text":"other session","ts":1780043900}
`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	entries, err := ReadEntries(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 3 {
		t.Fatalf("entries = %d", len(entries))
	}
	if entries[0].Text != "first prompt" || entries[0].TS != 1780043779 || entries[0].Time.Unix() != 1780043779 {
		t.Fatalf("entry0 = %+v", entries[0])
	}
	groups := EntriesBySession(entries)
	if len(groups["11111111-1111-4111-8111-111111111111"]) != 2 {
		t.Fatalf("grouping = %+v", groups)
	}
}

func TestEntryAcceptsStringTimestamp(t *testing.T) {
	path := filepath.Join(t.TempDir(), "h.jsonl")
	if err := os.WriteFile(path, []byte(`{"session_id":"s","text":"x","ts":"2026-01-01T00:00:00Z"}`+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	entries, err := ReadEntries(path)
	if err != nil {
		t.Fatal(err)
	}
	if entries[0].TS != 1767225600 {
		t.Fatalf("string ts -> %d", entries[0].TS)
	}
}

func TestThreadIndex(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session_index.jsonl")
	content := `{"id":"019f3a90-7e5b-7dd0-8fcb-760078adc38f","thread_name":"Title A","updated_at":"2026-07-07T03:13:14.919176582Z"}
{"id":"019f3b34-9e9e-7eb0-a4a7-82cc76fb0a70","thread_name":"Title B","updated_at":"2026-07-07T06:12:57.558742971Z"}`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	rows, err := ReadThreadIndex(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(rows) != 2 || rows[0].ThreadName != "Title A" || rows[0].UpdatedAt.Year() != 2026 {
		t.Fatalf("rows = %+v", rows)
	}
}

func TestIncrementalHistoryCursorAndPartial(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	r, err := NewReader(path)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()

	_, _ = f.WriteString(`{"session_id":"s","text":"a","ts":1}` + "\n")
	e, err := r.NextEntry()
	if err != nil || e.Text != "a" {
		t.Fatalf("e=%+v err=%v", e, err)
	}
	_, _ = f.WriteString(`{"session_id":"s","text":"par`)
	if _, err := r.NextEntry(); !errors.Is(err, jsonline.ErrPartialLine) {
		t.Fatalf("partial err = %v", err)
	}
	off := r.Offset()
	_, _ = f.WriteString(`tial","ts":2}` + "\n")
	e, err = r.NextEntry()
	if err != nil || e.Text != "partial" {
		t.Fatalf("completed e=%+v err=%v", e, err)
	}
	if off != int64(len(`{"session_id":"s","text":"a","ts":1}`)+1) {
		t.Fatalf("parked offset %d", off)
	}
	if _, err := r.NextEntry(); !errors.Is(err, io.EOF) {
		t.Fatalf("eof=%v", err)
	}
}

func TestReadEntriesSkipsBlankAndMalformedLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	content := "\n   \r\n" +
		`{"session_id":"s1","text":"first","ts":1780043779}` + "\n" +
		"\t \n" +
		`{corrupt json line` + "\n" +
		`{"session_id":"s2","text":"second","ts":1780043800}` + "\n" +
		`{"session_id":"s3","text":"half-written`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	entries, err := ReadEntries(path)
	if err != nil {
		t.Fatalf("ReadEntries err = %v, want nil", err)
	}
	if len(entries) != 2 || entries[0].SessionID != "s1" || entries[0].Text != "first" ||
		entries[1].SessionID != "s2" || entries[1].Text != "second" {
		t.Fatalf("entries = %+v, want [s1/first, s2/second]", entries)
	}
}

func TestReadThreadIndexSkipsBlankAndMalformedLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "session_index.jsonl")
	content := "\n" +
		`{"id":"id-1","thread_name":"Title A","updated_at":"2026-07-07T03:13:14Z"}` + "\n" +
		"   \n" +
		`not-json` + "\n" +
		`{"id":"id-2","thread_name":"Title B","updated_at":"2026-07-07T06:12:57Z"}` + "\n" +
		`{"id":"id-3","thread_name":"partial`
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	rows, err := ReadThreadIndex(path)
	if err != nil {
		t.Fatalf("ReadThreadIndex err = %v, want nil", err)
	}
	if len(rows) != 2 || rows[0].ID != "id-1" || rows[0].ThreadName != "Title A" ||
		rows[1].ID != "id-2" || rows[1].ThreadName != "Title B" {
		t.Fatalf("rows = %+v, want [id-1/Title A, id-2/Title B]", rows)
	}
}

func TestIncrementalReaderSkipsBlankLines(t *testing.T) {
	dir := t.TempDir()

	hPath := filepath.Join(dir, "history.jsonl")
	hContent := "\n  \r\n" +
		`{"session_id":"s1","text":"one","ts":1}` + "\n" +
		"\n" +
		`{"session_id":"s2","text":"two","ts":2}` + "\n" +
		"\n" +
		`{"session_id":"s3","text":"partial`
	if err := os.WriteFile(hPath, []byte(hContent), 0o644); err != nil {
		t.Fatal(err)
	}
	hr, err := NewReader(hPath)
	if err != nil {
		t.Fatal(err)
	}
	defer hr.Close()

	e1, err := hr.NextEntry()
	if err != nil || e1.Text != "one" {
		t.Fatalf("e1 = %+v, err = %v", e1, err)
	}
	e2, err := hr.NextEntry()
	if err != nil || e2.Text != "two" {
		t.Fatalf("e2 = %+v, err = %v", e2, err)
	}
	if _, err := hr.NextEntry(); !errors.Is(err, jsonline.ErrPartialLine) {
		t.Fatalf("trailing partial err = %v, want ErrPartialLine", err)
	}

	idxPath := filepath.Join(dir, "session_index.jsonl")
	idxContent := "\n\t\n" +
		`{"id":"t1","thread_name":"One","updated_at":"2026-07-07T03:13:14Z"}` + "\n" +
		"   \n" +
		`{"id":"t2","thread_name":"Two","updated_at":"2026-07-07T03:14:14Z"}` + "\n" +
		"\n"
	if err := os.WriteFile(idxPath, []byte(idxContent), 0o644); err != nil {
		t.Fatal(err)
	}
	tr, err := NewReader(idxPath)
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()

	t1, err := tr.NextThread()
	if err != nil || t1.ThreadName != "One" {
		t.Fatalf("t1 = %+v, err = %v", t1, err)
	}
	t2, err := tr.NextThread()
	if err != nil || t2.ThreadName != "Two" {
		t.Fatalf("t2 = %+v, err = %v", t2, err)
	}
	if _, err := tr.NextThread(); !errors.Is(err, io.EOF) {
		t.Fatalf("eof = %v, want io.EOF", err)
	}
}

func TestEntryTimestampNormalizationAndFormats(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	content := strings.Join([]string{
		`{"session_id":"s1","text":"offset","ts":"2026-01-01T08:00:00+08:00"}`,
		`{"session_id":"s2","text":"float","ts":1780043779.25}`,
		`{"session_id":"s3","text":"numstr","ts":"1780043800"}`,
		`{"session_id":"s4","text":"floatstr","ts":"1780043800.5"}`,
	}, "\n") + "\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	entries, err := ReadEntries(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 4 {
		t.Fatalf("len = %d, want 4", len(entries))
	}
	if entries[0].TS != 1767225600 || entries[0].Time.Location() != time.UTC {
		t.Fatalf("entry[0] = %+v (loc=%v), want UTC 1767225600", entries[0], entries[0].Time.Location())
	}
	if entries[1].TS != 1780043779 || entries[1].Time.Location() != time.UTC || entries[1].Time.Nanosecond() != 250_000_000 {
		t.Fatalf("entry[1] = %+v, want 1780043779.25 UTC", entries[1])
	}
	if entries[2].TS != 1780043800 || entries[2].Time.Unix() != 1780043800 || entries[2].Time.Location() != time.UTC {
		t.Fatalf("entry[2] = %+v, want 1780043800 UTC", entries[2])
	}
	if entries[3].TS != 1780043800 || entries[3].Time.Nanosecond() != 500_000_000 || entries[3].Time.Location() != time.UTC {
		t.Fatalf("entry[3] = %+v, want 1780043800.5 UTC", entries[3])
	}

	// Edge cases: exact nanosecond precision without float64 rounding,
	// overflow float, NaN/Inf strings, zero, and negative fractional seconds.
	edgePath := filepath.Join(t.TempDir(), "edge.jsonl")
	edgeContent := strings.Join([]string{
		`{"session_id":"e1","text":"huge","ts":1e30}`,
		`{"session_id":"e2","text":"nanstr","ts":"NaN"}`,
		`{"session_id":"e3","text":"zero","ts":0}`,
		`{"session_id":"e4","text":"negfrac","ts":-1.25}`,
		`{"session_id":"e5","text":"nines-num","ts":1780043779.999999999}`,
		`{"session_id":"e6","text":"nines-str","ts":"1780043779.9999999999"}`,
		`{"session_id":"e7","text":"exact-ms","ts":1780043779.123}`,
		`{"session_id":"e8","text":"exact-ms-str","ts":"1780043779.123"}`,
		`{"session_id":"e9","text":"exp32-wrap","ts":1e4294967297}`,
		`{"session_id":"e10","text":"exp32-wrap-str","ts":"1e4294967297"}`,
		`{"session_id":"e11","text":"exp32-neg-wrap","ts":1e-4294967297}`,
	}, "\n") + "\n"
	if err := os.WriteFile(edgePath, []byte(edgeContent), 0o644); err != nil {
		t.Fatal(err)
	}
	edges, err := ReadEntries(edgePath)
	if err != nil {
		t.Fatal(err)
	}
	if len(edges) != 11 {
		t.Fatalf("edges len = %d, want 11", len(edges))
	}
	if edges[0].TS != 0 || !edges[0].Time.IsZero() {
		t.Fatalf("overflow float should stay zero: %+v", edges[0])
	}
	if edges[1].TS != 0 || !edges[1].Time.IsZero() {
		t.Fatalf("NaN string should stay zero: %+v", edges[1])
	}
	if edges[2].TS != 0 || !edges[2].Time.IsZero() {
		t.Fatalf("zero ts should keep zero Time: %+v", edges[2])
	}
	if edges[3].TS != -2 || edges[3].Time.Location() != time.UTC || edges[3].Time.Nanosecond() != 750_000_000 {
		t.Fatalf("negfrac = %+v, want TS=-2 +750ms UTC", edges[3])
	}
	if edges[4].TS != 1780043779 || edges[4].Time.Nanosecond() != 999_999_999 || edges[4].Time.Location() != time.UTC {
		t.Fatalf("nines-num = %+v, want 1780043779.999999999 UTC", edges[4])
	}
	if edges[5].TS != 1780043779 || edges[5].Time.Nanosecond() != 999_999_999 || edges[5].Time.Location() != time.UTC {
		t.Fatalf("nines-str = %+v, want 1780043779.999999999 UTC", edges[5])
	}
	if edges[6].TS != 1780043779 || edges[6].Time.Nanosecond() != 123_000_000 || edges[6].Time.Location() != time.UTC {
		t.Fatalf("exact-ms = %+v, want 1780043779.123000000 UTC", edges[6])
	}
	if edges[7].TS != 1780043779 || edges[7].Time.Nanosecond() != 123_000_000 || edges[7].Time.Location() != time.UTC {
		t.Fatalf("exact-ms-str = %+v, want 1780043779.123000000 UTC", edges[7])
	}
	if edges[8].TS != 0 || !edges[8].Time.IsZero() {
		t.Fatalf("exp32-wrap should be rejected as out of range: %+v", edges[8])
	}
	if edges[9].TS != 0 || !edges[9].Time.IsZero() {
		t.Fatalf("exp32-wrap-str should be rejected as out of range: %+v", edges[9])
	}
	if edges[10].TS != 0 || !edges[10].Time.IsZero() {
		t.Fatalf("exp32-neg-wrap should truncate to zero: %+v", edges[10])
	}
}

func TestEntryDecimalTimestampRapid(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		neg := rapid.Bool().Draw(t, "neg")
		sec := rapid.Int64Range(0, 2_000_000_000).Draw(t, "sec")
		fracLen := rapid.IntRange(0, 12).Draw(t, "fracLen")
		fracDigits := ""
		if fracLen > 0 {
			b := make([]byte, fracLen)
			for i := range b {
				b[i] = byte('0' + rapid.IntRange(0, 9).Draw(t, "d"))
			}
			fracDigits = string(b)
		}

		// Compute expected nanosecond truncation (first 9 digits right-padded with zeros).
		var nsec int64
		for i := range 9 {
			var d byte = '0'
			if i < len(fracDigits) {
				d = fracDigits[i]
			}
			nsec = nsec*10 + int64(d-'0')
		}

		numText := fmt.Sprintf("%d", sec)
		if fracLen > 0 {
			numText += "." + fracDigits
		}
		if neg {
			numText = "-" + numText
		}
		asString := rapid.Bool().Draw(t, "asString")
		var payload string
		if asString {
			payload = fmt.Sprintf(`{"session_id":"s","text":"t","ts":%q}`, numText)
		} else {
			payload = fmt.Sprintf(`{"session_id":"s","text":"t","ts":%s}`, numText)
		}

		var e Entry
		if err := json.Unmarshal([]byte(payload), &e); err != nil {
			t.Fatalf("unmarshal %s: %v", payload, err)
		}
		if sec == 0 && nsec == 0 {
			if e.TS != 0 || !e.Time.IsZero() {
				t.Fatalf("zero %s -> TS=%d Time=%v, want zero", payload, e.TS, e.Time)
			}
			return
		}
		var wantTime time.Time
		if neg {
			if nsec == 0 {
				wantTime = time.Unix(-sec, 0).UTC()
			} else {
				wantTime = time.Unix(-sec-1, 1_000_000_000-nsec).UTC()
			}
		} else {
			wantTime = time.Unix(sec, nsec).UTC()
		}
		if e.TS != wantTime.Unix() || !e.Time.Equal(wantTime) || e.Time.Location() != time.UTC {
			t.Fatalf("%s -> TS=%d Time=%v (loc=%v), want TS=%d Time=%v UTC",
				payload, e.TS, e.Time, e.Time.Location(), wantTime.Unix(), wantTime)
		}
	})
}

func TestHistoryRejectsNullJSONLines(t *testing.T) {
	dir := t.TempDir()

	hPath := filepath.Join(dir, "history.jsonl")
	hContent := "null\n" + `{"session_id":"s1","text":"ok","ts":1}` + "\n  null  \n"
	if err := os.WriteFile(hPath, []byte(hContent), 0o644); err != nil {
		t.Fatal(err)
	}
	entries, err := ReadEntries(hPath)
	if err != nil {
		t.Fatalf("ReadEntries: %v", err)
	}
	if len(entries) != 1 || entries[0].SessionID != "s1" {
		t.Fatalf("ReadEntries = %+v, want only s1", entries)
	}
	hr, err := NewReader(hPath)
	if err != nil {
		t.Fatal(err)
	}
	defer hr.Close()
	if _, err := hr.NextEntry(); err == nil {
		t.Fatal("NextEntry accepted literal null line, want malformed error")
	}
	e, err := hr.NextEntry()
	if err != nil || e.SessionID != "s1" {
		t.Fatalf("second NextEntry = %+v, err=%v", e, err)
	}

	idxPath := filepath.Join(dir, "session_index.jsonl")
	idxContent := "null\n" + `{"id":"t1","thread_name":"One","updated_at":"2026-07-07T03:13:14Z"}` + "\n"
	if err := os.WriteFile(idxPath, []byte(idxContent), 0o644); err != nil {
		t.Fatal(err)
	}
	rows, err := ReadThreadIndex(idxPath)
	if err != nil {
		t.Fatalf("ReadThreadIndex: %v", err)
	}
	if len(rows) != 1 || rows[0].ID != "t1" {
		t.Fatalf("ReadThreadIndex = %+v, want only t1", rows)
	}
	tr, err := NewReader(idxPath)
	if err != nil {
		t.Fatal(err)
	}
	defer tr.Close()
	if _, err := tr.NextThread(); err == nil {
		t.Fatal("NextThread accepted literal null line, want malformed error")
	}
}
