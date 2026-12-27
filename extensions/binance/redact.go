package main

import (
	"net/url"
	"strings"
)

// redactSecrets removes credential spans that can appear in transport errors.
// All scanning works on the original bytes: no whole-string lowercasing is
// done, so byte offsets never shift when a folded rune changes UTF-8 length.
// apiKey and secret are also replaced verbatim when known (for example a key
// echoed by a proxy error).
func redactSecrets(message, apiKey, secret string) string {
	message = redactURLUserInfo(message)
	message = redactQueryKey(message, "signature")
	message = redactQueryKey(message, "apiKey")
	message = redactQueryKey(message, "api_key")
	message = redactQueryKey(message, "secret")
	if apiKey != "" {
		message = strings.ReplaceAll(message, apiKey, "[REDACTED]")
		if escaped := url.QueryEscape(apiKey); escaped != apiKey {
			message = strings.ReplaceAll(message, escaped, "[REDACTED]")
		}
	}
	if secret != "" {
		message = strings.ReplaceAll(message, secret, "[REDACTED]")
	}
	for _, keyword := range []string{
		"proxy-authorization",
		"x-mbx-apikey",
		"x-api-key",
		"api-key",
		"authorization",
		"bearer",
		"basic",
	} {
		message = redactHeaderValue(message, keyword)
	}
	return message
}

func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_'
}

// asciiWordAt compares word against s[i:], matching ASCII letters case
// insensitively without building a lowercased copy of s.
func asciiWordAt(s string, i int, word string) bool {
	if i+len(word) > len(s) {
		return false
	}
	for j := range word {
		a, b := s[i+j], word[j]
		if a >= 'A' && a <= 'Z' {
			a += 'a' - 'A'
		}
		if a != b {
			return false
		}
	}
	return true
}

// isHeaderStop ends a credential span in a header value or error token.
// Spaces are allowed inside the value (for example "Bearer <token>"); the span
// ends at a newline or a closing delimiter the value cannot contain.
func isHeaderStop(b byte) bool {
	switch b {
	case '\r', '\n', '"', '\'', ')', ']', '}', ',':
		return true
	}
	return false
}

// redactHeaderValue replaces the value following an authorization-like header
// keyword and its colon, including an optional scheme such as Bearer or Basic.
func redactHeaderValue(text, keyword string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		prevWord := i > 0 && isWordByte(text[i-1])
		if !prevWord && asciiWordAt(text, i, keyword) {
			j := i + len(keyword)
			k := j
			for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
				k++
			}
			if k < len(text) && text[k] == ':' {
				k++
				for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
					k++
				}
				if k < len(text) {
					end := k
					for end < len(text) && !isHeaderStop(text[end]) {
						end++
					}
					if end > k {
						b.WriteString(text[i:k])
						b.WriteString("[REDACTED]")
						i = end
						continue
					}
				}
			}
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

func isAuthorityStop(b byte) bool {
	switch b {
	case '/', '?', '#', '\\', ' ', '\t', '\r', '\n', '"', '\'', ')', ']':
		return true
	}
	return false
}

// redactURLUserInfo removes userinfo (user:password@) from the authority of
// every embedded URL while keeping scheme, host, port and path. The scan
// stops at authority terminators so an '@' inside a path is untouched; the
// last '@' in the authority is the separator, which also hides a password
// containing '@'.
func redactURLUserInfo(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	for i := 0; i < len(s); {
		if i+3 <= len(s) && s[i:i+3] == "://" {
			authorityStart := i + 3
			j := authorityStart
			for j < len(s) && !isAuthorityStop(s[j]) {
				j++
			}
			authority := s[authorityStart:j]
			if at := strings.LastIndexByte(authority, '@'); at >= 0 {
				b.WriteString(s[i:authorityStart])
				b.WriteString("[REDACTED]@")
				i = authorityStart + at + 1
				continue
			}
			b.WriteString(s[i:j])
			i = j
			continue
		}
		b.WriteByte(s[i])
		i++
	}
	return b.String()
}

func isQueryStop(b byte) bool {
	switch b {
	case '&', ' ', '\t', '\r', '\n', '"', '\'', '<', '>', ')', ']', '}':
		return true
	}
	return false
}

// redactQueryKey replaces the value of key= in a URL query embedded in text.
// It scans the original bytes and matches the key case-insensitively at a
// word boundary.
func redactQueryKey(text, key string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		if asciiWordAt(text, i, key) && (i == 0 || !isWordByte(text[i-1])) {
			j := i + len(key)
			if j < len(text) && text[j] == '=' {
				k := j + 1
				end := k
				for end < len(text) && !isQueryStop(text[end]) {
					end++
				}
				if end > k {
					b.WriteString(text[i : j+1])
					b.WriteString("[REDACTED]")
					i = end
					continue
				}
			}
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}
