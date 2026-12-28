package main

import (
	"net/url"
	"os"
	"strings"
)

// asciiWordAt reports whether word starts at i using ASCII case folding only.
// It compares the original bytes instead of lowercasing the string, which
// would change byte offsets for Unicode runes whose fold changes length.
func asciiWordAt(text string, i int, word string) bool {
	if i+len(word) > len(text) {
		return false
	}
	for j := range word {
		a, b := text[i+j], word[j]
		if a >= 'A' && a <= 'Z' {
			a += 'a' - 'A'
		}
		if b >= 'A' && b <= 'Z' {
			b += 'a' - 'A'
		}
		if a != b {
			return false
		}
	}
	return true
}

func isWordByte(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '-' || b == '_'
}

func isSecretStop(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '"' || b == '\'' || b == ')' || b == ']'
}

// isHeaderValueStop ends a redacted header value at the end of the header line
// or a quoted/parenthesized boundary. Spaces inside the value (as in
// "Bearer <token>") are kept so the whole credential is removed.
func isHeaderValueStop(b byte) bool {
	return b == '\n' || b == '\r' || b == '"' || b == '\'' || b == ')' || b == ']'
}

// redactHeaderValue removes the value following a credential keyword such as
// Authorization while preserving the keyword and original bytes. A colon form
// ("Authorization: Bearer token") consumes the whole header value; an inline
// scheme form ("Bearer token") redacts the following token.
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
			if k < len(text) && (text[k] == ':' || text[k] == '=') {
				k++
				for k < len(text) && (text[k] == ' ' || text[k] == '\t') {
					k++
				}
				end := k
				for end < len(text) && !isHeaderValueStop(text[end]) {
					end++
				}
				if end > k {
					b.WriteString(text[i:k])
					b.WriteString("[REDACTED]")
					i = end
					continue
				}
			} else if k > j {
				end := k
				for end < len(text) && !isSecretStop(text[end]) {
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
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

// redactURLUserInfo replaces the userinfo span between scheme:// and the last
// '@' before the path, so a password containing '@' stays hidden.
func redactURLUserInfo(text string) string {
	var b strings.Builder
	for i := 0; i < len(text); {
		if asciiWordAt(text, i, "://") {
			start := i + 3
			sep := start
			for sep < len(text) && text[sep] != '/' && text[sep] != '?' && text[sep] != '#' &&
				text[sep] != ' ' && text[sep] != '\t' && text[sep] != '"' && text[sep] != '\'' &&
				text[sep] != '\\' && text[sep] != '\n' && text[sep] != '\r' &&
				text[sep] != ')' && text[sep] != ']' {
				sep++
			}
			if at := strings.LastIndex(text[start:sep], "@"); at >= 0 {
				b.WriteString(text[i : i+3])
				b.WriteString("[REDACTED]@")
				i = start + at + 1
				continue
			}
		}
		b.WriteByte(text[i])
		i++
	}
	return b.String()
}

// redactSecrets removes proxy credentials and common authorization header
// values from an error message before it is shown in status. devto itself uses
// no token, but the transport error can still echo an ambient proxy URL.
func redactSecrets(text string) string {
	text = redactURLUserInfo(text)
	for _, keyword := range []string{
		"x-api-key", "api-key", "proxy-authorization", "authorization", "bearer", "basic",
	} {
		text = redactHeaderValue(text, keyword)
	}
	for _, envKey := range []string{
		"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy",
	} {
		raw := strings.TrimSpace(os.Getenv(envKey))
		if raw == "" {
			continue
		}
		if u, err := url.Parse(raw); err == nil && u != nil && u.User != nil {
			if pass, ok := u.User.Password(); ok && pass != "" {
				text = strings.ReplaceAll(text, pass, "[REDACTED]")
				if escaped := url.QueryEscape(pass); escaped != pass {
					text = strings.ReplaceAll(text, escaped, "[REDACTED]")
				}
			}
		}
	}
	return text
}
