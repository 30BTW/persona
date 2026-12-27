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
// UTF-8 byte length (for example U+023A) cannot shift slices or leave
// credentials behind.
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

func isURLStopByte(c byte) bool {
	if c <= 0x20 || c == 0x7f {
		return true
	}
	switch c {
	case '/', '?', '#', '"', '\'', '<', '>', '`', '\\':
		return true
	}
	return false
}

func isTrailingURLPunct(c byte) bool {
	switch c {
	case ')', ']', ',', ';', ':':
		return true
	}
	return false
}

// redactURLUserInfo removes the userinfo (user:password@) from the authority
// segment of every embedded URL while keeping scheme, host, port and the path.
// The scan stops at the authority terminators (/ ? # and delimiters) so an '@'
// inside a path is untouched. The last '@' inside the authority is the userinfo
// separator, which keeps a password containing '@' fully redacted. Offsets come
// from the original bytes, never from a lowercased copy.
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
		for end < len(s) && !isURLStopByte(s[end]) {
			end++
		}
		token := s[sepEnd:end]
		trailStart := len(token)
		for trailStart > 0 && isTrailingURLPunct(token[trailStart-1]) {
			trailStart--
		}
		auth, trail := token[:trailStart], token[trailStart:]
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
		b.WriteString(trail)
		i = end
	}
	return b.String()
}

// redactSecrets strips the API token, proxy environment credentials and any
// URL userinfo from an error string before it is surfaced to the user.
func redactSecrets(text, token string) string {
	if text == "" {
		return ""
	}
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
	return redactURLUserInfo(text)
}
