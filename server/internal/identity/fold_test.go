package identity

import (
	"testing"
	"unicode"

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
