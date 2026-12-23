package identity

import (
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"
)

// FoldName is p as a name comparison that ignores letter case and Unicode composition sees it: its composed form
// (NFC) with Unicode full case folding, so every letter matches its case partners and a decomposed letter matches the
// composed one. macOS's and Windows' default file systems open one file under such spellings, so a guard that compares
// folded names matches every spelling they treat as the same name (and may match a few more).
func FoldName(p string) string {
	return norm.NFC.String(cases.Fold().String(norm.NFC.String(p)))
}
