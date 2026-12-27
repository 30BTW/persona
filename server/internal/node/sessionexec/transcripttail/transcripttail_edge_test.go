package transcripttail

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/nwverse/persona/server/internal/transcript"
	"pgregory.net/rapid"
)

func TestLineTimeSpacedJSONAndTrailingNonDate(t *testing.T) {
	want := time.Date(2026, 5, 1, 12, 34, 56, 789000000, time.UTC)

	cases := []struct {
		name string
		line string
	}{
		{
			name: "space after colon",
			line: `{"type": "user", "timestamp": "2026-05-01T12:34:56.789Z"}`,
		},
		{
			name: "spaces around colon",
			line: `{"type" : "user", "timestamp" : "2026-05-01T12:34:56.789Z"}`,
		},
		{
			name: "trailing non-date timestamp literal in text",
			line: `{"timestamp": "2026-05-01T12:34:56.789Z", "text": "docs say \"timestamp\":\"not-a-date\""}`,
		},
		{
			name: "escaped valid timestamp inside message string",
			line: `{"timestamp": "2026-05-01T12:34:56.789Z", "text": "quoted \"timestamp\":\"2020-01-01T00:00:00Z\""}`,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := LineTime([]byte(tc.line))
			if !got.Equal(want) {
				t.Fatalf("LineTime(%s) = %v, want %v", tc.line, got, want)
			}
		})
	}
	if got := LineTime([]byte(`{"timestamp": "not-a-date"}`)); !got.IsZero() {
		t.Fatalf("LineTime(invalid) = %v, want zero", got)
	}
}

func TestTranscriptTailLine1UTF8BOM(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "session.jsonl")
	const line1 = `{"type":"assistant","timestamp":"2026-05-01T10:00:00Z","message":{"role":"assistant","content":[{"type":"text","text":"Hello from BOM"}]}}` + "\n"
	if err := os.WriteFile(path, append([]byte{0xef, 0xbb, 0xbf}, []byte(line1)...), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	if qm := ReadQuickMeta(path, st); qm.LastText != "Hello from BOM" {
		t.Fatalf("ReadQuickMeta(BOM) LastText = %q, want %q", qm.LastText, "Hello from BOM")
	}
	if text, _ := LastWordsBefore(f, st.Size()); text != "Hello from BOM" {
		t.Fatalf("LastWordsBefore(BOM) = %q, want %q", text, "Hello from BOM")
	}
	if text, _, _ := StandingWords(f, st.Size(), transcript.Meta{}); text != "Hello from BOM" {
		t.Fatalf("StandingWords(BOM) = %q, want %q", text, "Hello from BOM")
	}
	if lb := lookBack(f, st.Size(), transcript.Meta{}, true, true, true, false); lb.LastText != "Hello from BOM" {
		t.Fatalf("lookBack(BOM) LastText = %q, want %q", lb.LastText, "Hello from BOM")
	}
}

func TestLinesBackAndReadersNilAndInvalidBounds(t *testing.T) {
	// Zero/negative block size must not spin forever.
	done := make(chan struct{})
	go func() {
		defer close(done)
		linesBack(strings.NewReader("a\nb\n"), 4, 0, 0, func([]byte) bool { return true })
		linesBack(strings.NewReader("a\nb\n"), 4, 0, -8, func([]byte) bool { return true })
	}()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("linesBack with non-positive size did not return")
	}

	// Nil readers/callbacks/FileInfo must not panic.
	linesBack(nil, 10, 0, 16, func([]byte) bool { return true })
	linesBack(strings.NewReader("a\n"), 2, 0, 16, nil)
	if text, at, answered := StandingWords(nil, 10, transcript.Meta{}); text != "" || !at.IsZero() || answered {
		t.Fatalf("StandingWords(nil) = (%q, %v, %v), want zero", text, at, answered)
	}
	if text, ok := LastWordsBefore(nil, 10); text != "" || ok {
		t.Fatalf("LastWordsBefore(nil) = (%q, %v), want empty", text, ok)
	}
	if qm := ReadQuickMetaSince("missing.jsonl", nil, QuickMeta{}, ReadHooks{}); qm.Size != 0 {
		t.Fatalf("ReadQuickMetaSince(nil st) = %+v, want zero", qm)
	}
}

func TestRapidLineTimeAndBOMInvariance(t *testing.T) {
	ws := rapid.SampledFrom([]string{"", " ", "\t", "  "})
	rapid.Check(t, func(rt *rapid.T) {
		sec := rapid.Int64Range(1700000000, 1800000000).Draw(rt, "sec")
		nsec := rapid.IntRange(0, 999999999).Draw(rt, "nsec")
		want := time.Unix(sec, int64(nsec)).UTC()
		tsStr := want.Format(time.RFC3339Nano)
		beforeColon := ws.Draw(rt, "beforeColon")
		afterColon := ws.Draw(rt, "afterColon")
		line := fmt.Sprintf(`{"type":"user","timestamp"%s:%s%q}`, beforeColon, afterColon, tsStr)
		got := LineTime([]byte(line))
		if !got.Equal(want) {
			rt.Fatalf("LineTime(%s) = %v, want %v", line, got, want)
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		msg := rapid.StringMatching(`[A-Za-z0-9 ]{1,24}`).Draw(rt, "msg")
		raw := fmt.Sprintf(`{"type":"assistant","timestamp":"2026-05-01T10:00:00Z","message":{"role":"assistant","content":[{"type":"text","text":%q}]}}`+"\n", msg)
		bom := "\xef\xbb\xbf" + raw
		t1, a1, ans1 := StandingWords(strings.NewReader(raw), int64(len(raw)), transcript.Meta{})
		t2, a2, ans2 := StandingWords(strings.NewReader(bom), int64(len(bom)), transcript.Meta{})
		if t1 != t2 || !a1.Equal(a2) || ans1 != ans2 {
			rt.Fatalf("BOM changed StandingWords: plain=(%q,%v,%v) bom=(%q,%v,%v)", t1, a1, ans1, t2, a2, ans2)
		}
	})
}
