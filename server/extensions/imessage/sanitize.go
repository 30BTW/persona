package imessage

import (
	"strings"
	"unicode"
)

// isBidiFormat reports Unicode bidirectional override/isolate format characters that can visually spoof a
// handle or display name.
func isBidiFormat(r rune) bool {
	switch {
	case r == 0x061C, r == 0x200E, r == 0x200F:
		return true
	case r >= 0x202A && r <= 0x202E:
		return true
	case r >= 0x2066 && r <= 0x2069:
		return true
	}
	return false
}

// safeSMSHandle validates a Messages handle before placing it into an sms: OpenURL, rejecting empty values,
// whitespace, control/BiDi characters, and URI delimiters that could inject query or body parameters.
func safeSMSHandle(h string) string {
	if h == "" {
		return ""
	}
	for _, r := range h {
		if unicode.IsSpace(r) || unicode.IsControl(r) || isBidiFormat(r) {
			return ""
		}
		switch r {
		case '?', '#', '&', '/', '\\', '%', ';':
			return ""
		}
	}
	return h
}

// sanitizeDisplayName removes control characters, line breaks (including U+2028 LINE SEPARATOR and U+2029
// PARAGRAPH SEPARATOR, which are not control characters), and bidirectional format characters from an
// external machine display name and trims surrounding whitespace.
func sanitizeDisplayName(s string) string {
	cleaned := strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' || r == 0x2028 || r == 0x2029 {
			return ' '
		}
		if unicode.IsControl(r) || isBidiFormat(r) {
			return -1
		}
		return r
	}, s)
	return strings.TrimSpace(cleaned)
}
