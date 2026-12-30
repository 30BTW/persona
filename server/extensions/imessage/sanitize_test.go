package imessage

import (
	"fmt"
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"pgregory.net/rapid"
)

// TestSanitizeDisplayNameStripsUnicodeLineSeparators pins that every line break an external machine name can carry
// is neutralized: U+2028 LINE SEPARATOR and U+2029 PARAGRAPH SEPARATOR are not control characters, so the
// control/bidi filter alone lets them reach status text.
func TestSanitizeDisplayNameStripsUnicodeLineSeparators(t *testing.T) {
	lineSep := string(rune(0x2028))
	paraSep := string(rune(0x2029))
	rlo := string(rune(0x202E))
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"line separator", "node-a" + lineSep + "box-1", "node-a box-1"},
		{"paragraph separator", "node-a" + paraSep + "box-1", "node-a box-1"},
		{"surrounded", "  node-a" + lineSep + paraSep + "box-1  ", "node-a  box-1"},
		{"mixed bidi and line separator", " box-1" + rlo + lineSep + "node-a ", "box-1 node-a"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := sanitizeDisplayName(tc.in)
			if got != tc.want {
				t.Fatalf("sanitizeDisplayName(%q) = %q, want %q", tc.in, got, tc.want)
			}
			if strings.ContainsAny(got, "\r\n"+lineSep+paraSep) {
				t.Fatalf("sanitizeDisplayName(%q) kept a line break: %q", tc.in, got)
			}
			if !utf8.ValidString(got) {
				t.Fatalf("sanitizeDisplayName(%q) produced invalid UTF-8: %q", tc.in, got)
			}
		})
	}
}

// TestSanitizeDisplayNameProperty runs randomized external names built from printable text, whitespace, controls,
// bidi format characters and Unicode line separators through sanitizeDisplayName and asserts the result carries
// none of those characters, stays valid UTF-8 and is trimmed.
func TestSanitizeDisplayNameProperty(t *testing.T) {
	pieces := []string{
		"node-a", "box-1", " ",
		string(rune(0x09)), string(rune(0x0D)), string(rune(0x0A)),
		string(rune(0x07)), string(rune(0x1B)),
		string(rune(0x202E)), string(rune(0x2066)), string(rune(0x200E)),
		string(rune(0x2028)), string(rune(0x2029)),
	}
	bad := map[rune]bool{
		0x09: true, 0x0D: true, 0x0A: true, 0x07: true, 0x1B: true,
		0x202E: true, 0x2066: true, 0x200E: true, 0x2028: true, 0x2029: true,
	}
	var withControl, withBidi, withLineSep, changed int

	for i := range 3 {
		t.Run(fmt.Sprintf("seed-%d", i), func(t *testing.T) {
			rapid.Check(t, func(rt *rapid.T) {
				n := rapid.IntRange(1, 12).Draw(rt, "length")
				var in strings.Builder
				for j := 0; j < n; j++ {
					p := pieces[rapid.IntRange(0, len(pieces)-1).Draw(rt, "piece")]
					in.WriteString(p)
					switch p {
					case string(rune(0x09)), string(rune(0x0D)), string(rune(0x0A)),
						string(rune(0x07)), string(rune(0x1B)):
						withControl++
					case string(rune(0x202E)), string(rune(0x2066)), string(rune(0x200E)):
						withBidi++
					case string(rune(0x2028)), string(rune(0x2029)):
						withLineSep++
					}
				}
				s := in.String()
				got := sanitizeDisplayName(s)
				if !utf8.ValidString(got) {
					rt.Fatalf("sanitizeDisplayName(%q) produced invalid UTF-8: %q", s, got)
				}
				if strings.TrimSpace(got) != got {
					rt.Fatalf("sanitizeDisplayName(%q) is not trimmed: %q", s, got)
				}
				for _, r := range got {
					if unicode.IsControl(r) || isBidiFormat(r) || r == 0x2028 || r == 0x2029 || bad[r] {
						rt.Fatalf("sanitizeDisplayName(%q) kept U+%04X: %q", s, r, got)
					}
				}
				if got != s {
					changed++
				}
			})
		})
	}
	if withControl < 20 || withBidi < 20 || withLineSep < 20 || changed < 20 {
		t.Fatalf("anti-vacuity: control=%d bidi=%d lineSep=%d changed=%d", withControl, withBidi, withLineSep, changed)
	}
}
