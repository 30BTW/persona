package identity

import (
	"path/filepath"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// InICloud reports whether path is under iCloud Drive's Mobile Documents folder, which can hang on a locked Mac.
func InICloud(path string) bool {
	return strings.Contains(FoldName(filepath.ToSlash(path)), "/library/mobile documents")
}

// FoldName is p as a name comparison that ignores letter case and Unicode composition sees it: its composed form
// (NFC) with Unicode full case folding, so every letter matches its case partners and a decomposed letter matches the
// composed one. macOS's and Windows' default file systems open one file under such spellings, so a guard that compares
// folded names matches every spelling they treat as the same name (and may match a few more).
//
// ASCII text is only lower-cased: composing changes none of it and full case folding of ASCII is lower-casing, so it is
// the same result without the copies (none at all when it is lower case already).
func FoldName(p string) string {
	if isASCII(p) {
		return strings.ToLower(p)
	}
	return foldUnicode(p)
}

// foldUnicode is FoldName for any text.
func foldUnicode(p string) string {
	return norm.NFC.String(cases.Fold().String(norm.NFC.String(p)))
}

func isASCII(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}
