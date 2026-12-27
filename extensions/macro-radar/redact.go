package main

import (
	"net/url"
	"os"
	"strings"
)

var urlSchemePrefixes = []string{"https", "http", "socks5h", "socks5", "wss", "ws"}

// equalASCIIFold compares two equal-length byte slices case-insensitively for
// ASCII letters only. It never lowercases the whole string and then indexes
// the original offsets, so a Unicode rune whose lowercase form expands its
// UTF-8 byte length cannot shift slices or leave credentials behind.
func isASCIIAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}

func equalASCIIFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		x, y := a[i], b[i]
		if x >= 'A' && x <= 'Z' {
			x += 'a' - 'A'
		}
		if y >= 'A' && y <= 'Z' {
			y += 'a' - 'A'
		}
		if x != y {
			return false
		}
	}
	return true
}

// findURLScheme returns the byte start of a recognized scheme and the offset
// just after its "://" separator, scanning the original string by offsets.
func findURLScheme(s string, from int) (start, sepEnd int) {
	pos := from
	for pos < len(s) {
		rel := strings.Index(s[pos:], "://")
		if rel < 0 {
			return -1, 0
		}
		sep := pos + rel
		best := -1
		for _, p := range urlSchemePrefixes {
			if sep >= len(p) && equalASCIIFold(s[sep-len(p):sep], p) {
				if st := sep - len(p); best < 0 || st < best {
					best = st
				}
			}
		}
		if best >= 0 {
			return best, sep + 3
		}
		pos = sep + 3
	}
	return -1, 0
}

// isHardURLStopByte reports bytes that unambiguously terminate a URL
// authority. Parentheses and brackets are deliberately excluded: a password
// may contain ')' and an IPv6 host contains ']', so the scanner resolves them
// from the surrounding '@' instead of truncating credentials early.
func isHardURLStopByte(c byte) bool {
	if c <= 0x20 || c == 0x7f {
		return true
	}
	switch c {
	case '/', '?', '#', '"', '\'', '<', '>', '`', '\\':
		return true
	}
	return false
}

// redactURLUserInfo removes the userinfo (user:password@) from the authority
// segment of every embedded URL while keeping scheme, host, port and path.
// The scan stops at hard authority terminators so an '@' inside a path is
// untouched. Parentheses are handled explicitly: a ')' before the '@' belongs
// to a password containing ')', while a ')' after the host closes a
// parenthesized URL and trailing text such as "):foo@bar" is preserved. The
// last '@' inside the authority is the separator, which keeps a password
// containing '@' fully redacted. Offsets come from the original bytes.
func redactURLUserInfo(s string) string {
	var b strings.Builder
	b.Grow(len(s))
	i := 0
	for i < len(s) {
		start, sepEnd := findURLScheme(s, i)
		if start < 0 {
			b.WriteString(s[i:])
			break
		}
		end := sepEnd
		for end < len(s) && !isHardURLStopByte(s[end]) {
			end++
		}
		frag := s[sepEnd:end]

		authEnd := len(frag)
		if paren := strings.IndexByte(frag, ')'); paren >= 0 {
			if strings.LastIndexByte(frag[:paren], '@') >= 0 {
				// The ')' follows the host and closes a parenthesized URL;
				// redact only up to it and keep the outer trailing text.
				authEnd = paren
			} else if at := strings.LastIndexByte(frag, '@'); at >= 0 {
				// The first ')' is inside the userinfo (a password with
				// ')'). A later ')' after the host may close the URL.
				if close := strings.IndexByte(frag[at:], ')'); close >= 0 {
					authEnd = at + close
				}
			}
		}

		auth := frag[:authEnd]
		if at := strings.LastIndexByte(auth, '@'); at >= 0 {
			b.WriteString(s[i:start])
			b.WriteString(s[start:sepEnd])
			b.WriteString("[REDACTED]")
			b.WriteString(auth[at:])
		} else {
			b.WriteString(s[i:start])
			b.WriteString(s[start:sepEnd])
			b.WriteString(auth)
		}
		b.WriteString(frag[authEnd:])
		i = end
	}
	return b.String()
}

// redactAuthHeaders replaces the value of Authorization and
// Proxy-Authorization headers anywhere in an error string. Header names are
// matched on the original bytes, so offset slicing stays correct for Unicode.
func redactAuthHeaders(s string) string {
	names := []string{"proxy-authorization", "authorization"}
	var b strings.Builder
	b.Grow(len(s))
	i := 0
	for i < len(s) {
		matched := -1
		advance := 0
		boundary := i == 0 || !isASCIIAlnum(s[i-1])
		for _, name := range names {
			if boundary && i+len(name) <= len(s) && equalASCIIFold(s[i:i+len(name)], name) {
				j := i + len(name)
				k := j
				for k < len(s) && (s[k] == ' ' || s[k] == '\t') {
					k++
				}
				if k < len(s) && s[k] == ':' {
					matched = i
					advance = k + 1
					break
				}
			}
		}
		if matched < 0 {
			b.WriteByte(s[i])
			i++
			continue
		}
		// Emit everything up to and including the colon, then skip the
		// header value up to the line break.
		b.WriteString(s[i:advance])
		vi := advance
		for vi < len(s) && s[vi] != '\n' && s[vi] != '\r' {
			vi++
		}
		b.WriteString(" [REDACTED]")
		i = vi
	}
	return b.String()
}

// redactSecrets strips the local API token, proxy credentials and any URL
// userinfo or authorization header value from an error string before it is
// surfaced to the user or persisted into source health. URL userinfo is
// removed first so an authority embedded in an authorization header or
// wrapped in parentheses cannot escape the byte-safe URL scanner.
func redactSecrets(text, token string) string {
	if text == "" {
		return ""
	}
	text = redactURLUserInfo(text)
	text = redactAuthHeaders(text)
	if token != "" {
		text = strings.ReplaceAll(text, token, "[REDACTED]")
		if escaped := url.QueryEscape(token); escaped != token {
			text = strings.ReplaceAll(text, escaped, "[REDACTED]")
		}
	}
	for _, envKey := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy", "ALL_PROXY", "all_proxy"} {
		raw := strings.TrimSpace(os.Getenv(envKey))
		if raw == "" {
			continue
		}
		if u, err := url.Parse(raw); err == nil && u != nil && u.User != nil {
			if userInfo := u.User.String(); userInfo != "" {
				text = strings.ReplaceAll(text, userInfo, "[REDACTED]")
			}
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

// sanitizeError is the app-level boundary redactor; an empty token still
// removes URL userinfo and authorization header values.
func (a *app) sanitizeError(text string) string {
	if a == nil {
		return redactSecrets(text, "")
	}
	a.mu.RLock()
	tok := a.token
	a.mu.RUnlock()
	return redactSecrets(text, tok)
}
