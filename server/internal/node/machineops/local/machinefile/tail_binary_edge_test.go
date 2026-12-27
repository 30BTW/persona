package machinefile_test

import (
	"bytes"
	"io"
	"math"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/nwverse/persona/server/internal/node/machineops/local/machinefile"
	"pgregory.net/rapid"
)

func TestTrimTrailingPartialRunePreservesValidTailAndRejectsIllegalBytes(t *testing.T) {
	// Early invalid UTF-8 byte followed by valid ASCII must NOT lose valid trailing bytes.
	mixed := []byte("bad\xffhello world")
	if got := machinefile.TrimTrailingPartialRune(mixed); !bytes.Equal(got, mixed) {
		t.Fatalf("TrimTrailingPartialRune(%x) = %x, want unchanged %x", mixed, got, mixed)
	}

	// Early invalid UTF-8 byte followed by a truncated 3-byte UTF-8 rune must strip only the partial rune.
	mixedPartial := []byte("bad\xffhi\xe4\xb8")
	wantMixedPartial := []byte("bad\xffhi")
	if got := machinefile.TrimTrailingPartialRune(mixedPartial); !bytes.Equal(got, wantMixedPartial) {
		t.Fatalf("TrimTrailingPartialRune(%x) = %x, want %x", mixedPartial, got, wantMixedPartial)
	}

	// Trailing illegal non-UTF-8 bytes (0xff, 0xfe, overlong, surrogate) are NOT partial runes
	// and must not be stripped so IsBinaryPreviewContent still detects binary/non-UTF-8 payloads.
	for _, tc := range []struct {
		name string
		data []byte
	}{
		{"single_ff", []byte("hello\xff")},
		{"triple_invalid", []byte("hello\xff\xfe\xfd")},
		{"overlong_c0", []byte("hello\xc0")},
		{"overlong_e0_80", []byte("hello\xe0\x80")},
		{"surrogate_ed_a0", []byte("hello\xed\xa0")},
		{"stray_continuation", []byte("hello\x80")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := machinefile.TrimTrailingPartialRune(tc.data); !bytes.Equal(got, tc.data) {
				t.Fatalf("TrimTrailingPartialRune(%x) = %x, want unchanged", tc.data, got)
			}
			if bin, _ := machinefile.IsBinaryPreviewContent("sample.txt", tc.data, false, true); !bin {
				t.Fatalf("IsBinaryPreviewContent(%s) = false, want true (binary/invalid UTF-8)", tc.name)
			}
		})
	}

	// Valid partial 2-, 3-, and 4-byte prefixes are stripped cleanly.
	for _, prefix := range [][]byte{
		[]byte("hi\xc3"),
		[]byte("hi\xe4"),
		[]byte("hi\xe4\xb8"),
		[]byte("hi\xf0"),
		[]byte("hi\xf0\x9f"),
		[]byte("hi\xf0\x9f\x98"),
	} {
		if got := machinefile.TrimTrailingPartialRune(prefix); string(got) != "hi" {
			t.Fatalf("TrimTrailingPartialRune(%x) = %q, want \"hi\"", prefix, got)
		}
	}
}

func TestStreamedMIMECaseInsensitive(t *testing.T) {
	if !machinefile.StreamedMIME("IMAGE/PNG") {
		t.Fatal("StreamedMIME(IMAGE/PNG) = false, want true")
	}
	if !machinefile.StreamedMIME(" Application/PDF; charset=binary ") {
		t.Fatal("StreamedMIME(Application/PDF) = false, want true")
	}
	if machinefile.StreamedMIME("IMAGE/SVG+XML") {
		t.Fatal("StreamedMIME(IMAGE/SVG+XML) = true, want false")
	}
}

func TestTailWindowNonPositiveBoundsAndNilReader(t *testing.T) {
	content := []byte("alpha\nbeta\ngamma") // no trailing newline
	r := bytes.NewReader(content)

	buf, offset, trimmed, err := machinefile.TailWindow(r, int64(len(content)), 0, 1<<20)
	if err != nil || len(buf) != 0 || offset != int64(len(content)) || !trimmed {
		t.Fatalf("TailWindow(lines=0) = (buf=%q, offset=%d, trimmed=%v, err=%v), want empty at EOF", buf, offset, trimmed, err)
	}

	buf, offset, trimmed, err = machinefile.TailWindow(r, int64(len(content)), -3, 1<<20)
	if err != nil || len(buf) != 0 || offset != int64(len(content)) || !trimmed {
		t.Fatalf("TailWindow(lines=-3) = (buf=%q, offset=%d, trimmed=%v, err=%v), want empty at EOF", buf, offset, trimmed, err)
	}

	buf, offset, _, err = machinefile.TailWindow(r, -5, 10, 1024)
	if err != nil || len(buf) != 0 || offset != 0 {
		t.Fatalf("TailWindow(size=-5) = (buf=%q, offset=%d, err=%v), want empty at 0", buf, offset, err)
	}

	buf, offset, _, err = machinefile.TailWindow(r, int64(len(content)), 10, 0)
	if err != nil || len(buf) != 0 || offset != int64(len(content)) {
		t.Fatalf("TailWindow(maxBytes=0) = (buf=%q, offset=%d, err=%v), want empty at size", buf, offset, err)
	}

	if _, _, _, err := machinefile.TailWindow(nil, 10, 5, 1024); err == nil {
		t.Fatal("TailWindow(nil reader) = nil error, want error")
	}
}

