package main

import (
	"net/url"
	"strings"
)

// asciiLowerByte lowercases an ASCII letter without touching multi-byte runes,
// so offsets always refer to the original byte slice.
func asciiLowerByte(b byte) byte {
	if b >= 'A' && b <= 'Z' {
		return b + ('a' - 'A')
	}
	return b
}

func isASCIIWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '-'
}

func hasASCIIFoldPrefixAt(s string, pos int, lowerPrefix string) bool {
	if pos < 0 || pos+len(lowerPrefix) > len(s) {
		return false
	}
	for i := range len(lowerPrefix) {
		if asciiLowerByte(s[pos+i]) != lowerPrefix[i] {
			return false
		}
	}
	return true
}

func isURLAuthorityTerminator(b byte) bool {
	switch b {
	case '/', '?', '#', ' ', '\t', '\r', '\n', '"', '\'', ')', '>', ']', ',', ';':
		return true
	default:
		return false
	}
}

// redactURLUserinfo removes userinfo (user:pass@) from every URL authority in
// the message while preserving the host and port. Scanning is byte-wise so a
// Unicode case expansion cannot shift offsets into the original string.
func redactURLUserinfo(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	i := 0
	for i < len(s) {
		rel := strings.Index(s[i:], "://")
		if rel < 0 {
			b.WriteString(s[i:])
			break
		}
		authStart := i + rel + 3
		authEnd := authStart
		for authEnd < len(s) && !isURLAuthorityTerminator(s[authEnd]) {
			authEnd++
		}
		authority := s[authStart:authEnd]
		if at := strings.LastIndexByte(authority, '@'); at >= 0 {
			b.WriteString(s[i:authStart])
			b.WriteString("[REDACTED]")
			b.WriteString(authority[at:])
			i = authEnd
			continue
		}
		b.WriteString(s[i:authEnd])
		i = authEnd
	}
	return b.String()
}

func skipHeaderValueEnd(s string, start int) int {
	for j := start; j < len(s); j++ {
		switch s[j] {
		case '\r', '\n', '"', '\'', ',', ';', ')':
			return j
		}
	}
	return len(s)
}

// redactNetworkError removes the API secret and proxy userinfo from transport
// errors. Prefix matching is byte-wise and ASCII-folded, so Unicode case
// expansion cannot shift offsets into the original message.
func redactNetworkError(message, secret string) string {
	if secret != "" {
		message = strings.ReplaceAll(message, secret, "[REDACTED]")
		if escaped := url.QueryEscape(secret); escaped != "" && escaped != secret {
			message = strings.ReplaceAll(message, escaped, "[REDACTED]")
		}
		if escaped := url.PathEscape(secret); escaped != "" && escaped != secret {
			message = strings.ReplaceAll(message, escaped, "[REDACTED]")
		}
	}
	message = redactURLUserinfo(message)

	headers := []string{"proxy-authorization:", "authorization:"}
	var b strings.Builder
	b.Grow(len(message))
	for i := 0; i < len(message); {
		wordBoundary := i == 0 || !isASCIIWordByte(message[i-1])
		matched := false
		if wordBoundary {
			for _, prefix := range headers {
				if hasASCIIFoldPrefixAt(message, i, prefix) {
					b.WriteString(message[i : i+len(prefix)])
					b.WriteString(" [REDACTED]")
					i = skipHeaderValueEnd(message, i+len(prefix))
					matched = true
					break
				}
			}
		}
		if !matched {
			b.WriteByte(message[i])
			i++
		}
	}
	return b.String()
}
