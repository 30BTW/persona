package codexwrapper

import (
	"slices"
	"strings"
	"testing"

	"pgregory.net/rapid"
)

func TestLogicalLinesCRLFContinuation(t *testing.T) {
	crlf := "# comment \\\r\nexec codex \\\r\n  --model o3 \\\r\n  \"$@\"\r\n"
	got := LogicalLines(crlf)
	want := []string{
		`# comment \`,
		`exec codex   --model o3   "$@"`,
		"",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("LogicalLines(CRLF) = %#v, want %#v", got, want)
	}
}

func TestRapidLogicalLinesLFAndCRLFMatch(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		n := rapid.IntRange(1, 6).Draw(rt, "lines")
		var parts []string
		for range n {
			line := rapid.SampledFrom([]string{
				"exec codex \\",
				"  --model o3 \\",
				`  "$@"`,
				`# comment \`,
				`echo foo\\`,
				"",
			}).Draw(rt, "line")
			parts = append(parts, line)
		}
		lf := strings.Join(parts, "\n")
		crlf := strings.Join(parts, "\r\n")
		if gotLF, gotCRLF := LogicalLines(lf), LogicalLines(crlf); !slices.Equal(gotLF, gotCRLF) {
			rt.Fatalf("LogicalLines LF vs CRLF mismatch:\nLF:   %#v\nCRLF: %#v", gotLF, gotCRLF)
		}
	})
}
