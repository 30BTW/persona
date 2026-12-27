package main

// validFreeText reports whether free text is safe for display and storage:
// no C0/C1 controls except tab and an explicitly allowed line feed, and no
// bidirectional formatting marks that disguise display direction.
func validFreeText(s string, allowNewline bool) bool {
	for _, r := range s {
		if isBidiFormat(r) {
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
	// Unicode category Cc covers C0/C1 control characters; the range check also
	// covers the Latin-1 control block explicitly.
	if r >= 0x00 && r <= 0x1F || r >= 0x7F && r <= 0x9F {
		return true
	}
	return r == '\u0085'
}

func isBidiFormat(r rune) bool {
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
