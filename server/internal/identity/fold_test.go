package identity

import (
	"strings"
	"testing"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// spellings are name with each letter in turn replaced by every other member of its case orbit (unicode.SimpleFold):
// every name a case-insensitive file system may open as name.
func spellings(name string) []string {
	var out []string
	runes := []rune(name)
	for i, r := range runes {
		for o := unicode.SimpleFold(r); o != r; o = unicode.SimpleFold(o) {
			alt := append([]rune(nil), runes...)
			alt[i] = o
			out = append(out, string(alt))
		}
	}
	return out
}

func TestFoldNameKeepsEverySpellingOfAName(t *testing.T) {
	for _, name := range []string{".ssh", "id_rsa", ".git-credentials", "keys.json"} {
		for _, s := range spellings(name) {
			if FoldName(s) != FoldName(name) {
				t.Errorf("%q folds to %q, %q to %q", s, FoldName(s), name, FoldName(name))
			}
		}
	}
	composed := "Jos\u00e9"
	if FoldName(norm.NFD.String(composed)) != FoldName(composed) {
		t.Error("the decomposed form of a name folds apart from the composed one")
	}
}

// ASCII text takes a shorter way that gives what the full fold gives: for every ASCII byte, text that is not UTF-8,
// letter case, combining marks, full-width letters, special casing, and every case spelling of names drawn from
// Unicode's case-folding data.
func TestFoldNameShortWayMatchesTheFullFold(t *testing.T) {
	names := []string{
		"", "~", "/work/app", "/Users/Me/Library/Mobile Documents/x.md", "C:/Users/ME/.SSH/Config", `\\Server\Share\A.TXT`,
		"MiXeD-Case_123 !\"#$%&'()*+,-./:;<=>?@[\\]^_`{|}~",
		"Jos\u00e9", norm.NFD.String("Jos\u00e9"), "Jose\u0301\u0327", // composed, decomposed, two combining marks
		"\uff21\uff42\uff43.txt",                                                                            // full-width letters
		"Stra\u00dfe", "\u0130stanbul", "\ufb00ile", "\u03a3\u03b9\u03c3\u03c5\u03c6\u03bf\u03c2", "\u212b", // special casing
	}
	var every strings.Builder // every ASCII byte, control bytes and DEL included
	for b := 0; b < utf8.RuneSelf; b++ {
		every.WriteByte(byte(b))
	}
	names = append(names, every.String())
	// Not UTF-8: a byte at or above 0x80 alone, after a letter, cut off, a surrogate, an overlong form.
	names = append(names, "\x80", "a\x80", "A\xff", "\xc3", "\xed\xa0\x80", "\xc0\xaf")
	for _, base := range []string{".ssh", "id_rsa", "Library/Mobile Documents", "keys.json"} {
		names = append(names, base, strings.ToUpper(base))
		names = append(names, spellings(base)...)
	}
	for _, n := range names {
		if got, want := FoldName(n), foldUnicode(n); got != want {
			t.Errorf("FoldName(%q) = %q, the full fold gives %q", n, got, want)
		}
	}
	if allocs := testing.AllocsPerRun(100, func() { _ = FoldName("/work/app/library/mobile documents/x.md") }); allocs != 0 {
		t.Errorf("a lower-case ASCII name took %v allocations, want none", allocs)
	}
}
