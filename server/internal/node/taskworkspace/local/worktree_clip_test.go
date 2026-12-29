package local

import (
	"strings"
	"testing"
	"unicode/utf8"

	"pgregory.net/rapid"
)

func TestClipGitOutputPreservesTrailingErrorAcrossInvalidUTF8(t *testing.T) {
	t.Run("long_output_with_interior_invalid_byte", func(t *testing.T) {
		prefix := strings.Repeat("progress line\n", 200) // > maxGitOutput
		cause := "fatal: unable to checkout path 'dir/bad" + string([]byte{0xff}) + "name.txt': permission denied"
		got := ClipGitOutput(prefix + cause)
		if !utf8.ValidString(got) {
			t.Fatalf("ClipGitOutput returned invalid UTF-8: %q", got)
		}
		if !strings.HasPrefix(got, "…") {
			t.Fatalf("expected leading ellipsis: %q", got)
		}
		if !strings.Contains(got, "fatal: unable to checkout path 'dir/bad") || !strings.Contains(got, "name.txt': permission denied") {
			t.Fatalf("ClipGitOutput wiped trailing git error around invalid byte: %q", got)
		}
	})

	t.Run("long_output_with_trailing_invalid_byte", func(t *testing.T) {
		msg := strings.Repeat("a", maxGitOutput+100) + "fatal: critical failure " + string([]byte{0xfe})
		got := ClipGitOutput(msg)
		if !utf8.ValidString(got) {
			t.Fatalf("ClipGitOutput returned invalid UTF-8: %q", got)
		}
		if !strings.Contains(got, "fatal: critical failure") {
			t.Fatalf("ClipGitOutput wiped entire error before trailing invalid byte: %q", got)
		}
	})

	t.Run("short_output_with_invalid_byte", func(t *testing.T) {
		msg := "fatal: bad path " + string([]byte{0xff, 0xfe}) + " in worktree"
		got := ClipGitOutput(msg)
		if !utf8.ValidString(got) {
			t.Fatalf("short ClipGitOutput returned invalid UTF-8: %q", got)
		}
		if !strings.Contains(got, "fatal: bad path ") || !strings.Contains(got, " in worktree") {
			t.Fatalf("short ClipGitOutput lost text: %q", got)
		}
	})

	t.Run("split_valid_multibyte_boundary", func(t *testing.T) {
		unit := "检出失败"
		for _, pad := range []string{"", "a", "ab", "abc"} {
			long := pad + strings.Repeat(unit, 300)
			got := ClipGitOutput(long)
			tail, ok := strings.CutPrefix(got, "…")
			if !ok || !utf8.ValidString(got) || strings.ContainsRune(got, utf8.RuneError) {
				t.Fatalf("pad %q: got valid=%v ellipsis=%v runeErr=%v", pad, utf8.ValidString(got), ok, strings.ContainsRune(got, utf8.RuneError))
			}
			if len(tail) > maxGitOutput || len(tail) < maxGitOutput-(utf8.UTFMax-1) || !strings.HasSuffix(long, tail) {
				t.Fatalf("pad %q: kept %d bytes, want [%d,%d] suffix", pad, len(tail), maxGitOutput-(utf8.UTFMax-1), maxGitOutput)
			}
		}
	})
}

func TestRapidClipGitOutputValidUTF8AndPreservesValidTail(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		mode := rapid.IntRange(0, 2).Draw(rt, "mode")
		switch mode {
		case 0: // arbitrary bytes (valid + invalid UTF-8)
			raw := rapid.SliceOfN(rapid.Byte(), 0, maxGitOutput*2).Draw(rt, "raw")
			s := string(raw)
			got := ClipGitOutput(s)
			if !utf8.ValidString(got) {
				rt.Fatalf("ClipGitOutput produced invalid UTF-8 for len=%d", len(s))
			}
			if len(s) > maxGitOutput && !strings.HasPrefix(got, "…") {
				rt.Fatalf("missing leading ellipsis for len=%d", len(s))
			}

		case 1: // valid UTF-8 preserves exact suffix without replacement runes
			chunks := rapid.SliceOfN(rapid.SampledFrom([]string{"a", "bb", "中", "🙂", "\n"}), 0, 900).Draw(rt, "chunks")
			s := strings.Join(chunks, "")
			got := ClipGitOutput(s)
			if !utf8.ValidString(got) || strings.ContainsRune(got, utf8.RuneError) {
				rt.Fatalf("valid UTF-8 produced invalid or replacement output: %q", got)
			}
			if len(s) <= maxGitOutput {
				if got != s {
					rt.Fatalf("short valid input changed: len=%d", len(s))
				}
			} else {
				tail, ok := strings.CutPrefix(got, "…")
				if !ok || len(tail) > maxGitOutput || len(tail) < maxGitOutput-(utf8.UTFMax-1) || !strings.HasSuffix(s, tail) {
					rt.Fatalf("valid long input suffix mismatch: tailLen=%d", len(tail))
				}
			}

		case 2: // diagnostic marker inside final window survives subsequent invalid UTF-8 bytes
			prefixLen := rapid.IntRange(maxGitOutput, maxGitOutput*2).Draw(rt, "prefixLen")
			badBytes := rapid.SliceOfN(rapid.SampledFrom([]byte{0x80, 0xbf, 0xc0, 0xfe, 0xff}), 1, 8).Draw(rt, "badBytes")
			marker := "FATAL_DIAGNOSTIC_MARKER"
			s := strings.Repeat("x", prefixLen) + marker + string(badBytes) + "tail"
			got := ClipGitOutput(s)
			if !utf8.ValidString(got) {
				rt.Fatalf("invalid UTF-8 output")
			}
			if !strings.Contains(got, marker) {
				rt.Fatalf("diagnostic marker wiped out by trailing invalid bytes: %q", got)
			}
		}
	})
}
