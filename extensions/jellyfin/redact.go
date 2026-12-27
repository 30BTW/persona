package main

import (
	"net/url"
	"strings"
)

// redactSecrets removes the configured token and credential spans that can
// appear in transport errors. All scanning works on the original bytes: no
// whole-string lowercasing is done, so byte offsets never shift when a folded
// rune changes UTF-8 length.
func redactSecrets(message, token string) string {
	// Strip URL userinfo first so a password embedded in an authority cannot
	// survive in path/query text; then replace the raw and escaped token and
	// any authorization-like header values.
	message = redactURLUserInfo(message)
	if token != "" {
		message = strings.ReplaceAll(message, token, "[REDACTED]")
		if escaped := url.QueryEscape(token); escaped != token {
			message = strings.ReplaceAll(message, escaped, "[REDACTED]")
		}
	}
	for _, keyword := range []string{
		"proxy-authorization",
		"x-mediabrowser-token",
		"x-emby-token",
		"authorization",
		"x-api-key",
		"api-key",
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

// isHeaderStop ends a credential span in a header/error token. Spaces are
// allowed inside the value (for example "Bearer <token>"); the span ends at a
// newline or a closing delimiter the value cannot contain.
func isHeaderStop(b byte) bool {
	switch b {
	case '\r', '\n', '"', '\'', ')', ']', '}', ',':
		return true
	}
	return false
}

// redactHeaderValue replaces the value following an authorization-like header
// keyword and its colon, including an optional scheme such as MediaBrowser or
// Bearer. It matches keywords case-insensitively without lowercasing the input.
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

// isAuthorityStop marks the end of a URL authority. '/', '?' and '#' separate
// the path/query/fragment, and the delimiters cover the error contexts a URL
// is embedded in. Backslash is treated like a slash by browsers.
func isAuthorityStop(b byte) bool {
	switch b {
	case '/', '?', '#', '\\', ' ', '\t', '\r', '\n', '"', '\'', ')', ']':
		return true
	}
	return false
}

// redactURLUserInfo removes userinfo (user:password@) from the authority of
// every embedded URL while keeping scheme, host, port and path. The scan stops
// at authority terminators so an '@' inside a path is untouched; the last '@'
// in the authority is the separator, which also hides a password containing '@'.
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
