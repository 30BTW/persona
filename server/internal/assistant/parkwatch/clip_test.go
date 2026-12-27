package parkwatch

import (
	"strings"
	"testing"
	"unicode/utf8"

	"pgregory.net/rapid"
)

// TestClipKeepsRuneBoundary pins the byte budget of a diagnostic while never
// splitting a multibyte rune, so the stored/alerted text stays valid UTF-8.
func TestClipKeepsRuneBoundary(t *testing.T) {
	long := strings.Repeat("中", 1100) // 3300 bytes, far beyond the 2048-byte cap.
	got := clip(long, 2048)
	if !utf8.ValidString(got) {
		t.Fatalf("clip split a rune and produced invalid UTF-8: %q", got)
	}
	if !strings.HasSuffix(got, "…") {
		t.Fatalf("clip lost its ellipsis: %q", got)
	}
	if len(got) > 2048+len("…") {
		t.Fatalf("clip length %d exceeds the byte cap plus ellipsis", len(got))
	}

	ascii := strings.Repeat("a", 4096)
	gotASCII := clip(ascii, 2048)
	if len(gotASCII) > 2048+len("…") || !utf8.ValidString(gotASCII) {
		t.Fatalf("ASCII clip len=%d valid=%v", len(gotASCII), utf8.ValidString(gotASCII))
	}

	short := "short text"
	if clip(short, 2048) != short {
		t.Fatalf("a string within the cap must come back unchanged")
	}
}

// TestRapidClipPreservesUTF8 checks the invariant over bounded random input:
// the result is valid UTF-8, within cap + ellipsis bytes, and unchanged when
// the input already fits.
func TestRapidClipPreservesUTF8(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		cap := rapid.IntRange(1, 4096).Draw(rt, "cap")
		s := rapid.String().Draw(rt, "text")

		if len(s) <= cap {
			if got := clip(s, cap); got != s {
				rt.Fatalf("fitting string was changed: got %q want %q", got, s)
			}
			return
		}

		got := clip(s, cap)
		if !utf8.ValidString(got) {
			rt.Fatalf("clip(%q, %d) produced invalid UTF-8", s, cap)
		}
		if len(got) > cap+len("…") {
			rt.Fatalf("clip length %d exceeds %d bytes plus ellipsis", len(got), cap)
		}
		if !strings.HasSuffix(got, "…") {
			rt.Fatalf("clipped output missing ellipsis: %q", got)
		}
	})
}