func TestTailWindowShrinkingFileAndMaxIntLines(t *testing.T) {
	// Simulate a file that shrank from 100 KiB (reported by Stat) to 3 lines before TailWindow reads.
	actual := []byte("one\ntwo\nthree\n")
	buf, offset, trimmed, err := machinefile.TailWindow(bytes.NewReader(actual), 100<<10, 2, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if string(buf) != "two\nthree\n" || offset != 4 || !trimmed {
		t.Fatalf("shrunk TailWindow = (buf=%q, offset=%d, trimmed=%v), want (\"two\\nthree\\n\", 4, true)", buf, offset, trimmed)
	}

	// MaxInt lines on a trailing-newline file must not overflow lines+1.
	buf, offset, _, err = machinefile.TailWindow(bytes.NewReader(actual), int64(len(actual)), math.MaxInt, 1<<20)
	if err != nil {
		t.Fatal(err)
	}
	if string(buf) != string(actual) || offset != 0 {
		t.Fatalf("MaxInt lines TailWindow = (buf=%q, offset=%d), want full file at 0", buf, offset)
	}
}

type shrinkingMidReadAt struct {
	first  []byte
	second []byte
	calls  int
}

func (s *shrinkingMidReadAt) ReadAt(p []byte, off int64) (int, error) {
	s.calls++
	if s.calls == 1 {
		// Full read of trailing block.
		n := copy(p, s.first)
		return n, nil
	}
	// File truncated mid-read: short read with EOF before the already-read suffix.
	n := copy(p, s.second)
	return n, io.EOF
}

func TestTailWindowDoesNotStitchNonContiguousHole(t *testing.T) {
	const block = 32 << 10
	trailing := bytes.Repeat([]byte("z"), block)
	shortEarlier := []byte("earlier\n")
	r := &shrinkingMidReadAt{first: trailing, second: shortEarlier}
	buf, offset, _, err := machinefile.TailWindow(r, 2*block, 5, 2*block)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(buf, []byte("earlier")) {
		t.Fatalf("TailWindow stitched non-contiguous short earlier chunk into suffix (offset=%d, len=%d)", offset, len(buf))
	}
	if offset != block || len(buf) != block {
		t.Fatalf("TailWindow non-contiguous stop = (offset=%d, len=%d), want (%d, %d)", offset, len(buf), block, block)
	}
}

func TestRapidTrimTrailingPartialRuneAndTailWindow(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s := rapid.String().Draw(rt, "s")
		if len(s) == 0 {
			return
		}
		cut := rapid.IntRange(1, len(s)).Draw(rt, "cut")
		trimmed := machinefile.TrimTrailingPartialRune([]byte(s[:cut]))
		if !utf8.Valid(trimmed) {
			rt.Fatalf("TrimTrailingPartialRune(%x) not valid UTF-8: %x", s[:cut], trimmed)
		}
		if len(s[:cut])-len(trimmed) > 3 {
			rt.Fatalf("trimmed more than 3 bytes: cut=%d trimmed=%d", cut, len(trimmed))
		}
		// Prepending an invalid byte earlier must trim the exact same number of trailing bytes.
		prefixed := append([]byte{0xff}, s[:cut]...)
		gotPrefixed := machinefile.TrimTrailingPartialRune(prefixed)
		if !bytes.Equal(gotPrefixed[1:], trimmed) {
			rt.Fatalf("early invalid byte altered trailing trim: plain=%x prefixed=%x", trimmed, gotPrefixed)
		}
	})

	rapid.Check(t, func(rt *rapid.T) {
		nLines := rapid.IntRange(0, 20).Draw(rt, "nLines")
		trailingNL := rapid.Bool().Draw(rt, "trailingNL")
		var parts []string
		for i := range nLines {
			parts = append(parts, strings.Repeat("a", rapid.IntRange(0, 12).Draw(rt, "w"))+string(rune('0'+i%10)))
		}
		content := strings.Join(parts, "\n")
		if trailingNL && nLines > 0 {
			content += "\n"
		}
		wantLines := rapid.IntRange(-2, 25).Draw(rt, "wantLines")
		buf, offset, _, err := machinefile.TailWindow(bytes.NewReader([]byte(content)), int64(len(content)), wantLines, 1<<20)
		if err != nil {
			rt.Fatal(err)
		}
		if offset < 0 || offset > int64(len(content)) {
			rt.Fatalf("offset %d out of [0,%d]", offset, len(content))
		}
		if string(buf) != content[offset:] {
			rt.Fatalf("buf %q != content[%d:] %q", buf, offset, content[offset:])
		}
		if wantLines <= 0 && len(buf) != 0 {
			rt.Fatalf("wantLines=%d produced non-empty buf %q", wantLines, buf)
		}
	})
}
