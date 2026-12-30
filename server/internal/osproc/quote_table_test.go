package osproc

import (
	"slices"
	"testing"
)

func TestShellQuote(t *testing.T) {
	cases := map[string]string{
		"/usr/local/bin/personad": "/usr/local/bin/personad",
		"":                        "''",
		"with space":              "'with space'",
		"it's":                    `'it'\''s'`,
		"$HOME":                   "'$HOME'",
		"a;b":                     "'a;b'",
		"a-b_c.d/e":               "a-b_c.d/e",
		// a backslash outside the quotes, which fish would read as an escape inside them (#2867)
		`C:\x`:  `'C:'\\'x'`,
		`a\';#`: `'a'\\''\'';#'`,
	}
	for in, want := range cases {
		if got := ShellQuote(in); got != want {
			t.Fatalf("ShellQuote(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestShellWords(t *testing.T) {
	for in, want := range map[string][]string{
		`a b  c`:                       {"a", "b", "c"},
		`'x y' "p \"q\" \$r" z\ w`:     {"x y", `p "q" $r`, "z w"},
		`'it'\''s'`:                    {"it's"},
		`export A=1; claude --model=m`: {"export", "A=1", ";", "claude", "--model=m"},
		`cd /x&&claude|tee f &`:        {"cd", "/x", "&&", "claude", "|", "tee", "f", "&"},
		`''`:                           {""},
	} {
		if got := ShellWords(in); !slices.Equal(got, want) {
			t.Errorf("ShellWords(%q) = %q, want %q", in, got, want)
		}
	}
}
