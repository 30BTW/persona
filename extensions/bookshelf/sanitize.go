package main

import (
	"unicode"
)

// maxTitleRunes bounds book, author and chapter titles in the views and the
// progress file. It stays well below the wire's 2000-character title limit.
const maxTitleRunes = 200

// isBiDiControl reports directional formatting marks that can reorder text
// and spoof what a title appears to say. U+061C (Arabic letter mark) and the
// LRM/RLM, embedding/override and isolation ranges are covered.
func isBiDiControl(r rune) bool {
	switch {
	case r == 0x061C, r == 0x200E, r == 0x200F:
		return true
	case r >= 0x202A && r <= 0x202E:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	default:
		return false
	}
}

// isUnsafeTextRune reports a control character or a BiDi formatting mark that
// must not reach the reader UI. Whitespace controls are handled before this.
func isUnsafeTextRune(r rune) bool {
	return unicode.IsControl(r) || isBiDiControl(r)
}

// cleanTitle makes metadata safe to display and persist: valid UTF-8, no
// control/BiDi marks, whitespace collapsed and the rune count capped.
func cleanTitle(s string) string {
	return clip(cleanParagraph(s), maxTitleRunes)
}
