package modelswitch

import (
	"os"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestHandoffMessageGolden(t *testing.T) {
	want, err := os.ReadFile("testdata/engine_handoff.message.golden")
	if err != nil {
		t.Fatal(err)
	}
	got := HandoffMessage("The note.\n", "codex", "claude", "gpt-5.5", true, "Is the cookie fixed now?")
	if got != string(want) {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
}

// Every cut lands on a rune boundary and keeps both ends; text shorter than the limit is returned whole.
func TestHandoffExcerpt(t *testing.T) {
	long := "开始" + strings.Repeat("中文内容，", 1500) + "结束"
	for _, s := range []string{long, "a" + long} {
		for _, n := range []int{1, 4, 5, 6, 7, 120, 2000} {
			got := HandoffExcerpt(s, n)
			if !utf8.ValidString(got) || utf8.RuneCountInString(got) != n {
				t.Errorf("excerpt to %d runes: %d runes, valid %v", n, utf8.RuneCountInString(got), utf8.ValidString(got))
			}
		}
	}
	if got := HandoffExcerpt("short", 10); got != "short" {
		t.Errorf("short text cut: %q", got)
	}
}
