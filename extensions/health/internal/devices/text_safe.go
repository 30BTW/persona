package devices

import "unicode/utf8"

// validFreeText rejects control characters (except tab and an allowed line
// feed) and bidirectional formatting marks in user-controlled text.
func validFreeText(s string, allowNewline bool) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if isBidiMark(r) {
			return false
		}
		if isControlRune(r) {
			switch r {
			case '\t':
				continue
			case '\n':
				if allowNewline {
					continue
				}
			}
			return false
		}
	}
	return true
}

func isControlRune(r rune) bool {
	return (r >= 0x00 && r <= 0x1F) || (r >= 0x7F && r <= 0x9F)
}

func isBidiMark(r rune) bool {
	switch {
	case r >= 0x202A && r <= 0x202E:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	case r == 0x061C:
		return true
	default:
		return false
	}
}
